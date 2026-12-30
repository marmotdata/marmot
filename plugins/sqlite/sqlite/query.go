package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Marmot keeps this plugin's process long-running and may call it concurrently, once for each source that uses the plugin, so the query path never reads the Source's config (which the SDK rewrites on every call) and instead keeps one read-only connection per config, keyed by a hash of it.
//
// The database file is opened with mode=ro, which stops SQLite creating or writing to it at the pager level, and _query_only=1 adds a PRAGMA-level guard on top. Those two are the hard boundary; everything else in this file (the statement checks and the bytecode scan) is a second line of defence against things mode=ro alone does not cover: ATTACH widens what a connection can read without writing anything, some PRAGMAs take effect the moment a statement is prepared rather than when it runs, and a crafted multi-statement call can make modernc.org/sqlite step straight through a later statement that was never checked at all.

const executeChunkRows = 500

var (
	errReadOnly           = errors.New("only read statements can run through Marmot")
	errMultipleStatements = errors.New("only one statement can run per call")
)

// connIdleTTL is how long a connection can go unused before it is closed.
const connIdleTTL = 10 * time.Minute

// marmotIdentity is who runs the statements Marmot starts by itself.
const marmotIdentity = "marmot"

// queryConns holds one connection per source config. Several sources served by the same plugin process are queried at once, so each keeps its own connection rather than closing another source's.
type queryConns struct {
	mu    sync.Mutex
	conns map[string]*cachedConn
}

type cachedConn struct {
	db       *sql.DB
	cleanup  func() // removes the local copy filesource may have downloaded
	lastUsed time.Time
	// users counts the calls that use it now. local says that it reads the configured file itself, which others may want to write, and letGo that Marmot read it by itself meanwhile, so that whoever uses it last closes it.
	users        int
	local, letGo bool
}

func (c *cachedConn) close() {
	_ = c.db.Close()
	c.cleanup()
}

// connect returns a live read-only connection for the config, reusing the cached one when it still answers a ping, and what ends its use.
func (s *Source) connect(ctx context.Context, raw pluginsdk.RawConfig, identity string) (*sql.DB, func(), error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	hash := configHash(config)

	if c := s.query.get(hash); c != nil {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := c.db.PingContext(pingCtx)
		cancel()
		if err == nil {
			return c.db, func() { s.query.release(hash, c, identity) }, nil
		}
		log.Warn().Err(err).Msg("Cached SQLite query connection failed ping, reconnecting")
		s.query.drop(hash, c)
	}

	// Resolving an S3 or git path can take seconds, so it happens outside the lock and never holds up queries to other sources. The local copy is kept, not cleaned up here, because the connection reads from it for as long as it stays cached.
	localPath, cleanup, err := filesource.ResolveFilePath(ctx, config.FileSourceConfig, config.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving file path: %w", err)
	}

	db, err := sql.Open("sqlite", queryDSN(localPath))
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	db.SetMaxOpenConns(5)
	db.SetConnMaxIdleTime(5 * time.Minute)

	// Longer than the busy_timeout, so that a file somebody writes to is said to be locked
	pingCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		cleanup()
		return nil, nil, fmt.Errorf("connecting to SQLite: %w", err)
	}

	c := s.query.put(hash, &cachedConn{db: db, cleanup: cleanup, local: localPath == config.Path})
	return c.db, func() { s.query.release(hash, c, identity) }, nil
}

// queryDSN builds a read-only connection string for the data query path. mode=ro is SQLite's own URI option and is validated by SQLite itself against the open flags, not by modernc.org/sqlite's DSN parsing; _query_only is that driver's shorthand for PRAGMA query_only, applied to every connection this DSN opens, including ones the pool opens later to replace one that failed its ping.
func queryDSN(path string) string {
	u := url.URL{Scheme: "file", Path: path}
	u.RawQuery = "mode=ro&_query_only=1&_pragma=busy_timeout(5000)"
	return u.String()
}

func (q *queryConns) get(hash string) *cachedConn {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	q.closeIdle(now)
	if c, ok := q.conns[hash]; ok {
		c.lastUsed = now
		c.users++
		return c
	}
	return nil
}

