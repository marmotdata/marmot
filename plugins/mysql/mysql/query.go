package mysql

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Marmot keeps this plugin's process long-running and may call it
// concurrently, once for each source that uses the plugin, so the query path
// never reads the Source's config (which the SDK rewrites on every call) and
// instead keeps one connection pool per config, keyed by a hash of it. The
// pool is shared by every caller of that source, whatever their own grants,
// so nothing one call leaves on a connection may still be there for another
// call that happens to be handed the same one; see openQueryDB.
//
// Every statement is planned and run inside a START TRANSACTION READ ONLY
// transaction that is always rolled back, and the DSN this plugin opens for
// queries leaves multiStatements unset, so the server accepts at most one
// statement per call. MySQL itself then refuses a write inside that
// transaction, but it does not refuse SELECT ... INTO OUTFILE or DUMPFILE,
// which write a file rather than a table, nor a locking read such as FOR
// UPDATE, FOR SHARE or LOCK IN SHARE MODE, so those are refused here before
// anything reaches the engine. A user variable (@name) is refused outright
// for the same reason: unlike the transaction, it survives a rollback for as
// long as the session does, so a value one call stashes in one is still
// there for a later call to read back, on whatever connection the pool hands
// it. The connecting user's own privileges remain the hard boundary on what
// it can read.

const executeChunkRows = 500

var errReadOnly = errors.New("only read queries can run through Marmot")

// connIdleTTL is how long a connection can go unused before it is closed.
const connIdleTTL = 10 * time.Minute

// queryConns holds one connection per source config. Several sources served
// by the same plugin process are queried at once, so each keeps its own
// connection rather than closing another source's.
type queryConns struct {
	mu    sync.Mutex
	conns map[string]*cachedConn
}

type cachedConn struct {
	db       *sql.DB
	lastUsed time.Time
}

// connect returns the connection pool for the config, opening and caching
// one if none is cached yet. go-sql-driver's ResetSession only checks that a
// pooled connection is still live; it does not clear session state such as
// user variables, so that is left to openQueryDB's pool settings instead.
//
// A source signing in with Marmot's identity gets a pool of its own, closed
// by the release connect returns, since its passwords are made from this
// call's identity token, which ends with the call.
func (s *Source) connect(ctx context.Context, raw pluginsdk.RawConfig) (*sql.DB, *Config, func(), error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	if config.federated() {
		db, err := openQueryDB(ctx, config)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("connecting to MySQL: %w", err)
		}
		return db, config, func() { _ = db.Close() }, nil
	}
	hash := configHash(config)

	if c := s.query.get(hash); c != nil {
		return c.db, config, func() {}, nil
	}

	// Opening can take seconds, so it happens outside the lock and never
	// holds up queries to other sources.
	db, err := openQueryDB(ctx, config)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("connecting to MySQL: %w", err)
	}
	c := s.query.put(hash, db)
	return c.db, config, func() {}, nil
}

func (q *queryConns) get(hash string) *cachedConn {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	q.closeIdle(now)
	if c, ok := q.conns[hash]; ok {
		c.lastUsed = now
		return c
	}
	return nil
}

// put caches a newly opened connection, or keeps the one another call opened
// for the same config meanwhile and closes this one.
func (q *queryConns) put(hash string, db *sql.DB) *cachedConn {
	q.mu.Lock()
	defer q.mu.Unlock()
	if c, ok := q.conns[hash]; ok {
		go func() { _ = db.Close() }()
		c.lastUsed = time.Now()
		return c
	}
	if q.conns == nil {
		q.conns = make(map[string]*cachedConn)
	}
	c := &cachedConn{db: db, lastUsed: time.Now()}
	q.conns[hash] = c
	return c
}

// closeIdle closes connections unused for connIdleTTL. Close waits for
// queries still running, so it runs in the background.
func (q *queryConns) closeIdle(now time.Time) {
	for hash, c := range q.conns {
		if now.Sub(c.lastUsed) > connIdleTTL {
			delete(q.conns, hash)
			go func() { _ = c.db.Close() }()
		}
	}
}

