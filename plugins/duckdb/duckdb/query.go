package duckdb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	duckdbdriver "github.com/duckdb/duckdb-go/v2"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Marmot keeps this plugin's process long-running and may call it concurrently, once for each source that uses the plugin, so the query path never reads the Source's config (which the SDK rewrites on every call) and instead keeps one connection per config, keyed by a hash of it.
//
// A DuckDB file is opened read-only with external access disabled (see readOnlyDSN), which is the hard boundary: a statement cannot write, and cannot reach outside the file through a table function, ATTACH, COPY or an extension. DuckDB's own driver can still run more than one statement for a single call, silently executing every statement but the last while preparing it, so Marmot refuses anything but a single statement itself, before the engine ever sees it.

const executeChunkRows = 500

var errReadOnly = errors.New("only read queries can run through Marmot")

// connIdleTTL is how long a connection can go unused before it is closed.
const connIdleTTL = 10 * time.Minute

// marmotIdentity is who runs the statements Marmot starts by itself.
const marmotIdentity = "marmot"

// queryConns holds one connection per source config. Several sources served by the same plugin process are queried at once, so each keeps its own connection rather than closing another source's.
type queryConns struct {
	mu    sync.Mutex
	conns map[string]*cachedConn
}

// cachedConn is one source config's open database. cleanup removes the local file filesource.ResolveFilePath downloaded for a remote path (S3 or Git); it is a no-op when the configured path was already local.
type cachedConn struct {
	db       *sql.DB
	cleanup  func()
	lastUsed time.Time
	// users counts the calls that use it now. local says that it reads the configured file itself, which others may want to write, and letGo that Marmot read it by itself meanwhile, so that whoever uses it last closes it.
	users        int
	local, letGo bool
}

// connect returns a live connection for the config, reusing the cached one when it still answers a ping, and what ends its use.
func (s *Source) connect(ctx context.Context, raw pluginsdk.RawConfig, identity string) (*sql.DB, func(), error) {
	config, err := parseQueryConfig(raw)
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
		log.Warn().Err(err).Msg("Cached DuckDB connection failed ping, reconnecting")
		s.query.drop(hash, c)
	}

	// Resolving a remote path and opening the file can take time, so both happen outside the lock and never hold up queries against other sources.
	localPath, cleanup, err := filesource.ResolveFilePath(ctx, config.FileSourceConfig, config.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving file path: %w", err)
	}

	db, err := openQueryDB(ctx, localPath)
	if err != nil {
		cleanup()
		return nil, nil, sayBusy(fmt.Errorf("opening database: %w", err))
	}

	c := s.query.put(hash, &cachedConn{db: db, cleanup: cleanup, local: localPath == config.Path})
	return c.db, func() { s.query.release(hash, c, identity) }, nil
}

// parseQueryConfig unmarshals and validates raw the same way Validate does, independent of whatever the Source's own config currently holds.
func parseQueryConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	return config, nil
}

