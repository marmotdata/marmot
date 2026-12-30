package timescale

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Marmot keeps this plugin's process long-running and may call it
// concurrently, once for each source that uses the plugin, so the query path
// never reads the Source's config (which the SDK rewrites on every call) and
// instead keeps one pool per config, keyed by a hash of it.
//
// Every statement is planned and run inside a READ ONLY transaction over the
// extended protocol, which refuses multiple statements in one call, so a
// statement can neither write nor smuggle a COMMIT to escape the
// transaction. The database user's own privileges remain the hard boundary.

const executeChunkRows = 500

var errReadOnly = errors.New("only read queries can run through Marmot")

// poolIdleTTL is how long a pool can go unused before it is closed.
const poolIdleTTL = 10 * time.Minute

// queryPools holds one pool per source config. Several sources served by the same plugin process are queried at once, so each keeps its own pool rather than closing another source's.
type queryPools struct {
	mu    sync.Mutex
	pools map[string]*cachedPool
}

type cachedPool struct {
	pool     *pgxpool.Pool
	lastUsed time.Time
}

func (s *Source) queryPool(ctx context.Context, config *Config) (*pgxpool.Pool, error) {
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

// closeIdle closes pools unused for poolIdleTTL. Close waits for connections still in use, so it runs in the background and a long query on an idle-looking pool finishes first.
func (q *queryPools) closeIdle(now time.Time) {
	for hash, c := range q.pools {
		if now.Sub(c.lastUsed) > poolIdleTTL {
			delete(q.pools, hash)
			go c.pool.Close()
		}
	}
}

func openQueryPool(ctx context.Context, config *Config) (*pgxpool.Pool, error) {
	poolConfig, err := pgxpool.ParseConfig(queryURL(config, config.QueryDatabase))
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
		return nil, fmt.Errorf("connecting to TimescaleDB: %w", err)
	}

	log.Debug().Str("host", config.Host).Str("database", config.QueryDatabase).Msg("Opened TimescaleDB pool for data queries")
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
		// The caller's context may already be cancelled after a truncated
		// read, and the connection must still go back clean.
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()
	return fn(tx)
}

// nameCounting gives the connection a name of its own for the statements Marmot starts by itself, so that whoever watches the database knows them, and sets ownNames for them. Both end with the transaction.
func nameCounting(ctx context.Context, tx pgx.Tx, identity string) error {
	if identity != "marmot" {
		return nil
	}
	// Each statement is to see what others have made by then, whatever the login's default is
	if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL READ COMMITTED; SET LOCAL application_name = 'marmot-counting'; "+ownNames); err != nil {
		return fmt.Errorf("naming the connection: %w", err)
	}
	return nil
}

// queryRows runs a statement as it was asked for, or its EXPLAIN. One of Marmot's own goes through countRows.
func queryRows(ctx context.Context, tx pgx.Tx, req pluginsdk.QueryRequest, run string) (pgx.Rows, error) {
	if req.Identity == "marmot" {
		return countRows(ctx, tx, req.Statement, run)
	}
	return tx.Query(ctx, run, pgx.QueryExecModeExec)
}

type relation struct {
	schema string
	name   string
}

// mappedRelation is what a chunk relation resolves to: the hypertable or
// continuous aggregate it belongs to, and the asset type discovery gives it.
type mappedRelation struct {
	relation  relation
	assetType string
}

// planSummary is what a statement's plan says it reads.
type planSummary struct {
	relations []relation
	// opaqueCalls are the functions the statement calls that may read data the plan cannot name, such as query_to_xml, which runs a query of its own at execution time.
	opaqueCalls []string
	// cost is the planner's for the whole statement, in pages read one after another.
	cost float64
}

// pageBytes is what PostgreSQL reads at once, unless it was built otherwise.
const pageBytes = 8192

// nameKeys are EXPLAIN fields that hold names rather than expressions, so they are not searched for function calls.
var nameKeys = map[string]bool{
	"Node Type": true, "Relation Name": true, "Schema": true, "Alias": true,
	"Index Name": true, "CTE Name": true, "Subplan Name": true,
}