func configHash(c *Config) string {
	data, err := json.Marshal(c) //nolint:gosec // G117: hashed in memory as a cache key, never stored or logged
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// openQueryDB opens the connection pool for data queries. multiStatements is
// deliberately left unset, so the server accepts at most one statement per
// call. MaxIdleConns is 0, so database/sql closes a connection the moment a
// call gives it back rather than keeping it ready for the next one: MySQL
// has no statement that clears a session's user variables, and the only
// protocol command that does, COM_RESET_CONNECTION, is not exposed by
// go-sql-driver, so refusing to reuse the session outlives any one call is
// what actually guarantees the next call starts clean. This trades a fresh
// handshake on every call for that guarantee, which is cheap next to a
// query's own round trip and cheap next to what a leftover session could
// leak between two callers of the same source with different grants.
func openQueryDB(ctx context.Context, config *Config) (*sql.DB, error) {
	db, err := config.open(ctx, config.Database)
	if err != nil {
		return nil, fmt.Errorf("opening connection: %w", err)
	}
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(0)
	db.SetConnMaxLifetime(2 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("pinging database: %w", err)
	}

	log.Debug().Str("host", config.Host).Str("database", config.Database).Msg("Opened MySQL connection for data queries")
	return db, nil
}

// readOnly runs fn inside a START TRANSACTION READ ONLY transaction that is
// always rolled back. go-sql-driver maps BeginTx's ReadOnly option to that
// statement.
func readOnly(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("starting read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

// limitAtServer has the server itself end the statement soon after the call's deadline, since MySQL only notices that the caller has gone when it next sends rows. The extra second lets the call report its own deadline first. A lower limit already set stays, and a server that refuses the setting runs the statement without it.
func limitAtServer(ctx context.Context, tx *sql.Tx) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return
	}
	left := time.Until(deadline) + time.Second
	limit := fmt.Sprintf("%d", left.Milliseconds())
	if _, err := tx.ExecContext(ctx, "SET SESSION max_execution_time = CAST(IF(@@SESSION.max_execution_time > 0, LEAST(@@SESSION.max_execution_time, "+limit+"), "+limit+") AS UNSIGNED)"); err != nil {
		log.Debug().Err(err).Msg("The server did not take a time limit for the statement")
	}
}

// statementKind classifies the first keyword of a statement.
type statementKind int

const (
	notARead statementKind = iota
	// readSelect statements can be planned with EXPLAIN FORMAT=JSON.
	readSelect
	// readShow statements are SHOW and DESCRIBE style reads; MySQL's
	// EXPLAIN does not accept them, so PlanQuery cannot name what they
	// touch and the host falls back to a whole-source grant.
	readShow
)

var selectLikeKeywords = map[string]bool{"select": true, "with": true, "table": true, "values": true}
var showLikeKeywords = map[string]bool{"show": true, "desc": true, "describe": true}

// syntax is that of MySQL and MariaDB. Two minus signs begin a comment only before a blank or a control character, and a comment that begins with /*! or /*M! is run as part of the statement, so it is refused. What the server's sql_mode changes is backslashMode's.
var syntax = sqlSyntax{lineComments: []string{"#", "--"}, dashNeedsBlank: true, flat: true, names: "`", texts: `'"`, escapes: `'"`, refused: []string{"/*!", "/*M!"}}

// classifyStatement reports whether a statement's first keyword, after any
// comments and opening parentheses, is a read, and if so which kind. A
// WITH clause can precede UPDATE or DELETE as well as SELECT in MySQL, so
// a leading WITH alone does not prove the statement reads only; the READ
// ONLY transaction is what actually refuses that write, and this check is
// a fast, clear refusal for the ordinary case rather than the last line of
// defence.
func classifyStatement(statement string) statementKind {
	words, err := syntax.read(statement)
	if err != nil {
		return notARead
	}
	switch first := words.first(); {
	case first.kind != kindWord:
		return notARead
	case selectLikeKeywords[first.text]:
		return readSelect
	case showLikeKeywords[first.text]:
		return readShow
	default:
		return notARead
	}
}

// refusesCall gives the error for a statement that can call one of the refusedFunctions.
func refusesCall(statement string) error {
	if words, err := syntax.read(statement); err != nil || words.callsRefused() {
		return errRefusedFunction
	}
	return nil
}

// hasRefusedClause reports whether a statement has a clause that reaches
// outside what the READ ONLY transaction stops. INTO OUTFILE and INTO DUMPFILE
// write a file rather than a table, which a read-only transaction does not
// prevent, and MySQL only refuses FOR UPDATE in such a transaction, not FOR
// SHARE or LOCK IN SHARE MODE.
func hasRefusedClause(statement string) bool {
	words, err := syntax.read(statement)
	return err != nil || words.has("into", "outfile") || words.has("into", "dumpfile") || words.has("for", "update") || words.has("for", "share") || words.has("lock", "in", "share", "mode")
}

// referencesUserVariable reports whether a statement reads or assigns a
// user variable (@name), anywhere in the statement, which is refused
// outright: a user variable lives on the session for as long as the
// connection does, not just for the transaction that set it, so a value one
// call stashes in one, such as SELECT @leak := secret_col FROM secret, is
// still there for a later, unrelated call to read back with a bare SELECT
// @leak, on whatever pooled connection it happens to be handed. A system
// variable (@@name) carries no caller data, so reading one is left alone;
// setting one is a SET statement, already refused by classifyStatement
// before this is ever reached.
func referencesUserVariable(statement string) bool {
	words, err := syntax.read(statement)
	if err != nil {
		return true
	}
	for i := 0; i < len(words); i++ {
		if !words[i].sign("@") {
			continue
		}
		if !words.at(i+1).sign("@") || words[i+1].from != words[i].to {
			return true
		}
		i++ // a system variable's second '@'
	}
	return false
}

// ownRows are the engines whose tables hold the rows that are read from them. One of any other engine, such as MRG_MyISAM or FEDERATED, can give those of another table.
var ownRows = []string{"innodb", "myisam", "memory", "archive", "csv", "ndbcluster", "rocksdb"}

// typeOf is what information_schema calls a table or a view, or empty for a name it does not hold, and whether what it gives is certain to be its own.
func typeOf(ctx context.Context, tx *sql.Tx, db, table string) (tableType string, own bool, err error) {
	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var engine string
	err = tx.QueryRowContext(queryCtx,
		"SELECT TABLE_TYPE, COALESCE(ENGINE, '') FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?",
		db, table).Scan(&tableType, &engine)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("looking up a table: %w", err)
	}
	return tableType, tableType == "VIEW" || slices.Contains(ownRows, strings.ToLower(engine)), nil
}