// openQueryDB opens path with the exact DSN discovery uses (see readOnlyDSN), and allows a handful of concurrent read-only connections since DuckDB permits several readers against the same file.
func openQueryDB(ctx context.Context, path string) (*sql.DB, error) {
	db, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(5)

	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.PingContext(timeoutCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connecting to DuckDB: %w", err)
	}
	return db, nil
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

func (c *cachedConn) close() {
	_ = c.db.Close()
	c.cleanup()
}

// sayBusy marks the error of a file that another program holds, which Marmot tries again after the next run.
func sayBusy(err error) error {
	for _, said := range []string{"Could not set lock on file", "being used by another process", "File is already open in"} {
		if strings.Contains(err.Error(), said) {
			return status.Error(codes.Aborted, err.Error())
		}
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

// maxStatement is the longest statement in bytes. DuckDB goes through the tables of a FROM by recursion, and enough of them end the plugin's process.
const maxStatement = 100_000

func allowed(statement string) error {
	if len(statement) > maxStatement {
		return fmt.Errorf("the statement is %d bytes long and Marmot runs none longer than %d", len(statement), maxStatement)
	}
	words, err := syntax.read(statement)
	if err != nil {
		return fmt.Errorf("%w: %w", errReadOnly, err)
	}
	// DuckDB's driver runs every statement of a text but the last while it prepares it, so a second one would run without having been planned or granted
	if _, single := words.single(); !single {
		return fmt.Errorf("%w: the text holds more than one statement", errReadOnly)
	}
	if first := words.first(); first.kind != kindWord || !readKeywords[first.text] {
		return errReadOnly
	}
	return nil
}

// syntax is how DuckDB writes comments, strings and names.
var syntax = sqlSyntax{lineComments: []string{"--"}, returnEnds: true, nests: true, names: "\"`", texts: `'`, escapesAfter: []string{"e"}, tags: true}

// readKeywords are the statement forms DuckDB treats as reads with no side effects of their own. Anything else is refused before DuckDB ever sees it, because the read-only attachment only stops a statement from writing; it does not stop one from running at all.
var readKeywords = map[string]bool{"select": true, "with": true, "values": true, "table": true, "from": true}

// PlanQuery says which tables a statement reads, by the MRNs discovery gives them, so grants written against catalogued assets bind on the query path too. DuckDB parses the statement and runs no part of it, because this comes before anyone has decided whether it may run; see tableReader. A view stands for the tables under it.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if err := allowed(req.Statement); err != nil {
		return nil, err
	}

	db, release, err := s.connect(ctx, raw, req.Identity)
	if err != nil {
		return nil, err
	}
	defer release()
	config, err := parseQueryConfig(raw)
	if err != nil {
		return nil, err
	}
	database := databaseName(config.Path)

	read, err := readTables(ctx, db, req.Statement)
	if err != nil {
		return nil, err
	}
	plan := &pluginsdk.QueryPlan{Incomplete: read.unsure}
	for _, ref := range read.found {
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, assetMRN(config, database, "Table", ref.schema, ref.table))
	}
	return plan, nil
}

// ExecuteQuery runs the statement and streams rows back in chunks, the first carrying the column schema. The database/sql driver refuses to run a write against a connection opened with access_mode=read_only, so the read-only DSN is the hard boundary; the keyword and single-statement checks below only keep an obvious misuse from ever reaching the engine.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if err := allowed(req.Statement); err != nil {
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

// streamRows sends rows to emit in chunks of executeChunkRows, stopping at maxRows when it is set.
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
			values[i] = convertValue(v, columns[i].Type)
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

	// Always emit the final chunk, even empty, so the schema reaches the host for zero-row results.
	if len(chunk.Rows) > 0 || chunk.Columns != nil {
		return emit(chunk)
	}
	return nil
}

// convertValue converts a DuckDB-specific Go type the driver returns into a form the host's JSON encoding carries without losing or misrepresenting it. A duckdbdriver.Decimal's own fields are the unscaled integer and the scale to divide it by, so encoding it directly would publish the wrong number; a *big.Int round-trips through JSON as a bare number, which a JavaScript client reads back as a float64 and loses precision on; and duckdbdriver.OrderedMap keeps its keys and values in unexported fields, so the default encoding would publish an empty object.
func convertValue(v any, columnType string) any {
	switch val := v.(type) {
	case nil:
		return nil
	case *big.Int:
		return val.String()
	case duckdbdriver.Decimal:
		return val.String()
	case duckdbdriver.OrderedMap:
		keys, values := val.Keys(), val.Values()
		converted := make(map[string]any, len(keys))
		for i, k := range keys {
			converted[fmt.Sprint(k)] = convertValue(values[i], "")
		}
		return converted
	case duckdbdriver.Union:
		return convertValue(val.Value, "")
	case map[string]any:
		converted := make(map[string]any, len(val))
		for k, item := range val {
			converted[k] = convertValue(item, "")
		}
		return converted
	case []any:
		converted := make([]any, len(val))
		for i, item := range val {
			converted[i] = convertValue(item, "")
		}
		return converted
	case []byte:
		if columnType == "uuid" && len(val) == 16 {
			return fmt.Sprintf("%x-%x-%x-%x-%x", val[0:4], val[4:6], val[6:8], val[8:10], val[10:16])
		}
		return string(val)
	case time.Time:
		return val.Format(time.RFC3339Nano)
	default:
		return val
	}
}
