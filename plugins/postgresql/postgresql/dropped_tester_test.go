package postgresql

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testerProxy sits between the plugin and a real server and can act just before a statement or a connection goes through.
type testerProxy struct {
	port int
	mu   sync.Mutex
	// before is asked before each statement; an answer is sent in place of the server's.
	before func(database, sql string) *pgproto3.ErrorResponse
	// refuse is asked for each new connection.
	refuse func(database string) *pgproto3.ErrorResponse
	conns  map[net.Conn]bool
}

func newTesterProxy(t *testing.T, upstream string) *testerProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	p := &testerProxy{port: l.Addr().(*net.TCPAddr).Port, conns: map[net.Conn]bool{}}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(c, upstream)
		}
	}()
	return p
}

func (p *testerProxy) set(before func(database, sql string) *pgproto3.ErrorResponse, refuse func(string) *pgproto3.ErrorResponse) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.before, p.refuse = before, refuse
}

// cut closes every connection that is open now.
func (p *testerProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		_ = c.Close()
	}
}

func (p *testerProxy) serve(c net.Conn, upstream string) {
	defer func() { _ = c.Close() }()
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return
	}
	body := make([]byte, binary.BigEndian.Uint32(head[:])-4)
	if _, err := io.ReadFull(c, body); err != nil {
		return
	}
	database := ""
	parts := strings.Split(string(body[4:]), "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		if parts[i] == "database" {
			database = parts[i+1]
		}
	}
	p.mu.Lock()
	refuse := p.refuse
	p.mu.Unlock()
	if refuse != nil && database != "" {
		if e := refuse(database); e != nil {
			b, _ := e.Encode(nil)
			_, _ = c.Write(b)
			return
		}
	}
	up, err := net.Dial("tcp", upstream) //nolint:gosec // G704: the address of the test server itself
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	p.mu.Lock()
	p.conns[c], p.conns[up] = true, true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.conns, c)
		delete(p.conns, up)
		p.mu.Unlock()
	}()
	_, _ = up.Write(append(head[:], body...))
	go func() { _, _ = io.Copy(c, up); _ = c.Close() }()
	for {
		var h [5]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return
		}
		b := make([]byte, binary.BigEndian.Uint32(h[1:])-4)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		if h[0] == 'Q' {
			p.mu.Lock()
			before := p.before
			p.mu.Unlock()
			if before != nil {
				if e := before(database, strings.TrimRight(string(b), "\x00")); e != nil {
					out, _ := e.Encode(nil)
					out, _ = (&pgproto3.ReadyForQuery{TxStatus: 'I'}).Encode(out)
					_, _ = c.Write(out)
					continue
				}
			}
		}
		if _, err := up.Write(append(h[:], b...)); err != nil {
			return
		}
	}
}

type testerServer struct {
	admin *pgx.Conn
	dsn   *pgx.ConnConfig
	proxy *testerProxy
}

func testerSetup(t *testing.T) *testerServer {
	t.Helper()
	dsn := os.Getenv("DROPPED_TESTER_DSN")
	if dsn == "" {
		t.Skip("skipping: set DROPPED_TESTER_DSN to a PostgreSQL server of its own")
	}
	admin, err := pgx.Connect(context.Background(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	cc := admin.Config()
	return &testerServer{admin: admin, dsn: cc, proxy: newTesterProxy(t, net.JoinHostPort(cc.Host, fmt.Sprint(cc.Port)))}
}

// strategy makes CREATE DATABASE quick where the server knows the option, which came with PostgreSQL 15.
func (s *testerServer) strategy() string {
	if major, _, _ := strings.Cut(s.admin.PgConn().ParameterStatus("server_version"), "."); len(major) == 2 && major < "15" {
		return ""
	}
	return ` STRATEGY wal_log`
}

func (s *testerServer) exec(t *testing.T, sql string) {
	t.Helper()
	_, err := s.admin.Exec(context.Background(), sql)
	require.NoError(t, err, sql)
}

func (s *testerServer) in(t *testing.T, database string) *pgx.Conn {
	t.Helper()
	cc := s.dsn.Copy()
	cc.Database = database
	c, err := pgx.ConnectConfig(context.Background(), cc)
	require.NoError(t, err)
	return c
}

func (s *testerServer) raw(port int, more pluginsdk.RawConfig) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"host": "127.0.0.1", "port": port, "user": s.dsn.User, "password": s.dsn.Password, "ssl_mode": "disable", "zone": "test"}
	for k, v := range more {
		raw[k] = v
	}
	return raw
}