// put caches a newly opened connection, or keeps the one another call opened for the same config meanwhile and closes this one.
func (q *queryConns) put(hash string, fresh *cachedConn) *cachedConn {
	q.mu.Lock()
	defer q.mu.Unlock()
	if c, ok := q.conns[hash]; ok {
		go fresh.close()
		c.lastUsed = time.Now()
		c.users++
		return c
	}
	if q.conns == nil {
		q.conns = make(map[string]*cachedConn)
	}
	fresh.lastUsed = time.Now()
	fresh.users = 1
	q.conns[hash] = fresh
	return fresh
}

// release ends a call's use of a connection. One that Marmot used by itself closes as soon as nobody uses it, so that counting never keeps a file from whoever writes it.
func (q *queryConns) release(hash string, c *cachedConn, identity string) {
	q.mu.Lock()
	c.users--
	c.letGo = c.letGo || c.local && identity == marmotIdentity
	last := c.letGo && c.users == 0 && q.conns[hash] == c
	if last {
		delete(q.conns, hash)
	}
	q.mu.Unlock()
	if last {
		c.close()
	}
}

// drop removes a connection that failed its ping, unless it has already been replaced.
func (q *queryConns) drop(hash string, stale *cachedConn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.conns[hash] == stale {
		delete(q.conns, hash)
		go stale.close()
	}
}

// closeIdle closes connections unused for connIdleTTL. Close waits for queries still running, so it runs in the background.
func (q *queryConns) closeIdle(now time.Time) {
	for hash, c := range q.conns {
		if now.Sub(c.lastUsed) > connIdleTTL {
			delete(q.conns, hash)
			go c.close()
		}
	}
}

// sayBusy marks the error of a file that another program holds, which Marmot tries again after the next run.
func sayBusy(err error) error {
	if err != nil && strings.Contains(err.Error(), "(SQLITE_BUSY") {
		return status.Error(codes.Aborted, err.Error())
	}
	return err
}

