package risingwave

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Marmot keeps this plugin's process long-running and may call it concurrently, once for each source that uses the plugin, so the query path never reads the Source's config and instead keeps one pool per config, keyed by a hash of it.
//
// A statement must start with SELECT, WITH, VALUES or TABLE and call no session-changing function before RisingWave sees it, and it is planned and run inside a READ ONLY transaction over the extended protocol, which refuses more than one statement in a call. RisingWave refuses writes in a read-only transaction. The database user's own privileges remain the hard boundary underneath all of it.

const executeChunkRows = 500

var errReadOnly = errors.New("only read queries can run through Marmot")

// poolIdleTTL is how long a pool can go unused before it is closed.
const poolIdleTTL = 10 * time.Minute

// queryPools holds one pool per source config, so sources served by the same process never close each other's pool.
type queryPools struct {
	mu    sync.Mutex
	pools map[string]*cachedPool
}

type cachedPool struct {
	pool     *pgxpool.Pool
	lastUsed time.Time
}

func (s *Source) connectQuery(ctx context.Context, config *Config) (*pgxpool.Pool, error) {
	hash := configHash(config)
	if pool := s.query.get(hash); pool != nil {
		return pool, nil
	}
	// Opening can take seconds, so it happens outside the lock and never holds up queries to other sources.
	pool, err := openQueryPool(ctx, config)
	if err != nil {
		return nil, err
	}
	return s.query.put(hash, pool), nil
}

func (q *queryPools) get(hash string) *pgxpool.Pool {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	q.closeIdle(now)
	if c, ok := q.pools[hash]; ok {
		c.lastUsed = now
		return c.pool
	}
	return nil
}

// put caches a newly opened pool, or keeps the one another call opened for the same config meanwhile and closes this one.
func (q *queryPools) put(hash string, pool *pgxpool.Pool) *pgxpool.Pool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if c, ok := q.pools[hash]; ok {
		go pool.Close()
		c.lastUsed = time.Now()
		return c.pool
	}
	if q.pools == nil {
		q.pools = make(map[string]*cachedPool)
	}
	q.pools[hash] = &cachedPool{pool: pool, lastUsed: time.Now()}
	return pool
}

// closeIdle closes pools unused for poolIdleTTL, in the background so a long query on an idle-looking pool finishes first.
func (q *queryPools) closeIdle(now time.Time) {
	for hash, c := range q.pools {
		if now.Sub(c.lastUsed) > poolIdleTTL {
			delete(q.pools, hash)
			go c.pool.Close()
		}
	}
}

func openQueryPool(ctx context.Context, config *Config) (*pgxpool.Pool, error) {
	poolConfig, err := pgxpool.ParseConfig(connString(config, config.QueryDatabase))
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", err)
	}
	poolConfig.MaxConns = 5
	poolConfig.MaxConnIdleTime = 5 * time.Minute
	poolConfig.ConnConfig.RuntimeParams["application_name"] = "marmot-query"

	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(timeoutCtx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("creating connection pool: %w", err)
	}
	if err := pool.Ping(timeoutCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connecting to RisingWave: %w", err)
	}
	log.Debug().Str("host", config.Host).Str("database", config.QueryDatabase).Msg("Opened RisingWave pool for data queries")
	return pool, nil
}

