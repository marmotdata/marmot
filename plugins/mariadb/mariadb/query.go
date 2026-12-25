package mariadb

import (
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
// never reads the Source's stored config (which the SDK rewrites on every
// call) and instead parses the raw config afresh and keeps one connection
// pool per config, keyed by a hash of it.
//
// MariaDB's READ ONLY transaction blocks writes to transactional tables, but
// not DDL (which commits implicitly) and not SELECT ... INTO OUTFILE, so the
// hard boundary here is classifyRead, checked before a statement ever
// reaches the server; the read-only transaction is a second line of defence
// rather than the mechanism itself. The DSN never sets MultiStatements
// either, so the server itself refuses a second statement tacked onto one
// call.
//
// classifyRead also refuses any reference to a user variable (@name), the
// one piece of session state a statement can both set and have read back:
// it survives a rolled-back transaction for as long as the physical
// connection does, so a pooled connection handed to a second, unrelated
// caller could otherwise answer with whatever the first left behind.
// openQueryDB additionally never keeps a connection idle for reuse, which
// removes that whole channel rather than relying on classifyRead alone
// having thought of every way into it.
//
// PlanQuery does not parse the statement itself to find the tables it
// reads. It has MariaDB prepare the statement, which runs no part of it, and
// reads the optimizer trace of that; see reads.go.

const executeChunkRows = 500

var errReadOnly = errors.New("only read queries can run through Marmot")

// connIdleTTL is how long a connection pool can go unused before it is closed.
const connIdleTTL = 10 * time.Minute

// queryConns holds one connection pool per source config. Several sources served by the same plugin process are queried at once, so each keeps its own pool rather than closing another source's.
type queryConns struct {
	mu    sync.Mutex
	conns map[string]*cachedConn
}

type cachedConn struct {
	db       *sql.DB
	lastUsed time.Time
}

// connect returns the connection pool for the config, plus the config itself
// so callers can read QueryDatabase, opening one if this is the first call
// for it.
//
// A source signing in with Marmot's identity gets a pool of its own, closed by the release connect returns, since its passwords are made from this call's identity token, which ends with the call.
func (s *Source) connect(ctx context.Context, raw pluginsdk.RawConfig) (*sql.DB, *Config, func(), error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	if config.federated() {
		db, err := openQueryDB(ctx, config)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("connecting to MariaDB: %w", err)
		}
		return db, config, func() { _ = db.Close() }, nil
	}
	hash := configHash(config)

	if db := s.query.get(hash); db != nil {
		return db, config, func() {}, nil
	}

	// Opening can take seconds, so it happens outside the lock and never holds up queries to other sources.
	db, err := openQueryDB(ctx, config)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("connecting to MariaDB: %w", err)
	}
	return s.query.put(hash, db), config, func() {}, nil
}

func (q *queryConns) get(hash string) *sql.DB {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	q.closeIdle(now)
	if c, ok := q.conns[hash]; ok {
		c.lastUsed = now
		return c.db
	}
	return nil
}

// put caches a newly opened pool, or keeps the one another call opened for the same config meanwhile and closes this one.
func (q *queryConns) put(hash string, fresh *sql.DB) *sql.DB {
	q.mu.Lock()
	defer q.mu.Unlock()
	if c, ok := q.conns[hash]; ok {
		go func() { _ = fresh.Close() }()
		c.lastUsed = time.Now()
		return c.db
	}
	if q.conns == nil {
		q.conns = make(map[string]*cachedConn)
	}
	q.conns[hash] = &cachedConn{db: fresh, lastUsed: time.Now()}
	return fresh
}

// closeIdle closes pools unused for connIdleTTL. Close waits for queries still running, so it runs in the background.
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