func testerObjects(schema string) string {
	return strings.ReplaceAll(`CREATE SCHEMA S;
		CREATE TABLE S.customers (id int PRIMARY KEY, name text NOT NULL DEFAULT 'x');
		CREATE TABLE S.orders (id int PRIMARY KEY, customer int REFERENCES S.customers, at date);
		COMMENT ON TABLE S.orders IS 'What was sold';
		INSERT INTO S.customers SELECT i FROM generate_series(1, 100) i; INSERT INTO S.orders SELECT i, i, now() FROM generate_series(1, 100) i;
		CREATE VIEW S.names AS SELECT o.id, c.name FROM S.orders o JOIN S.customers c ON c.id = o.customer;
		CREATE MATERIALIZED VIEW S.totals AS SELECT name, count(*) AS n FROM S.names GROUP BY name;
		CREATE TABLE S.events (id int, day date NOT NULL) PARTITION BY RANGE (day);
		CREATE TABLE S.events_1 PARTITION OF S.events FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
		CREATE TABLE S.events_2 PARTITION OF S.events FOR VALUES FROM ('2026-02-01') TO ('2026-03-01');
		INSERT INTO S.events SELECT i, '2026-01-15' FROM generate_series(1, 50) i;`, "S.", schema+".")
}

func (s *testerServer) fill(t *testing.T, database string, schemas ...string) {
	t.Helper()
	s.exec(t, `DROP DATABASE IF EXISTS `+database+` WITH (FORCE)`)
	s.exec(t, `CREATE DATABASE `+database+s.strategy())
	c := s.in(t, database)
	defer func() { _ = c.Close(context.Background()) }()
	for _, schema := range schemas {
		_, err := c.Exec(context.Background(), strings.Replace(testerObjects(schema), "CREATE SCHEMA S;", "CREATE SCHEMA "+schema+";", 1))
		require.NoError(t, err)
	}
	_, err := c.Exec(context.Background(), `ANALYZE`)
	require.NoError(t, err)
}

// seen is a result as lines of JSON without its times, so that two can be compared.
type seen struct {
	assets, lineage, stats, notRead []string
	err                             error
}

func look(raw pluginsdk.RawConfig) seen {
	ctx := context.Background()
	res, err := (&Source{}).Discover(ctx, raw)
	out := seen{err: err}
	if res == nil || err != nil {
		return out
	}
	b, _ := json.Marshal(res)
	var all struct {
		Assets     []map[string]any `json:"assets"`
		Lineage    []map[string]any `json:"lineage"`
		Statistics []map[string]any `json:"statistics"`
		NotRead    []map[string]any `json:"not_read"`
	}
	_ = json.Unmarshal(b, &all)
	line := func(m map[string]any) string { b, _ := json.Marshal(m); return string(b) }
	for i, a := range all.Assets {
		delete(a, "sources")
		a["mrn"] = *res.Assets[i].MRN
		out.assets = append(out.assets, line(a))
	}
	for _, e := range all.Lineage {
		out.lineage = append(out.lineage, line(e))
	}
	for _, e := range all.Statistics {
		out.stats = append(out.stats, line(e))
	}
	for _, e := range all.NotRead {
		out.notRead = append(out.notRead, line(e))
	}
	for _, l := range [][]string{out.assets, out.lineage, out.stats, out.notRead} {
		sort.Strings(l)
	}
	return out
}

func only(lines []string, part string) []string {
	var out []string
	for _, l := range lines {
		if strings.Contains(l, part) {
			out = append(out, l)
		}
	}
	return out
}

func missing(want, got []string) []string {
	have := map[string]bool{}
	for _, l := range got {
		have[l] = true
	}
	var out []string
	for _, l := range want {
		if !have[l] {
			out = append(out, l)
		}
	}
	return out
}