// parsePlan walks EXPLAIN (FORMAT JSON, VERBOSE) output and returns every
// relation the statement scans and every function it calls that is not known
// to be safe. It refuses plans that modify data, which catches data-modifying
// CTEs inside an otherwise read-only SELECT. Views are expanded by the
// planner, so a statement over a view references its base tables and the
// functions the view calls; a statement over a hypertable references its
// chunks, which PlanQuery maps back to the hypertable afterwards.
func parsePlan(planJSON []byte) (*planSummary, error) {
	var explained []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &explained); err != nil {
		return nil, fmt.Errorf("parsing plan: %w", err)
	}

	summary := &planSummary{}
	seenRelation := map[relation]bool{}
	seenCall := map[string]bool{}
	var walk func(v any, key string) error
	walk = func(v any, key string) error {
		switch v := v.(type) {
		case map[string]any:
			if nodeType, _ := v["Node Type"].(string); nodeType == "ModifyTable" || nodeType == "LockRows" {
				return errReadOnly
			}
			if name, _ := v["Relation Name"].(string); name != "" {
				schema, _ := v["Schema"].(string)
				r := relation{schema: schema, name: name}
				if !seenRelation[r] {
					seenRelation[r] = true
					summary.relations = append(summary.relations, r)
				}
			}
			for k, child := range v {
				if err := walk(child, k); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range v {
				if err := walk(child, key); err != nil {
					return err
				}
			}
		case string:
			if nameKeys[key] {
				return nil
			}
			for _, call := range opaqueCalls(v) {
				if !seenCall[call] {
					seenCall[call] = true
					summary.opaqueCalls = append(summary.opaqueCalls, call)
				}
			}
		}
		return nil
	}
	for _, e := range explained {
		if cost, ok := e.Plan["Total Cost"].(float64); ok {
			summary.cost += cost
		}
		if err := walk(e.Plan, ""); err != nil {
			return nil, err
		}
	}
	return summary, nil
}

// internalRelations returns the relations a statement names whose schema is a TimescaleDB or PostgreSQL implementation detail, the only ones that can be chunks or a continuous aggregate's own store.
func internalRelations(relations []relation) []relation {
	var internal []relation
	for _, r := range relations {
		if isInternalSchema(r.schema) {
			internal = append(internal, r)
		}
	}
	return internal
}

// resolveChunks maps chunk relations back to the hypertable or continuous
// aggregate they belong to, which is the identity discovery gives the
// object. TimescaleDB plans a query over a hypertable as a scan of its
// chunks, and a query over a continuous aggregate as a scan of its hidden
// materialization hypertable's chunks, and neither chunk nor materialization
// hypertable is ever catalogued on its own. Only the chunks the plan actually
// named are looked up, so a busy hypertable with thousands of chunks costs
// nothing beyond what the statement already touches. The materialization
// hypertable itself is mapped too, as a statement can name it without the
// plan reading any chunk of it.
func resolveChunks(ctx context.Context, tx pgx.Tx, chunks []relation) (map[relation]mappedRelation, error) {
	if len(chunks) == 0 {
		return nil, nil
	}

	if _, err := tx.Exec(ctx, ownNames); err != nil {
		return nil, fmt.Errorf("querying chunks: %w", err)
	}
	schemas := make([]string, len(chunks))
	names := make([]string, len(chunks))
	for i, c := range chunks {
		schemas[i] = c.schema
		names[i] = c.name
	}

	rows, err := tx.Query(ctx, `
		SELECT
			c.chunk_schema,
			c.chunk_name,
			COALESCE(ca.view_schema, c.hypertable_schema),
			COALESCE(ca.view_name, c.hypertable_name),
			ca.view_name IS NOT NULL AS is_aggregate
		FROM timescaledb_information.chunks c
		LEFT JOIN timescaledb_information.continuous_aggregates ca
			ON ca.materialization_hypertable_schema = c.hypertable_schema
			AND ca.materialization_hypertable_name = c.hypertable_name
		WHERE (c.chunk_schema, c.chunk_name) IN (
			SELECT * FROM ROWS FROM (pg_catalog.unnest($1::text[]), pg_catalog.unnest($2::text[]))
		)
		UNION ALL
		SELECT materialization_hypertable_schema, materialization_hypertable_name, view_schema, view_name, true
		FROM timescaledb_information.continuous_aggregates
		WHERE (materialization_hypertable_schema, materialization_hypertable_name) IN (
			SELECT * FROM ROWS FROM (pg_catalog.unnest($1::text[]), pg_catalog.unnest($2::text[]))
		)`, schemas, names)
	if err != nil {
		return nil, fmt.Errorf("querying chunks: %w", err)
	}
	defer rows.Close()

	resolved := make(map[relation]mappedRelation, len(chunks))
	for rows.Next() {
		var chunkSchema, chunkName, targetSchema, targetName string
		var isAggregate bool
		if err := rows.Scan(&chunkSchema, &chunkName, &targetSchema, &targetName, &isAggregate); err != nil {
			return nil, fmt.Errorf("scanning chunk row: %w", err)
		}
		assetType := "Table"
		if isAggregate {
			assetType = "View"
		}
		resolved[relation{schema: chunkSchema, name: chunkName}] = mappedRelation{
			relation:  relation{schema: targetSchema, name: targetName},
			assetType: assetType,
		}
	}
	return resolved, rows.Err()
}

