package sample

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// reader stands in for the PostgreSQL plugin: it signs in as the pipeline's config says and sends the tables and views it sees there.
type reader struct {
	fails error
	runs  int
	// meanwhile is done while the pipeline runs.
	meanwhile func()
}

func (*reader) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) { return c, nil }

func (p *reader) Discover(ctx context.Context, c plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	p.runs++
	if p.meanwhile != nil {
		p.meanwhile()
	}
	if p.fails != nil {
		return nil, p.fails
	}
	conn, err := pgx.Connect(ctx, fmt.Sprintf("host=%v port=%v user=%v password=%v dbname=%v sslmode=%v", c["host"], c["port"], c["user"], c["password"], c["query_database"], c["ssl_mode"]))
	if err != nil {
		return nil, err
	}
	defer closeConn(conn)
	rows, err := conn.Query(ctx, "SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = 'public'")
	if err != nil {
		return nil, err
	}
	out := &plugin.DiscoveryResult{}
	var name, kind string
	_, err = pgx.ForEachRow(rows, []any{&name, &kind}, func() error {
		n, k := name, map[string]string{"BASE TABLE": "Table", "VIEW": "View"}[kind]
		at := mrn.Asset(k, "PostgreSQL", fmt.Sprintf("%v.public.%s", c["query_database"], n)).String()
		out.Assets = append(out.Assets, asset.Asset{Name: &n, MRN: &at, Type: k, Providers: []string{"PostgreSQL"}, Schema: map[string]string{}, Metadata: map[string]any{}})
		return nil
	})
	return out, err
}

// marmot is a Marmot with only what the sample needs, on a database of its own, with the pipelines running.
func marmot(t *testing.T) (*Sample, *reader) {
	t.Helper()
	server, db := copied(t), pgtest.TempDB(t)
	recorder := unmeasured{}
	assets := asset.NewService(asset.NewPostgresRepository(db, recorder))
	edges := lineage.NewService(lineage.NewPostgresRepository(db), assets)
	terms := glossary.NewService(glossary.NewPostgresRepository(db, recorder))
	ran := runs.NewService(runs.NewPostgresRepository(db), assets, edges, terms, assetdocs.NewService(assetdocs.NewPostgresRepository(db)), recorder)
	pipelines := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	secrets, err := crypto.NewEncryptor(key)
	require.NoError(t, err)

	// The registry of its own runs the pipeline. The one for all says which settings are secret.
	postgres, registry, state := &reader{}, plugin.NewRegistry(), plugin.GetLoadState()
	for _, r := range []*plugin.Registry{registry, plugin.GetRegistry()} {
		r.Replace(pluginsdk.Meta{ID: pluginID, Name: "PostgreSQL", ConfigSpec: []pluginsdk.ConfigField{{Name: "password", Sensitive: true}}}, postgres)
	}
	state.MarkReady()
	scheduler := runs.NewScheduler(pipelines, ran, secrets, registry, state, &runs.SchedulerConfig{DB: db, SchedulerInterval: 50 * time.Millisecond})
	require.NoError(t, scheduler.Start(context.Background()))
	t.Cleanup(scheduler.Stop)

	return New(Deps{
		DB: db, Server: server, Assets: assets, Details: assetdetail.NewStore(db), Docs: docs.NewService(docs.NewPostgresRepository(db)), Glossary: terms,
		Knowledge: knowledge.NewService(knowledge.NewPostgresRepository(db)), Lineage: edges, Pipelines: pipelines, Teams: team.NewService(team.NewPostgresRepository(db)),
		Encryptor: secrets, Ready: state.Done(),
	}), postgres
}

// unmeasured does the work of a recorder without counting any of it.
type unmeasured struct{ metrics.Recorder }

func (unmeasured) RecordDBQuery(context.Context, string, time.Duration, bool) {}

func count(t *testing.T, db *pgxpool.Pool, from string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(context.Background(), "SELECT count(*) FROM "+from, args...).Scan(&n), from)
	return n
}