// dangling are the ends of edges and statistics that no asset of the result has.
func (s seen) dangling() []string {
	held := map[string]bool{}
	for _, l := range s.assets {
		var a struct{ Mrn string }
		_ = json.Unmarshal([]byte(l), &a)
		held[a.Mrn] = true
	}
	var out []string
	for _, l := range append(append([]string{}, s.lineage...), s.stats...) {
		var m map[string]any
		_ = json.Unmarshal([]byte(l), &m)
		for _, k := range []string{"source", "target", "asset_mrn"} {
			if v, ok := m[k].(string); ok && !held[v] {
				out = append(out, v)
			}
		}
	}
	return out
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 90 {
		s = s[:90]
	}
	return s
}

func (s *testerServer) statements(t *testing.T, raw pluginsdk.RawConfig) []string {
	t.Helper()
	var mu sync.Mutex
	var out []string
	s.proxy.set(func(db, sql string) *pgproto3.ErrorResponse {
		mu.Lock()
		defer mu.Unlock()
		out = append(out, db+": "+short(sql))
		return nil
	}, nil)
	require.NoError(t, look(raw).err)
	s.proxy.set(nil, nil)
	return out
}

// Something happens to a whole database, or to a schema of one, right before each of the statements a run sends in turn.
func TestDroppedTesterAtEveryStatement(t *testing.T) {
	s := testerSetup(t)
	const passing, stays = "dropped_tester_passing", "dropped_tester_stays"
	t.Cleanup(func() {
		for _, d := range []string{passing, stays, "dropped_tester_renamed"} {
			_, _ = s.admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+d+` WITH (FORCE)`)
		}
	})
	s.fill(t, stays, "kept")
	raw := s.raw(s.proxy.port, nil)
	inPassing := func(sql string) func() error {
		return func() error {
			cc := s.dsn.Copy()
			cc.Database = passing
			c, err := pgx.ConnectConfig(context.Background(), cc)
			if err != nil {
				return err
			}
			defer func() { _ = c.Close(context.Background()) }()
			_, err = c.Exec(context.Background(), sql)
			return err
		}
	}
	server := func(sql string) func() error {
		return func() error { _, err := s.admin.Exec(context.Background(), sql); return err }
	}
	for _, tc := range []struct {
		name  string
		do    func() error
		whole bool
	}{
		{"drop database", server(`DROP DATABASE ` + passing + ` WITH (FORCE)`), true},
		{"rename database", func() error {
			// The plugin's pool connects again at once, so it takes a few tries to find nobody there.
			var err error
			for range 50 {
				_, _ = s.admin.Exec(context.Background(), `SELECT pg_terminate_backend(pid, 1000) FROM pg_stat_activity WHERE datname = '`+passing+`'`)
				if _, err = s.admin.Exec(context.Background(), `ALTER DATABASE `+passing+` RENAME TO dropped_tester_renamed`); err == nil {
					return nil
				}
			}
			return err
		}, true},
		{"drop schema", inPassing(`DROP SCHEMA gone CASCADE`), false},
		{"drop tables", inPassing(`DROP TABLE gone.orders, gone.customers CASCADE`), false},
		{"drop views", inPassing(`DROP VIEW gone.names CASCADE`), false},
		{"drop matview", inPassing(`DROP MATERIALIZED VIEW gone.totals`), false},
		{"drop partitioned", inPassing(`DROP TABLE gone.events`), false},
		{"drop partition", inPassing(`DROP TABLE gone.events_1`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.fill(t, passing, "gone", "kept")
			base := look(raw)
			require.NoError(t, base.err)
			require.Empty(t, base.dangling())
			steps := s.statements(t, raw)
			for n, step := range steps {
				s.exec(t, `DROP DATABASE IF EXISTS dropped_tester_renamed WITH (FORCE)`)
				s.fill(t, passing, "gone", "kept")
				var mu sync.Mutex
				asked := 0
				var did error
				var doing sync.WaitGroup
				s.proxy.set(func(_, sql string) *pgproto3.ErrorResponse {
					mu.Lock()
					defer mu.Unlock()
					if asked++; asked == n+1 {
						if sql == "rollback" {
							// The change may need a lock that the transaction has until this very statement, so it can't be waited for here.
							doing.Go(func() { did = tc.do() })
						} else {
							did = tc.do()
						}
					}
					return nil
				}, nil)
				got := look(raw)
				s.proxy.set(nil, nil)
				doing.Wait()
				if !assert.NoError(t, did, step) || !assert.NoError(t, got.err, step) {
					continue
				}
				for _, l := range []struct {
					what      string
					want, got []string
				}{{"asset", base.assets, got.assets}, {"edge", base.lineage, got.lineage}, {"statistic", base.stats, got.stats}} {
					for _, m := range missing(only(l.want, stays), l.got) {
						// A database grows by a file when it is first connected to.
						if strings.Contains(m, stays+`","metric_name":"asset.size_bytes"`) {
							continue
						}
						t.Errorf("before %d %q the other database lost its %s %s", n+1, step, l.what, m)
					}
					if tc.whole {
						continue
					}
					for _, m := range missing(only(only(l.want, passing), "kept"), l.got) {
						if !strings.Contains(m, `"gone"`) {
							t.Errorf("before %d %q what stayed lost its %s %s", n+1, step, l.what, short(m))
						}
					}
				}
				held := len(only(got.assets, passing))
				t.Logf("%2d %-110s assets of passing %2d, not read %v, dangling %v", n+1, step, held, got.notRead, got.dangling())
			}
		})
	}
}