func configHash(c *Config) string {
	data, err := json.Marshal(c) //nolint:gosec // G117: hashed in memory as a cache key, never stored or logged
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readKeywords are the leading keywords of a statement that can only read. SQLite also allows a bare compound-select element of the form TABLE t, equivalent to SELECT * FROM t, so it is accepted alongside the usual three. Anything else, including PRAGMA, is refused before SQLite ever sees it: a PRAGMA's effect can take hold the moment the statement is prepared, which happens during planning too, well before Marmot has decided whether the caller may run it.
var readKeywords = map[string]bool{"select": true, "with": true, "values": true, "table": true}

// syntax is SQLite's.
var syntax = sqlSyntax{lineComments: []string{"--"}, flat: true, names: "\"`[", texts: `'`}

// checkStatement refuses anything that is not a single read statement, before the statement is prepared for real: a second statement hidden after a semicolon, a write, ATTACH or DETACH (ATTACH can bring in another file under a connection that was opened read-only, widening what the caller can read), PRAGMA, VACUUM and a call to load_extension anywhere in the text.
func checkStatement(statement string) error {
	words, err := syntax.read(statement)
	if err != nil {
		return fmt.Errorf("%w: %w", errReadOnly, err)
	}
	if _, single := words.single(); !single {
		return errMultipleStatements
	}
	if words.first().kind != kindWord || !readKeywords[words.first().text] {
		return errReadOnly
	}
	// load_extension is the one SQL function that can pull in native code. The engine refuses it already, as this driver has no way to allow it
	if words.called(func(name string) bool { return name == "load_extension" }) {
		return errReadOnly
	}
	return nil
}

// writeOpcodes are the SQLite VDBE opcodes that change a database. They catch what checkStatement's keyword check cannot: a write hidden behind a leading WITH, such as "WITH t AS (SELECT 1) UPDATE users SET ...", which reads as a read until the engine's own compiled plan is inspected.
var writeOpcodes = map[string]bool{
	"OpenWrite": true, "Insert": true, "IdxInsert": true,
	"Delete": true, "IdxDelete": true, "Clear": true,
	"CreateBtree": true, "DropTable": true, "DropIndex": true,
	"DropTrigger": true, "Destroy": true, "VUpdate": true,
}

// scratchCursorOpcodes open a cursor on storage SQLite builds for one statement and throws away: an automatic index for a join on an unindexed column, a sorter for GROUP BY or ORDER BY, an ephemeral table for DISTINCT, IN or a subquery. Filling one compiles to the same Insert and IdxInsert opcodes as writing to the database, so writes are judged by the cursor they go to, not by the opcode alone.
var scratchCursorOpcodes = map[string]bool{
	"OpenEphemeral": true, "OpenAutoindex": true, "SorterOpen": true, "OpenPseudo": true,
}

// cursorWriteOpcodes write through the cursor named by P1, so they only change the database when that cursor is not scratch. The other write opcodes act on b-trees by root page, never on scratch storage, and always count.
var cursorWriteOpcodes = map[string]bool{
	"Insert": true, "IdxInsert": true, "Delete": true, "IdxDelete": true,
}

// writesDatabase reports whether a compiled program changes the database rather than only the scratch storage the engine builds while it reads.
func writesDatabase(program []explainRow) bool {
	scratch := map[int64]bool{}
	for _, instr := range program {
		switch {
		case scratchCursorOpcodes[instr.Opcode]:
			scratch[instr.P1] = true
		case instr.Opcode == "OpenDup":
			// A duplicate of an ephemeral cursor reads and writes the same scratch table
			scratch[instr.P1] = scratch[instr.P2]
		case instr.Opcode == "OpenRead" || instr.Opcode == "OpenWrite":
			// A cursor number can be reused; once it opens a real b-tree it is no longer scratch
			scratch[instr.P1] = false
		}
		if cursorWriteOpcodes[instr.Opcode] {
			if !scratch[instr.P1] {
				return true
			}
			continue
		}
		if writeOpcodes[instr.Opcode] {
			return true
		}
	}
	return false
}

// explainRow is one instruction of EXPLAIN <statement>'s bytecode listing.
type explainRow struct {
	Addr       int64
	Opcode     string
	P1, P2, P3 int64
	P4         sql.NullString
	P5         int64
	Comment    sql.NullString
}

// explainProgram runs EXPLAIN on statement and returns the bytecode program SQLite compiled for it. EXPLAIN only compiles a statement; the program it returns is never stepped, so this has no side effect beyond whatever a PRAGMA already had at prepare time, which checkStatement has refused by the time this is called.
func explainProgram(ctx context.Context, db *sql.DB, statement string) ([]explainRow, error) {
	rows, err := db.QueryContext(ctx, "EXPLAIN "+statement)
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	defer rows.Close()

	var program []explainRow
	for rows.Next() {
		var r explainRow
		if err := rows.Scan(&r.Addr, &r.Opcode, &r.P1, &r.P2, &r.P3, &r.P4, &r.P5, &r.Comment); err != nil {
			return nil, fmt.Errorf("scanning bytecode: %w", err)
		}
		program = append(program, r)
	}
	return program, rows.Err()
}

// schemaObjectAt maps a root page a statement opens for reading back to the table that owns it, the same way discovery names it: a table's own sqlite_master row gives its name directly, an index's row gives its owning table's name through tbl_name. A view never needs resolving this way, because it has no root page of its own; SQLite always reads a view by reading the base tables underneath it, which is what this function sees instead.
func schemaObjectAt(ctx context.Context, db *sql.DB, rootPage int64) (table string, ok bool) {
	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var objType, name, tblName string
	err := db.QueryRowContext(queryCtx,
		"SELECT type, name, tbl_name FROM sqlite_master WHERE rootpage = ?", rootPage,
	).Scan(&objType, &name, &tblName)
	if err != nil {
		return "", false
	}

	switch objType {
	case "table":
		return name, true
	case "index":
		return tblName, true
	default:
		return "", false
	}
}

// PlanQuery asks SQLite what a statement's compiled bytecode would touch, via EXPLAIN, which returns that bytecode as rows rather than running it, so planning stays free of side effects as long as the statement reached EXPLAIN in the first place: checkStatement refuses anything that could still act on preparation alone before that happens. Each table the bytecode opens for reading is mapped to the MRN discovery would give it, so grants written against catalogued assets bind on the query path too. Because SQLite always reads a view by reading its base tables, a statement over a view is reported against those tables rather than the view, which matches how the PostgreSQL and Trino plugins report a view's query-time reads too.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (_ *pluginsdk.QueryPlan, err error) {
	defer func() { err = sayBusy(err) }()
	if err := checkStatement(req.Statement); err != nil {
		return nil, err
	}
	db, release, err := s.connect(ctx, raw, req.Identity)
	if err != nil {
		return nil, err
	}
	defer release()
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}

	program, err := explainProgram(ctx, db, req.Statement)
	if err != nil {
		return nil, err
	}

	if writesDatabase(program) {
		return nil, errReadOnly
	}
	rootPages := map[int64]bool{}
	var incomplete bool
	for _, instr := range program {
		if instr.Opcode == "VOpen" {
			// A table-valued function such as pragma_table_info or json_each can be pointed at any table through an argument the bytecode never names, so the plan cannot promise it lists everything the statement reads.
			incomplete = true
		}
		if callOpcodes[instr.Opcode] && !harmlessCall(instr.P4.String) {
			incomplete = true
		}
		// p3 is the database the cursor opens in; 0 is main. ATTACH is refused by checkStatement, so anything else is sqlite_temp_master
		if instr.Opcode == "OpenRead" || instr.Opcode == "ReopenIdx" {
			rootPages[instr.P2] = true
			incomplete = incomplete || instr.P3 != 0
		}
	}

	plan := &pluginsdk.QueryPlan{Incomplete: incomplete}
	seen := map[string]bool{}
	for page := range rootPages {
		table, ok := schemaObjectAt(ctx, db, page)
		// Not in the list of objects is sqlite_master itself, which shows how every table is defined. The engine's own tables, such as sqlite_stat4, hold values out of others
		if !ok || strings.HasPrefix(strings.ToLower(table), "sqlite_") {
			plan.Incomplete = true
			continue
		}
		tableMRN := assetMRN(config, "Table", table)
		if !seen[tableMRN] {
			seen[tableMRN] = true
			plan.ReferencedMRNs = append(plan.ReferencedMRNs, tableMRN)
		}
	}
	sort.Strings(plan.ReferencedMRNs)
	return plan, nil
}