func TestLoad(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := marmot(t)
	s.Server.filled = "" // It is filled as people's is.
	before, err := s.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, Absent, before.State)
	require.Empty(t, before.Questions)

	require.NoError(t, s.Load(ctx, "someone"))
	c, err := readCatalog(time.Now())
	require.NoError(t, err)

	for _, table := range c.Tables {
		require.Equal(t, 1, count(t, s.DB, "assets WHERE name = $1 AND type IN ('Table', 'View')", table.Name), table.Name)
		require.Equal(t, len(table.Owners), count(t, s.DB, "asset_owners o JOIN assets a ON a.id = o.asset_id JOIN teams m ON m.id = o.team_id WHERE a.name = $1 AND m.name = ANY($2)", table.Name, table.Owners), table.Name)
		require.Equal(t, len(table.Terms), count(t, s.DB, "asset_terms x JOIN assets a ON a.id = x.asset_id JOIN glossary_terms g ON g.id = x.glossary_term_id WHERE a.name = $1 AND g.name = ANY($2)", table.Name, table.Terms), table.Name)
	}
	require.Equal(t, len(c.Teams), count(t, s.DB, "teams"))
	require.Equal(t, len(c.Terms), count(t, s.DB, "glossary_terms WHERE deleted_at IS NULL"))
	require.Equal(t, len(c.Tables)+len(c.Others)+len(c.Knowledge), count(t, s.DB, "assets"))
	require.Equal(t, 1, count(t, s.DB, "lineage_edges e JOIN assets a ON a.mrn = e.source_mrn JOIN assets b ON b.mrn = e.target_mrn WHERE a.name = 'Ticket till' AND b.name = 'bookings'"))
	require.Equal(t, 1, count(t, s.DB, "lineage_edges e JOIN assets a ON a.mrn = e.source_mrn JOIN assets b ON b.mrn = e.target_mrn WHERE a.name = 'daily_takings' AND b.name = 'Monday takings'"))
	require.Equal(t, len(c.Knowledge), count(t, s.DB, "knowledge_entries"))
	require.Equal(t, len(c.Knowledge), count(t, s.DB, "doc_pages"))
	require.Equal(t, 0, count(t, s.DB, "doc_pages WHERE content LIKE '%{{%'"))

	after, err := s.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, Loaded, after.State)
	require.Equal(t, c.Questions, after.Questions)

	r, err := s.read(ctx)
	require.NoError(t, err)
	require.Len(t, r.Assets, count(t, s.DB, "assets"), "every asset is written down")
	require.Nil(t, r.Making)

	// The password is only ever stored encrypted.
	p, err := s.Pipelines.GetSchedule(ctx, r.Pipeline)
	require.NoError(t, err)
	require.True(t, crypto.LooksEncrypted(fmt.Sprint(p.Config["password"])))

	require.ErrorIs(t, s.Load(ctx, "someone else"), ErrLoaded)
}

func TestLoadIsRefusedWhereThereIsSomethingElse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, postgres := marmot(t)
	_, err := s.Teams.CreateTeam(ctx, "Ours", "", nil)
	require.NoError(t, err)
	require.ErrorIs(t, s.Load(ctx, "someone"), ErrNotEmpty)
	s.Start(ctx)
	require.Zero(t, postgres.runs)
	database, role := exists(t, s.Server)
	require.False(t, database || role)
	require.Equal(t, 1, count(t, s.DB, "teams"))
}

func TestTwoLoadsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, postgres := marmot(t)
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- s.Load(ctx, "someone") }()
	}
	a, b := <-errs, <-errs
	if a == nil {
		a, b = b, a
	}
	require.NoError(t, b)
	require.True(t, errors.Is(a, ErrBusy) || errors.Is(a, ErrLoaded), "%v", a)
	require.Equal(t, 1, postgres.runs)
}

// tables is every table with how many rows it has, but for the settings, which the tests look at one by one, and counts of nothing of a whole kind, such as teams.
func tables(t *testing.T, db *pgxpool.Pool) map[string]int {
	t.Helper()
	rows, err := db.Query(context.Background(), "SELECT format('%I.%I', schemaname, tablename) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')")
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.Greater(t, len(names), 50)
	out := map[string]int{}
	for _, n := range names {
		switch n {
		case "public.instance_settings":
		case "public.summary_counts":
			out[n] = count(t, db, n+" WHERE NOT (dimension = 'entity_type' AND count = 0)")
		default:
			out[n] = count(t, db, n)
		}
	}
	return out
}