// openQueryDB opens a connection pool against the configured query database.
// MaxIdleConns is 0, so a connection is never kept around for a later query
// to reuse: MariaDB keeps user variables, and any other session state, on
// the physical connection for as long as it stays open, surviving a rolled
// back transaction, so a connection handed to a second, unrelated caller
// could otherwise answer with whatever the first left behind. MariaDB has
// no equivalent of MySQL's lightweight RESET CONNECTION, and
// go-sql-driver/mysql's ResetSession is a liveness check, not a reset, so
// closing the connection is the only way to guarantee the next query starts
// from a clean session. The cost is a fresh TCP handshake and
// authentication on every query rather than a warm connection; data queries
// run far less often than a discovery crawl, so that trade is worth making.
// buildDSN never turns MultiStatements on either, which is what stops a
// second statement from riding in on the back of a read.
func openQueryDB(ctx context.Context, config *Config) (*sql.DB, error) {
	db, err := config.open(ctx, config.QueryDatabase)
	if err != nil {
		return nil, fmt.Errorf("opening connection: %w", err)
	}

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(0)
	db.SetConnMaxLifetime(2 * time.Minute)

	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.PingContext(timeoutCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("pinging database: %w", err)
	}

	log.Debug().Str("host", config.Host).Str("database", config.QueryDatabase).Msg("Opened MariaDB connection pool for data queries")
	return db, nil
}

// readOnlyTx runs fn inside a READ ONLY transaction that is always rolled
// back. It is a second line of defence, not the enforcement mechanism:
// classifyRead has already refused anything the transaction's access mode
// would not actually stop.
func readOnlyTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("starting read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

// limitAtServer has the server itself end the statement soon after the call's deadline, since MariaDB only notices that the caller has gone when it next sends rows. The extra second lets the call report its own deadline first. A lower limit already set stays, and a server that refuses the setting runs the statement without it.
func limitAtServer(ctx context.Context, tx *sql.Tx) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return
	}
	left := time.Until(deadline) + time.Second
	limit := fmt.Sprintf("%.3f", left.Seconds())
	if _, err := tx.ExecContext(ctx, "SET SESSION max_statement_time = IF(@@SESSION.max_statement_time > 0, LEAST(@@SESSION.max_statement_time, "+limit+"), "+limit+")"); err != nil {
		log.Debug().Err(err).Msg("The server did not take a time limit for the statement")
	}
}

// readKeywords are the statements that only read. MariaDB has no shorthand
// "TABLE tbl_name" statement the way some engines do, so it is left out.
var readKeywords = map[string]bool{"select": true, "with": true, "values": true}

// syntax is that of MySQL and MariaDB. Two minus signs begin a comment only before a blank or a control character, and a comment that begins with /*! or /*M! is run as part of the statement, so it is refused. What the server's sql_mode changes is backslashMode's.
var syntax = sqlSyntax{lineComments: []string{"#", "--"}, dashNeedsBlank: true, flat: true, names: "`", texts: `'"`, escapes: `'"`, refused: []string{"/*!", "/*M!"}}

// classifyRead refuses anything but a single plain read, before the
// statement ever reaches MariaDB. PlanQuery and ExecuteQuery must have no side
// effects for statements they refuse, and MariaDB's READ ONLY transaction does
// not cover DDL, SELECT ... INTO OUTFILE or a user variable surviving onto the
// next query on the same pooled connection, so this check is the actual
// boundary rather than the transaction. FOR UPDATE and LOCK IN SHARE MODE take
// locks that such a transaction refuses.
func classifyRead(statement string) (sqlWords, error) {
	words, err := syntax.read(statement)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errReadOnly, err)
	}
	_, single := words.single()
	if first := words.first(); !single || first.kind != kindWord || !readKeywords[first.text] {
		return nil, errReadOnly
	}
	if words.has("into", "outfile") || words.has("into", "dumpfile") || words.has("for", "update") || words.has("lock", "in", "share", "mode") || referencesUserVariable(statement) {
		return nil, errReadOnly
	}
	if words.callsRefused() {
		return nil, errRefusedFunction
	}
	return words, nil
}

// referencesUserVariable reports whether a statement reads or assigns a user
// variable (@name): "SELECT @leak := (...)" and a later "SELECT @leak" are
// both plain reads as far as classifyRead's keyword check is concerned, but
// together they are a side channel between two callers sharing a pooled
// connection, since the variable outlives a rolled-back transaction. "@@"
// reads a system variable instead, which nothing a single statement run
// through Marmot can set, so it is left alone.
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