// ExecuteQuery runs the statement against the same read-only connection PlanQuery would use and streams rows back in chunks, the first carrying the column schema. Marmot always plans a statement before executing it, so a write or a hidden second statement has already been refused by PlanQuery; checkStatement still runs again here rather than trusting that call order, because the connection's mode=ro and query_only, not Marmot's sequencing, are what actually keep a statement from changing the database.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) (err error) {
	defer func() { err = sayBusy(err) }()
	if err := checkStatement(req.Statement); err != nil {
		return err
	}
	db, release, err := s.connect(ctx, raw, req.Identity)
	if err != nil {
		return err
	}
	defer release()

	rows, err := db.QueryContext(ctx, req.Statement)
	if err != nil {
		return fmt.Errorf("executing statement: %w", err)
	}
	defer rows.Close()

	return streamRows(rows, req.MaxRows, emit)
}

// streamRows sends rows to emit in chunks of executeChunkRows, stopping at
// maxRows when it is set.
func streamRows(rows *sql.Rows, maxRows int64, emit func(pluginsdk.QueryResultChunk) error) error {
	columnNames, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("reading columns: %w", err)
	}
	columns := make([]pluginsdk.QueryColumn, len(columnNames))
	for i, name := range columnNames {
		columns[i] = pluginsdk.QueryColumn{Name: name}
	}
	if columnTypes, err := rows.ColumnTypes(); err == nil {
		for i, ct := range columnTypes {
			columns[i].Type = strings.ToLower(ct.DatabaseTypeName())
		}
	}

	chunk := pluginsdk.QueryResultChunk{Columns: columns}
	var sent int64
	for rows.Next() {
		values := make([]any, len(columnNames))
		pointers := make([]any, len(columnNames))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return fmt.Errorf("scanning row: %w", err)
		}
		for i, v := range values {
			// A BLOB column scans as []byte, which json.Marshal would otherwise turn into base64 with nothing downstream aware it needs decoding back.
			if b, ok := v.([]byte); ok {
				values[i] = string(b)
			}
		}

		chunk.Rows = append(chunk.Rows, values)
		sent++
		if maxRows > 0 && sent >= maxRows {
			break
		}
		if len(chunk.Rows) >= executeChunkRows {
			if err := emit(chunk); err != nil {
				return err
			}
			chunk = pluginsdk.QueryResultChunk{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterating rows: %w", err)
	}

	// Always emit the final chunk, even empty, so the schema reaches the
	// host for zero-row results.
	if len(chunk.Rows) > 0 || chunk.Columns != nil {
		return emit(chunk)
	}
	return nil
}