// failingWrite makes only the nth time the sample's record is written fail.
func failingWrite(n int) func(*testing.T, *Sample, *reader) {
	return func(t *testing.T, s *Sample, _ *reader) {
		_, err := s.DB.Exec(context.Background(), fmt.Sprintf(`CREATE SEQUENCE writes;
			CREATE FUNCTION fail_once() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN IF nextval(''writes'') = %d THEN RAISE EXCEPTION ''broken''; END IF; RETURN NEW; END';
			CREATE TRIGGER fail_once AFTER INSERT OR UPDATE ON instance_settings FOR EACH ROW EXECUTE FUNCTION fail_once()`, n))
		require.NoError(t, err)
	}
}

func TestALoadStoppedWhileItMakesTheDatabaseLeavesNothing(t *testing.T) {
	t.Parallel()
	s, _ := marmot(t)
	s.Server.filled = "" // It is filled as people's is.
	before := tables(t, s.DB)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for ctx.Err() == nil {
			if db, _ := exists(t, s.Server); db {
				cancel()
			}
		}
	}()
	require.Error(t, s.Load(ctx, "someone"))
	require.Equal(t, before, tables(t, s.DB))
	database, role := exists(t, s.Server)
	require.False(t, database || role)
}

func TestAFailedLoadLeavesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, breaks := range map[string]func(*testing.T, *Sample, *reader){
		"the run": func(_ *testing.T, _ *Sample, p *reader) { p.fails = errors.New("no such host") },
		"the last thing it makes": func(t *testing.T, s *Sample, _ *reader) {
			_, err := s.DB.Exec(ctx, "ALTER TABLE doc_pages ADD CONSTRAINT broken CHECK (title <> 'Refunds')")
			require.NoError(t, err)
		},
		"the first thing it writes down": failingWrite(2),
		"the pipeline it writes down":    failingWrite(3),
		"a term it writes down":          failingWrite(11),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, postgres := marmot(t)
			before := tables(t, s.DB)
			breaks(t, s, postgres)
			require.Error(t, s.Load(ctx, "someone"))
			require.Equal(t, before, tables(t, s.DB))
			database, role := exists(t, s.Server)
			require.False(t, database || role)
			st, err := s.Status(ctx)
			require.NoError(t, err)
			require.Equal(t, Absent, st.State)
			require.True(t, st.Failed)
		})
	}
}

// A Marmot that is stopped in the middle of a load leaves its record as it was then, so the next load is tried from each of them.
func TestALoadThatWasCutShortIsClearedUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := marmot(t)
	_, err := s.DB.Exec(ctx, `CREATE TABLE seen (n serial, value jsonb);
		CREATE FUNCTION see() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN INSERT INTO seen (value) VALUES (NEW.value); RETURN NEW; END';
		CREATE TRIGGER see AFTER INSERT OR UPDATE ON instance_settings FOR EACH ROW EXECUTE FUNCTION see()`)
	require.NoError(t, err)
	before := tables(t, s.DB)
	require.NoError(t, s.Load(ctx, "someone"))
	rows, err := s.DB.Query(ctx, "SELECT value FROM seen WHERE value ->> 'state' = 'loading' AND value -> 'making' ->> 'kind' IS NOT NULL ORDER BY n")
	require.NoError(t, err)
	records, err := pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
	require.NoError(t, err)
	require.Greater(t, len(records), 8)

	// Everything up to and with the thing being made is there; what a load makes later is not, so it is taken out by hand here.
	last := records[len(records)-1]
	_, err = s.DB.Exec(ctx, "UPDATE instance_settings SET value = $1 WHERE key = $2", last, SettingKey)
	require.NoError(t, err)
	r, err := s.read(ctx)
	require.NoError(t, err)
	require.NoError(t, s.undo(ctx, r))
	_, err = s.DB.Exec(ctx, "DELETE FROM seen")
	require.NoError(t, err)
	require.Equal(t, before, tables(t, s.DB))

	// And the way it happens: the next start clears up and loads.
	s.Start(ctx)
	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, Loaded, st.State)
}