// callsStored reports whether a statement calls a stored function of any database, or may do so. Such a function can run a query of its own that reads tables no plan shows. traced are the calls that the optimizer trace names, which leaves out what stands in VALUES.
func callsStored(ctx context.Context, tx *sql.Tx, words sqlWords, traced []string) (bool, error) {
	names, sure := words.calledNames()
	names = append(names, traced...)
	if sure && len(names) == 0 {
		return false, nil
	}
	query := "SELECT EXISTS (SELECT 1 FROM information_schema.ROUTINES WHERE ROUTINE_TYPE <> 'PROCEDURE'"
	var args []any
	if sure && len(names) <= maxCalled {
		// MariaDB compares the names, as it takes a letter with an accent for the one without
		query += " AND CONVERT(ROUTINE_NAME USING utf8mb4) COLLATE utf8mb4_general_ci IN (?" + strings.Repeat(", ?", len(names)-1) + ")"
		for _, name := range names {
			args = append(args, name)
		}
	}
	var stored bool
	if err := tx.QueryRowContext(ctx, query+")", args...).Scan(&stored); err != nil {
		return false, fmt.Errorf("looking up functions: %w", err)
	}
	return stored, nil
}

// maxCalled is how many names are looked up. A statement with more counts as calling a stored function where there is one.
const maxCalled = 1000

// calledNames are the names a statement calls, and false when one of them cannot be read for certain.
func (words sqlWords) calledNames() ([]string, bool) {
	var names []string
	for i := range words {
		if words[i].sign("(") && words.startsEarlier(i) {
			return nil, false
		}
	}
	for _, path := range words.calls() {
		// A function can be one of a package
		for _, name := range path {
			if !name.exact {
				return nil, false
			}
			if !slices.Contains(names, name.text) {
				names = append(names, name.text)
			}
		}
	}
	return names, true
}

// startsEarlier reports whether the name before the bracket at i can begin further left, with a number or a dollar sign, which makes it another name, such as 7month or $abs.
func (words sqlWords) startsEarlier(i int) bool {
	name, before := words.at(i-1), words.at(i-2)
	return name.kind == kindNumber || name.sign("$") || name.glued || before.sign("$") && before.to == name.from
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
// them, so grants written against catalogued assets bind here too. MariaDB
// prepares the statement and runs no part of it, because this comes before
// anyone has decided whether it may run; see preparedReads. A view stands for
// the tables under it.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	words, err := classifyRead(req.Statement)
	if err != nil {
		return nil, err
	}

	db, config, release, err := s.connect(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer release()

	var plan *pluginsdk.QueryPlan
	err = readOnlyTx(ctx, db, func(tx *sql.Tx) error {
		plain, err := backslashMode(ctx, tx, req.Statement)
		if err != nil {
			return err
		}
		read, err := preparedReads(ctx, tx, req.Statement)
		if err != nil {
			return err
		}

		places := map[string][]place{}
		for _, name := range read.names {
			if places[name], err = placesOf(ctx, tx, name); err != nil {
				return err
			}
		}
		mrns, sure := read.resolve(config, req.Statement, places)
		plan = &pluginsdk.QueryPlan{ReferencedMRNs: mrns, Incomplete: read.unsure || !sure || plain}
		if !plan.Incomplete {
			plan.Incomplete = len(words.opaqueCalls()) > 0
		}
		if !plan.Incomplete {
			if plan.Incomplete, err = callsStored(ctx, tx, words, read.calls); err != nil {
				return err
			}
		}
		if plan.Incomplete {
			log.Info().Str("database", config.QueryDatabase).Msg("MariaDB does not show every table the statement reads; it needs access to the whole source")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// ExecuteQuery runs the statement in a read-only transaction and streams
// rows back in chunks, the first carrying the column schema.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if _, err := classifyRead(req.Statement); err != nil {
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
	return readOnlyTx(ctx, db, func(tx *sql.Tx) error {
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
// maxRows when it is set, and always emits a final chunk, even empty, so
// the schema reaches the host for zero-row results.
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
		values := make([]interface{}, len(columnNames))
		pointers := make([]interface{}, len(columnNames))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return fmt.Errorf("scanning row: %w", err)
		}
		for i, v := range values {
			values[i] = convertValue(v)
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

	if len(chunk.Rows) > 0 || chunk.Columns != nil {
		return emit(chunk)
	}
	return nil
}