func configHash(c *Config) string {
	data, err := json.Marshal(c) //nolint:gosec // G117: hashed in memory as a cache key, never stored or logged
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readOnly runs fn inside a READ ONLY transaction that is always rolled back.
func readOnly(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("starting read-only transaction: %w", err)
	}
	defer func() {
		// The caller's context may already be cancelled after a truncated read, and the connection must still go back clean.
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()
	return fn(tx)
}

var readKeywords = map[string]bool{"select": true, "with": true, "values": true, "table": true}

// isReadStatement reports whether a statement's first keyword, after any comments and opening parentheses, is a read.
func isReadStatement(statement string) bool {
	rest := statement
	for {
		rest = strings.TrimLeft(rest, " \t\r\n(")
		switch {
		case strings.HasPrefix(rest, "--"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				return false
			}
			rest = rest[end+1:]
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				return false
			}
			rest = rest[end+4:]
		default:
			end := strings.IndexFunc(rest, func(r rune) bool { return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') })
			if end < 0 {
				end = len(rest)
			}
			return readKeywords[strings.ToLower(rest[:end])]
		}
	}
}

var callPattern = regexp.MustCompile(`((?:"(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*)(?:\.(?:"(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*))*)\s*\(`)

// sessionFunctions change the session rather than compute a value. A rolled-back transaction does not undo a session-level set_config, which a pooled connection would carry into the next caller's query, so a call is refused outright.
var sessionFunctions = map[string]bool{"set_config": true}

// loneReturn finds a carriage return that is not part of a line's end. Engines differ in whether one ends a comment, so a comment that has one cannot be read for certain.
var loneReturn = regexp.MustCompile(`\r[^\n]`)

// What else a statement can put in quotes: a name, a string that begins with E, and a string between dollar signs, which no query needs.
var (
	quotedName   = regexp.MustCompile(`^"(?:[^"]|"")*"`)
	escapeString = regexp.MustCompile(`(?:^|[^\w$])[eE]$`)
	dollarQuote  = regexp.MustCompile(`^\$(?:[A-Za-z_\x80-\xff][\w\x80-\xff]*)?\$`)
)

// callsSessionFunction reports whether a statement calls a session-changing function, ignoring comments and string literals. A statement it cannot read cleanly, such as one with an unterminated literal or comment, counts as calling one, so the check fails closed.
func callsSessionFunction(statement string) bool {
	var code strings.Builder
	for i := 0; i < len(statement); i++ {
		switch {
		case strings.HasPrefix(statement[i:], "--"):
			end := strings.IndexByte(statement[i:], '\n')
			if end < 0 {
				end = len(statement) - i
			}
			if loneReturn.MatchString(statement[i:min(i+end+1, len(statement))]) {
				return true
			}
			i += end
		case strings.HasPrefix(statement[i:], "/*"):
			end := strings.Index(statement[i+2:], "*/")
			if end < 0 || strings.Contains(statement[i+2:i+2+end], "/*") {
				// Comments nest
				return true
			}
			i += end + 3
			code.WriteByte(' ')
		case dollarQuote.MatchString(statement[i:]):
			return true
		case statement[i] == '"':
			name := quotedName.FindString(statement[i:])
			if name == "" {
				return true
			}
			code.WriteString(name)
			i += len(name) - 1
		case statement[i] == '\'':
			// A backslash is an escape in E'...' alone
			escapes := escapeString.MatchString(statement[max(i-2, 0):i])
			closed := false
			for i++; i < len(statement); i++ {
				if escapes && statement[i] == '\\' {
					i++
					continue
				}
				if statement[i] == '\'' {
					if i+1 < len(statement) && statement[i+1] == '\'' {
						i++
						continue
					}
					closed = true
					break
				}
			}
			if !closed {
				return true
			}
			code.WriteString("''")
		default:
			code.WriteByte(statement[i])
		}
	}
	for _, m := range callPattern.FindAllStringSubmatch(code.String(), -1) {
		name := strings.ToLower(strings.Trim(m[1], `"`))
		name = strings.TrimPrefix(name, "pg_catalog.")
		if sessionFunctions[name] {
			return true
		}
	}
	return false
}

// refuseWrite reports why a statement cannot run as a Marmot data query, or nil when it can go to RisingWave.
func refuseWrite(statement string) error {
	if !isReadStatement(statement) || callsSessionFunction(statement) {
		return errReadOnly
	}
	return nil
}

// planNode is one operator of EXPLAIN (FORMAT JSON) output.
type planNode struct {
	Name     string         `json:"name"`
	Fields   map[string]any `json:"fields"`
	Children []planNode     `json:"children"`
}

// planSummary is what a statement's plan says it reads.
type planSummary struct {
	names []string
	// opaque is set when the plan reads something it does not name as a user relation: RisingWave's own catalog, an external database through a table function, or files.
	opaque bool
}

// writeNodes are batch operators that change data. isReadStatement keeps them out already; they are checked again in case that screen is ever bypassed.
var writeNodes = map[string]bool{"BatchInsert": true, "BatchUpdate": true, "BatchDelete": true}

// parsePlan walks EXPLAIN (FORMAT JSON) output and returns the relations the statement scans. RisingWave names them without a schema; resolve qualifies them afterwards.
func parsePlan(planJSON []byte) (*planSummary, error) {
	var root planNode
	if err := json.Unmarshal(planJSON, &root); err != nil {
		return nil, fmt.Errorf("parsing plan: %w", err)
	}
	summary := &planSummary{}
	seen := map[string]bool{}
	var walk func(n planNode) error
	walk = func(n planNode) error {
		if writeNodes[n.Name] {
			return errReadOnly
		}
		named := false
		for _, key := range []string{"table", "lookup table", "source"} {
			if v, ok := n.Fields[key].(string); ok && v != "" {
				named = true
				if !seen[v] {
					seen[v] = true
					summary.names = append(summary.names, v)
				}
			}
		}
		if strings.Contains(n.Name, "SysScan") {
			summary.opaque = true
		} else if !named && (strings.Contains(n.Name, "Scan") || strings.HasSuffix(n.Name, "Query") || strings.HasSuffix(n.Name, "Source")) {
			summary.opaque = true
		}
		for _, c := range n.Children {
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return nil, err
	}
	return summary, nil
}

// resolved is a relation a plan reads, qualified and typed as discovery catalogues it.
type resolved struct {
	schema    string
	name      string
	assetType string
}

// resolve finds the user relation a plan's bare name means. A name that more than one schema holds, or that is not a user relation, cannot be bound to one asset, so it returns false and the plan needs access to the whole source.
func resolve(ctx context.Context, tx pgx.Tx, name string) (resolved, bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT s.name, r.relation_type
		FROM rw_catalog.rw_relations r
		JOIN rw_catalog.rw_schemas s ON s.id = r.schema_id
		WHERE r.name = $1 AND s.name NOT IN (`+systemSchemaList+`)
		  AND r.relation_type IN ('table', 'materialized view', 'view', 'source', 'sink', 'index')`, name)
	if err != nil {
		return resolved{}, false, fmt.Errorf("resolving %s: %w", name, err)
	}
	defer rows.Close()
	var found []resolved
	for rows.Next() {
		var schema, relType string
		if err := rows.Scan(&schema, &relType); err != nil {
			return resolved{}, false, fmt.Errorf("resolving %s: %w", name, err)
		}
		found = append(found, resolved{schema: schema, name: name, assetType: relationKinds[relType].assetType})
	}
	if err := rows.Err(); err != nil {
		return resolved{}, false, fmt.Errorf("resolving %s: %w", name, err)
	}
	if len(found) != 1 {
		return resolved{}, false, nil
	}
	return found[0], true, nil
}

// PlanQuery asks RisingWave what a statement would read via EXPLAIN, so the server does the SQL parsing, and maps each relation to the MRN discovery gives it so grants written against catalog assets bind here too.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if err := refuseWrite(req.Statement); err != nil {
		return nil, err
	}
	config, err := s.queryConfig(ctx, raw, true)
	if err != nil {
		return nil, err
	}
	pool, err := s.connectQuery(ctx, config)
	if err != nil {
		return nil, err
	}

	plan := &pluginsdk.QueryPlan{}
	err = readOnly(ctx, pool, func(tx pgx.Tx) error {
		var lines []string
		rows, err := tx.Query(ctx, "EXPLAIN (FORMAT JSON) "+req.Statement, pgx.QueryExecModeExec)
		if err != nil {
			return fmt.Errorf("planning statement: %w", explainMissing(err, config.QueryDatabase))
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				return fmt.Errorf("reading plan: %w", err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("planning statement: %w", explainMissing(err, config.QueryDatabase))
		}

		summary, err := parsePlan([]byte(strings.Join(lines, "\n")))
		if err != nil {
			return err
		}
		if summary.opaque {
			plan.Incomplete = true
		}
		for _, name := range summary.names {
			r, ok, err := resolve(ctx, tx, name)
			if err != nil {
				return err
			}
			if !ok {
				plan.Incomplete = true
				continue
			}
			plan.ReferencedMRNs = append(plan.ReferencedMRNs, assetMRN(config, r.assetType, config.QueryDatabase, r.schema, r.name))
		}
		if plan.Incomplete {
			log.Info().Msg("Statement reads relations the plan cannot bind to catalog assets; it needs access to the whole source")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// ExecuteQuery runs the statement in a read-only transaction and streams rows back in chunks, the first carrying the column schema.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if err := refuseWrite(req.Statement); err != nil {
		return err
	}
	config, err := s.queryConfig(ctx, raw, false)
	if err != nil {
		return err
	}
	pool, err := s.connectQuery(ctx, config)
	if err != nil {
		return err
	}

	return readOnly(ctx, pool, func(tx pgx.Tx) error {
		// Closing the rows reads the rest of the result, so the statement has its own context to cancel first when no more rows are wanted.
		queryCtx, stop := context.WithCancel(ctx)
		defer stop()
		rows, err := tx.Query(queryCtx, req.Statement, pgx.QueryExecModeExec)
		if err != nil {
			return fmt.Errorf("executing statement: %w", explainMissing(err, config.QueryDatabase))
		}
		defer func() {
			stop()
			rows.Close()
		}()

		typeMap := tx.Conn().TypeMap()
		fields := rows.FieldDescriptions()
		columns := make([]pluginsdk.QueryColumn, len(fields))
		for i, f := range fields {
			columns[i] = pluginsdk.QueryColumn{Name: f.Name}
			if t, ok := typeMap.TypeForOID(f.DataTypeOID); ok {
				columns[i].Type = t.Name
			}
		}

		chunk := pluginsdk.QueryResultChunk{Columns: columns}
		var sent int64
		var full bool
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				return fmt.Errorf("reading row: %w", err)
			}
			for i, v := range values {
				values[i] = convertValue(v)
			}
			chunk.Rows = append(chunk.Rows, values)
			sent++
			if req.MaxRows > 0 && sent >= req.MaxRows {
				full = true
				stop()
				break
			}
			if len(chunk.Rows) >= executeChunkRows {
				if err := emit(chunk); err != nil {
					return err
				}
				chunk = pluginsdk.QueryResultChunk{}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil && !full {
			return fmt.Errorf("iterating rows: %w", explainMissing(err, config.QueryDatabase))
		}
		// Always emit the final chunk, even empty, so the schema reaches the host for zero-row results.
		if len(chunk.Rows) > 0 || chunk.Columns != nil {
			return emit(chunk)
		}
		return nil
	})
}