// errBackslash refuses what cannot be read for certain on a server with one of the modes below.
var errBackslash = errors.New("this server's sql_mode changes what a backslash means, so Marmot does not run a statement that has one right before a quote")

// changesReading reports whether a statement ends its texts elsewhere when a backslash is a plain character. It does so only where one stands right before a quote.
func changesReading(statement string) bool {
	return strings.Contains(statement, `\'`) || strings.Contains(statement, `\"`) || strings.Contains(statement, "\\`")
}

// backslashMode reads whether the server's sql_mode takes a backslash as a plain character, in every text or in names in double quotes. The checks of a statement take it for an escape, so one that has a backslash before a quote is refused there.
func backslashMode(ctx context.Context, tx *sql.Tx, statement string) (plain bool, err error) {
	var mode string
	if err := tx.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
		return false, fmt.Errorf("reading sql_mode: %w", err)
	}
	plain = strings.Contains(mode, "NO_BACKSLASH_ESCAPES")
	if changesReading(statement) && (plain || strings.Contains(mode, "ANSI_QUOTES")) {
		return plain, errBackslash
	}
	return plain, nil
}

// PlanQuery says which tables a statement reads, by the MRNs discovery gives
// them, so grants written against catalogued assets bind here too. MySQL
// prepares the statement and runs no part of it, because this comes before
// anyone has decided whether it may run; see preparedReads. A SHOW or DESCRIBE
// has no plan, so it needs a grant on the whole source.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	kind := classifyStatement(req.Statement)
	if kind == notARead {
		return nil, errReadOnly
	}
	if hasRefusedClause(req.Statement) || referencesUserVariable(req.Statement) {
		return nil, errReadOnly
	}
	if err := refusesCall(req.Statement); err != nil {
		return nil, err
	}
	if kind == readShow {
		return nil, nil
	}

	db, config, release, err := s.connect(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer release()

	plan := &pluginsdk.QueryPlan{}
	err = readOnly(ctx, db, func(tx *sql.Tx) error {
		plain, err := backslashMode(ctx, tx, req.Statement)
		if err != nil {
			return err
		}
		refs, sure, err := preparedReads(ctx, tx, req.Statement)
		if err != nil {
			return err
		}
		// The trace is read with a backslash as an escape too
		if !sure || plain {
			plan.Incomplete = true
			log.Info().Msg("MySQL does not show every table the statement reads; it needs access to the whole source")
		}
		for ref, derived := range refs {
			schema := cmp.Or(ref.db, config.Database)
			tableType, own, err := typeOf(ctx, tx, schema, ref.table)
			if err != nil {
				return err
			}
			if tableType == "" {
				plan.Incomplete = plan.Incomplete || !derived
				continue
			}
			plan.Incomplete = plan.Incomplete || !own
			assetType := "Table"
			if strings.EqualFold(tableType, "VIEW") {
				assetType = "View"
			}
			if tableMRN := assetMRN(config, assetType, schema, ref.table); !slices.Contains(plan.ReferencedMRNs, tableMRN) {
				plan.ReferencedMRNs = append(plan.ReferencedMRNs, tableMRN)
			}
		}
		slices.Sort(plan.ReferencedMRNs)

		// A stored function can run a query of its own that reads tables
		// this plan never sees, so a table grant only means something if
		// the plan names everything the statement reads.
		stored, err := storedFunctions(ctx, tx)
		if err != nil {
			return err
		}
		if calls := opaqueCalls(req.Statement, stored); len(calls) > 0 {
			plan.Incomplete = true
			log.Info().Strs("functions", calls).Msg("Statement calls functions that may read unlisted tables; it needs access to the whole source")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// storedFunctions returns the lower-cased names of the stored functions that a plain name can call.
func storedFunctions(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT LOWER(ROUTINE_NAME) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = DATABASE() AND ROUTINE_TYPE = 'FUNCTION'")
	if err != nil {
		return nil, fmt.Errorf("listing stored functions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	stored := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("listing stored functions: %w", err)
		}
		stored[name] = true
	}
	return stored, rows.Err()
}

// ExecuteQuery runs the statement in a read-only transaction and streams
// rows back in chunks, the first carrying the column schema.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if classifyStatement(req.Statement) == notARead || hasRefusedClause(req.Statement) || referencesUserVariable(req.Statement) {
		return errReadOnly
	}
	if err := refusesCall(req.Statement); err != nil {
		return err
	}

	db, _, release, err := s.connect(ctx, raw)
	if err != nil {
		return err
	}
	defer release()

	// Closing the rows reads the rest of the result, so the call is cancelled first when no more rows are wanted. The transaction shares the context: with one of its own, a caller's cancel can close the rows before the driver sees it.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	return readOnly(ctx, db, func(tx *sql.Tx) error {
		if _, err := backslashMode(ctx, tx, req.Statement); err != nil {
			return err
		}
		limitAtServer(ctx, tx)

		rows, err := tx.QueryContext(ctx, req.Statement)
		if err != nil {
			return fmt.Errorf("executing statement: %w", err)
		}
		defer func() {
			stop()
			_ = rows.Close()
		}()
		return streamRows(rows, req.MaxRows, emit)
	})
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
			values[i] = convertMySQLValue(v)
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