// Each statement in turn fails while everything is still there. Whatever is then missing from a run that succeeds has to be covered: an error, a part named as not read, or a database that arrives empty.
func TestDroppedTesterFaultsWhileEverythingIsThere(t *testing.T) {
	s := testerSetup(t)
	const first, second = "dropped_tester_first", "dropped_tester_second"
	t.Cleanup(func() {
		for _, d := range []string{first, second} {
			_, _ = s.admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+d+` WITH (FORCE)`)
		}
	})
	s.fill(t, first, "kept")
	s.fill(t, second, "kept")
	raw := s.raw(s.proxy.port, nil)
	base := look(raw)
	require.NoError(t, base.err)
	steps := s.statements(t, raw)
	unknown := func(db string) *pgproto3.ErrorResponse {
		return &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "3D000", Message: fmt.Sprintf("database %q does not exist", db)}
	}
	says := func(code, message string) func(*testerProxy) *pgproto3.ErrorResponse {
		return func(*testerProxy) *pgproto3.ErrorResponse {
			return &pgproto3.ErrorResponse{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: code, Message: message}
		}
	}
	for _, tc := range []struct {
		name string
		do   func(p *testerProxy) *pgproto3.ErrorResponse
		// after is how new connections are answered from then on.
		after func(string) *pgproto3.ErrorResponse
	}{
		{"statement timeout", says("57014", "canceling statement due to statement timeout"), nil},
		{"no permission", says("42501", "permission denied"), nil},
		{"connection cut once", func(p *testerProxy) *pgproto3.ErrorResponse { p.cut(); return nil }, nil},
		{"server gone for good", func(p *testerProxy) *pgproto3.ErrorResponse { p.cut(); return nil }, func(string) *pgproto3.ErrorResponse {
			return &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "57P03", Message: "the database system is shutting down"}
		}},
		{"pooler no longer knows any database", func(p *testerProxy) *pgproto3.ErrorResponse { return nil }, unknown},
		{"cut, and the pooler no longer knows any database", func(p *testerProxy) *pgproto3.ErrorResponse { p.cut(); return nil }, unknown},
		{"pooler no longer knows the second", func(p *testerProxy) *pgproto3.ErrorResponse { return nil }, func(db string) *pgproto3.ErrorResponse {
			if db == second {
				return unknown(db)
			}
			return nil
		}},
		{"too many connections", func(p *testerProxy) *pgproto3.ErrorResponse { return nil }, func(string) *pgproto3.ErrorResponse {
			return &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "53300", Message: "sorry, too many clients already"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for n, step := range steps {
				var mu sync.Mutex
				asked := 0
				s.proxy.set(func(string, string) *pgproto3.ErrorResponse {
					mu.Lock()
					asked++
					now := asked == n+1
					mu.Unlock()
					if !now {
						return nil
					}
					if tc.after != nil {
						s.proxy.mu.Lock()
						s.proxy.refuse = tc.after
						s.proxy.mu.Unlock()
					}
					return tc.do(s.proxy)
				}, nil)
				got := look(raw)
				s.proxy.set(nil, nil)
				if got.err != nil {
					t.Logf("%2d %-110s failed: %s", n+1, step, short(got.err.Error()))
					continue
				}
				state := ""
				for _, db := range []string{first, second} {
					want, have := only(base.assets, db), only(got.assets, db)
					names := func(lines []string) (out []string) {
						for _, l := range lines {
							var a struct{ Mrn string }
							_ = json.Unmarshal([]byte(l), &a)
							out = append(out, a.Mrn)
						}
						return out
					}
					lost := missing(names(want), names(have))
					said := len(only(got.notRead, db)) > 0
					state += fmt.Sprintf(" %s: %d of %d assets, named not read %v;", db, len(have), len(want), said)
					if len(have) == 0 && !said {
						t.Errorf("before %d %q the database %s was left out of a run that succeeded, though it is there", n+1, step, db)
					} else if len(lost) > 0 && !said && len(have) != 1 {
						t.Errorf("before %d %q %v are missing without a word", n+1, step, lost)
					}
				}
				t.Logf("%2d %-110s%s", n+1, step, state)
			}
		})
	}
}