// PlanQuery asks TimescaleDB what a statement would read via EXPLAIN, so the
// server does the SQL parsing, and maps each relation to the MRN discovery
// gives it so grants written against catalog assets bind here too. A
// relation that is really a hypertable's chunk, or a continuous aggregate's
// materialization hypertable's chunk, is resolved to the object discovery
// catalogues rather than left as the internal name.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	config, err := s.queryConfig(ctx, raw, true)
	if err != nil {
		return nil, err
	}
	pool, err := s.queryPool(ctx, config)
	if err != nil {
		return nil, err
	}

	plan := &pluginsdk.QueryPlan{}
	err = readOnly(ctx, pool, func(tx pgx.Tx) error {
		if err := nameCounting(ctx, tx, req.Identity); err != nil {
			return err
		}
		var planJSON []byte
		rows, err := queryRows(ctx, tx, req, "EXPLAIN (FORMAT JSON, VERBOSE) "+req.Statement)
		if err == nil {
			planJSON, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[[]byte])
		}
		if errors.Is(err, errNotCounted) {
			plan.Incomplete = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("planning statement: %w", explainMissing(err, config.QueryDatabase))
		}

		summary, err := parsePlan(planJSON)
		if err != nil {
			return err
		}

		// The planner counts a page read as 1, so this tells a look at an index from a scan of the table and no more
		plan.EstimatedBytes = int64(math.Ceil(min(summary.cost, 1<<50))) * pageBytes

		read, err := readNamed(ctx, tx, req.Statement)
		var denied *pgconn.PgError
		if errors.As(err, &denied) && denied.Code == "42501" {
			plan.Incomplete = true
			log.Info().Err(err).Msg("The role may not read what a statement names; it needs access to the whole source")
			return nil
		}
		if err != nil {
			return err
		}

		// A table grant only means something if the plan names everything the statement reads; a function that runs its own query reads tables the plan never shows, so access to the whole source is needed instead.
		if opaque := slices.Concat(summary.opaqueCalls, read.opaque); len(opaque) > 0 {
			plan.Incomplete = true
			log.Info().Strs("functions", opaque).Msg("Statement calls functions that may read unlisted tables; it needs access to the whole source")
		}

		relations := make([]relation, len(read.tables))
		for i, t := range read.tables {
			relations[i] = t.relation
		}
		resolved, err := resolveChunks(ctx, tx, internalRelations(relations))
		if err != nil {
			return fmt.Errorf("mapping chunks to hypertables: %w", err)
		}

		seen := map[string]bool{}
		for _, r := range summary.relations {
			if !slices.Contains(relations, r) {
				return fmt.Errorf("planning statement: its plan reads %s.%s, which it does not name", r.schema, r.name)
			}
		}
		for _, t := range read.tables {
			assetType, target := "Table", t.relation
			if mapped, ok := resolved[target]; ok {
				assetType, target = mapped.assetType, mapped.relation
			} else if t.view {
				assetType = "View"
			}
			mrnValue := assetMRN(config, assetType, config.QueryDatabase, target.schema, target.name)
			if !seen[mrnValue] {
				seen[mrnValue] = true
				plan.ReferencedMRNs = append(plan.ReferencedMRNs, mrnValue)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// ExecuteQuery runs the statement in a read-only transaction and streams rows
// back in chunks, the first carrying the column schema.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	config, err := s.queryConfig(ctx, raw, false)
	if err != nil {
		return err
	}
	pool, err := s.queryPool(ctx, config)
	if err != nil {
		return err
	}

	return readOnly(ctx, pool, func(tx pgx.Tx) error {
		if err := nameCounting(ctx, tx, req.Identity); err != nil {
			return err
		}
		// Closing the rows reads the rest of the result, so the statement has its own context to cancel first when no more rows are wanted.
		queryCtx, stop := context.WithCancel(ctx)
		defer stop()
		rows, err := queryRows(queryCtx, tx, req, req.Statement)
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

		// Always emit the final chunk, even empty, so the schema reaches
		// the host for zero-row results.
		if len(chunk.Rows) > 0 || chunk.Columns != nil {
			return emit(chunk)
		}
		return nil
	})
}