// Schemas, tables, views and databases come and go for as long as whole runs are made, and each run has all of what stays.
func TestDroppedTesterWholeRunsWhileThingsComeAndGo(t *testing.T) {
	s := testerSetup(t)
	const churn, stays = "dropped_tester_churn", "dropped_tester_stays2"
	t.Cleanup(func() {
		for _, d := range []string{churn, stays, "dropped_tester_churn_a", "dropped_tester_churn_b", "dropped_tester_churn_c"} {
			_, _ = s.admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+d+` WITH (FORCE)`)
		}
	})
	s.fill(t, churn, "kept")
	s.fill(t, stays, "kept")
	raw := s.raw(int(s.dsn.Port), nil)
	base := look(raw)
	require.NoError(t, base.err)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(database string, f func(c *pgx.Conn)) {
		c := s.in(t, database)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = c.Close(context.Background()) }()
			for {
				select {
				case <-stop:
					return
				default:
					f(c)
				}
			}
		}()
	}
	made := testerObjects("gone")
	for i := range 3 {
		schema := fmt.Sprintf("gone%d", i)
		sql := strings.Replace(strings.ReplaceAll(made, "gone.", schema+"."), "CREATE SCHEMA S;", "CREATE SCHEMA "+schema+";", 1)
		loop(churn, func(c *pgx.Conn) {
			_, _ = c.Exec(context.Background(), sql)
			time.Sleep(5 * time.Millisecond)
			if i == 0 {
				_, _ = c.Exec(context.Background(), `DROP VIEW gone0.names CASCADE`)
				_, _ = c.Exec(context.Background(), `DROP TABLE gone0.events_1`)
				_, _ = c.Exec(context.Background(), `DROP TABLE gone0.events`)
			}
			_, _ = c.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
		})
	}
	for _, db := range []string{"dropped_tester_churn_a", "dropped_tester_churn_b", "dropped_tester_churn_c"} {
		loop("postgres", func(c *pgx.Conn) {
			_, _ = c.Exec(context.Background(), `CREATE DATABASE `+db+s.strategy())
			_, _ = c.Exec(context.Background(), `DROP DATABASE IF EXISTS `+db+` WITH (FORCE)`)
		})
	}
	names := func(lines []string) (out []string) {
		for _, l := range lines {
			var a struct{ Mrn string }
			_ = json.Unmarshal([]byte(l), &a)
			out = append(out, a.Mrn)
		}
		return out
	}
	var said bytes.Buffer
	was := log.Logger
	log.Logger = zerolog.New(&said).Level(zerolog.WarnLevel)
	defer func() { log.Logger = was }()
	ids := regexp.MustCompile(`[0-9]{3,}`)
	why := map[string]int{}
	counts := map[string]int{}
	runs, failed := 0, 0
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); runs++ {
		said.Reset()
		got := look(raw)
		for _, l := range strings.Split(said.String(), "\n") {
			if l != "" && !strings.Contains(l, "dropped_tester_churn_") {
				why[ids.ReplaceAllString(l, "N")]++
			}
		}
		if got.err != nil {
			failed++
			t.Logf("run %d failed: %v", runs, got.err)
			continue
		}
		if lost := missing(names(append(only(base.assets, stays), only(only(base.assets, churn), "kept")...)), names(got.assets)); len(lost) > 0 {
			counts["runs without tables that are there"]++
			if len(only(got.notRead, churn+`"`)) == 0 {
				counts["of these, not named as not read"]++
			}
		} else {
			for what, l := range map[string][2][]string{"asset with less detail": {base.assets, got.assets}, "edge": {base.lineage, got.lineage}, "statistic": {base.stats, got.stats}} {
				lost := missing(append(only(l[0], stays), only(only(l[0], churn), "kept")...), l[1])
				for _, m := range lost {
					// A database grows by a file when it is first connected to.
					if strings.Contains(m, stays+`","metric_name":"asset.size_bytes"`) {
						continue
					}
					counts["runs with a lost "+what]++
					break
				}
			}
		}
		if len(got.dangling()) > 0 {
			counts["runs with an edge to a table that isn't sent"]++
		}
	}
	close(stop)
	wg.Wait()
	t.Logf("%d runs, %d failed, %v", runs, failed, counts)
	for l, n := range why {
		t.Logf("%4d times %s", n, l)
	}
	assert.Zero(t, failed)
}

// The result as lines, for comparing two versions of the plugin on one server.
func TestDroppedTesterPrintsWhatItSees(t *testing.T) {
	out := os.Getenv("DROPPED_TESTER_OUT")
	if out == "" {
		t.Skip("skipping: DROPPED_TESTER_OUT names no file")
	}
	s := testerSetup(t)
	more := pluginsdk.RawConfig{}
	if m := os.Getenv("DROPPED_TESTER_CONFIG"); m != "" {
		require.NoError(t, json.Unmarshal([]byte(m), &more))
	}
	started := time.Now()
	got := look(s.raw(int(s.dsn.Port), more))
	t.Logf("took %s", time.Since(started))
	text := fmt.Sprintf("error %v\n%s\n%s\n%s\n%s\n", got.err, strings.Join(got.assets, "\n"), strings.Join(got.lineage, "\n"), strings.Join(got.stats, "\n"), strings.Join(got.notRead, "\n"))
	require.NoError(t, os.WriteFile(out, []byte(text), 0o600)) //nolint:gosec // G703: whoever runs the test names the file
}

// A pool replaces a connection after two minutes. When reading the sizes takes that long and the new connection is answered with "database does not exist", as a pooler does for one it is no longer set up for, that says nothing of the database whose size was asked for.
func TestDroppedTesterAPoolersAnswerWhileTheSizesAreRead(t *testing.T) {
	s := testerSetup(t)
	if testing.Short() {
		t.Skip("skipping: takes over two minutes")
	}
	const there, next = "dropped_tester_there", "dropped_tester_there_too"
	t.Cleanup(func() {
		_, _ = s.admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+there+` WITH (FORCE)`)
		_, _ = s.admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+next+` WITH (FORCE)`)
	})
	s.fill(t, there, "kept")
	s.fill(t, next, "kept")
	var once sync.Once
	s.proxy.set(func(_, sql string) *pgproto3.ErrorResponse {
		if strings.Contains(sql, "pg_database_size") {
			once.Do(func() {
				s.proxy.mu.Lock()
				s.proxy.refuse = func(db string) *pgproto3.ErrorResponse {
					return &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "3D000", Message: fmt.Sprintf("database %q does not exist", db)}
				}
				s.proxy.mu.Unlock()
				time.Sleep(135 * time.Second)
			})
		}
		return nil
	}, nil)
	got := look(s.raw(s.proxy.port, nil))
	s.proxy.set(nil, nil)
	t.Logf("error %v, %d assets, not read %v", got.err, len(got.assets), got.notRead)
	if got.err == nil {
		for _, db := range []string{there, next} {
			assert.NotEmpty(t, append(only(got.assets, db+`"`), only(got.notRead, db+`"`)...), "%s is there, and is neither listed nor named as not read", db)
		}
	}
}

// The database goes between the moment the server finds its row and the moment it measures it, too short to hit at will: the answer is the one this very server gives for a database that isn't there, sent once the database is dropped.
func TestDroppedTesterWhatTheServerSaysOfTheSizeOfADroppedDatabase(t *testing.T) {
	s := testerSetup(t)
	const passing, stays = "dropped_tester_passing", "dropped_tester_stays"
	t.Cleanup(func() {
		for _, d := range []string{passing, stays} {
			_, _ = s.admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+d+` WITH (FORCE)`)
		}
	})
	s.fill(t, passing, "kept")
	s.fill(t, stays, "kept")
	var size *int64
	var said *pgconn.PgError
	err := s.admin.QueryRow(context.Background(), `SELECT pg_catalog.pg_database_size(4000000000::oid)`).Scan(&size)
	if err == nil && size == nil {
		t.Skip("skipping: this PostgreSQL version gives no size and no error, so there is nothing to replay")
	}
	require.ErrorAs(t, err, &said)
	t.Logf("the server says %s %s", said.Code, said.Message)
	s.proxy.set(func(_, sql string) *pgproto3.ErrorResponse {
		if !strings.Contains(sql, "pg_database_size") || !strings.Contains(sql, passing) {
			return nil
		}
		_, err := s.admin.Exec(context.Background(), `DROP DATABASE `+passing+` WITH (FORCE)`)
		assert.NoError(t, err)
		return &pgproto3.ErrorResponse{Severity: said.Severity, SeverityUnlocalized: said.SeverityUnlocalized, Code: said.Code, Message: said.Message}
	}, nil)
	got := look(s.raw(s.proxy.port, nil))
	require.NoError(t, got.err)
	assert.Empty(t, only(got.assets, passing))
	assert.NotEmpty(t, only(got.assets, stays))
}

// Whatever the server says of a size, a database is left out only once the server also says that it no longer lists it.
func TestDroppedTesterOnlyAClearNoLeavesADatabaseOut(t *testing.T) {
	s := testerSetup(t)
	const passing, stays = "dropped_tester_passing", "dropped_tester_stays"
	t.Cleanup(func() {
		for _, d := range []string{passing, stays} {
			_, _ = s.admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+d+` WITH (FORCE)`)
		}
	})
	s.fill(t, stays, "kept")
	refusal := func(code string) *pgproto3.ErrorResponse {
		return &pgproto3.ErrorResponse{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: code, Message: "refused"}
	}
	for _, code := range []string{"3D000", "42704", "42501", "57014", "XX000"} {
		for _, tc := range []struct {
			name           string
			dropped, asked bool
			leftOut        bool
		}{
			{"still there", false, true, false},
			{"dropped", true, true, true},
			{"dropped, and the question is refused", true, false, false},
			{"still there, and the question is refused", false, false, false},
		} {
			t.Run(code+" "+tc.name, func(t *testing.T) {
				s.fill(t, passing, "kept")
				s.proxy.set(func(_, sql string) *pgproto3.ErrorResponse {
					switch {
					case strings.Contains(sql, "pg_database_size") && strings.Contains(sql, passing):
						if tc.dropped {
							_, err := s.admin.Exec(context.Background(), `DROP DATABASE `+passing+` WITH (FORCE)`)
							assert.NoError(t, err)
						}
						return refusal(code)
					case strings.Contains(sql, "EXISTS (SELECT 1 FROM pg_catalog.pg_database") && !tc.asked:
						return refusal("57014")
					}
					return nil
				}, nil)
				got := look(s.raw(s.proxy.port, nil))
				s.proxy.set(nil, nil)
				if !tc.leftOut {
					require.Error(t, got.err)
					return
				}
				require.NoError(t, got.err)
				assert.Empty(t, only(got.assets, passing))
				assert.NotEmpty(t, only(got.assets, stays))
			})
		}
	}
}
