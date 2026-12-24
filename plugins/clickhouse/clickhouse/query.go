package clickhouse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Marmot keeps this plugin's process long-running and may call it
// concurrently, once for each source that uses the plugin, so the query path
// never reads the Source's config (which the SDK rewrites on every call) and
// instead keeps one connection per config, keyed by a hash of it.
//
// Every statement runs with the readonly setting, which ClickHouse enforces
// server-side: it refuses writes, DDL and changes to settings, and both the
// native and HTTP protocols accept one statement per call, so a statement can
// neither write nor smuggle a second statement past it. A user whose
// profile is already readonly refuses some of these settings, and the server
// then enforces readonly itself; see probeSettings. readonly does not,
// however, stop table functions that read data outside ClickHouse (url,
// s3, remote, mysql, and the like), so this plugin refuses those outright
// before a statement ever reaches the server. The ClickHouse user's own
// grants remain the hard boundary underneath all of this.

const executeChunkRows = 500

var errReadOnly = errors.New("only read queries can run through Marmot")

// queryExecutionTimeoutSeconds bounds how long a planned or executed statement may run on the server, matching the limit Discover's own connection already uses.
const queryExecutionTimeoutSeconds = 60

// connIdleTTL is how long a connection can go unused before it is closed.
const connIdleTTL = 10 * time.Minute

// queryConns holds one connection per source config. Several sources served by the same plugin process are queried at once, so each keeps its own connection rather than closing another source's.
type queryConns struct {
	mu    sync.Mutex
	conns map[string]*cachedConn
}

type cachedConn struct {
	conn     clickhouse.Conn
	allow    settingsAllowance
	lastUsed time.Time
}

// connect returns a live connection for the config, reusing the cached one when it still answers a ping. The cache key covers the TLS files as they are on disk, so a renewed CA or client certificate gets a fresh connection and the old one closes once idle.
func (s *Source) connect(ctx context.Context, raw pluginsdk.RawConfig) (*cachedConn, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	hash := configHash(config) + fileStamp(config)

	if c := s.query.get(hash); c != nil {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := c.conn.Ping(pingCtx)
		cancel()
		if err == nil {
			return c, nil
		}
		log.Warn().Err(err).Msg("Cached ClickHouse connection failed ping, reconnecting")
		s.query.drop(hash, c)
	}

	// Opening can take seconds, so it happens outside the lock and never holds up queries to other sources.
	conn, allow, err := openConn(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connecting to ClickHouse: %w", err)
	}
	return s.query.put(hash, &cachedConn{conn: conn, allow: allow}), nil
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

// put caches a newly opened connection, or keeps the one another call opened for the same config meanwhile and closes this one.
func (q *queryConns) put(hash string, fresh *cachedConn) *cachedConn {
	q.mu.Lock()
	defer q.mu.Unlock()
	if c, ok := q.conns[hash]; ok {
		go func() { _ = fresh.conn.Close() }()
		c.lastUsed = time.Now()
		return c
	}
	if q.conns == nil {
		q.conns = make(map[string]*cachedConn)
	}
	fresh.lastUsed = time.Now()
	q.conns[hash] = fresh
	return fresh
}

// drop removes a connection that failed its ping, unless it has already been replaced.
func (q *queryConns) drop(hash string, stale *cachedConn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.conns[hash] == stale {
		delete(q.conns, hash)
		go func() { _ = stale.conn.Close() }()
	}
}

// closeIdle closes connections unused for connIdleTTL. Close waits for queries still running, so it runs in the background.
func (q *queryConns) closeIdle(now time.Time) {
	for hash, c := range q.conns {
		if now.Sub(c.lastUsed) > connIdleTTL {
			delete(q.conns, hash)
			go func() { _ = c.conn.Close() }()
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

// readKeywords are the statements that only read. Anything else is refused before a statement reaches ClickHouse, because PlanQuery must have no side effects and EXPLAIN itself only accepts SELECT.
var readKeywords = map[string]bool{"select": true, "with": true}

// sqlCode returns statement with every comment and string literal blanked out, so pattern matching never mistakes commented-out or quoted SQL for the real thing. The second return value is false when a comment or literal is never closed, which callers treat as a statement they cannot vouch for.
func sqlCode(statement string) (string, bool) {
	var code strings.Builder
	for i := 0; i < len(statement); i++ {
		switch {
		case lineComment.MatchString(statement[i:]):
			end := strings.IndexByte(statement[i:], '\n')
			if end < 0 {
				return code.String(), true
			}
			i += end
			code.WriteByte(' ')
		case strings.HasPrefix(statement[i:], "/*"):
			end := commentEnd(statement[i:])
			if end < 0 {
				return code.String(), false
			}
			i += end - 1
			code.WriteByte(' ')
		case statement[i] == '$' && !inWord(statement, i) && heredocTag.MatchString(statement[i:]):
			tag := heredocTag.FindString(statement[i:])
			end := strings.Index(statement[i+len(tag):], tag)
			if end < 0 {
				return code.String(), false
			}
			i += 2*len(tag) + end - 1
			code.WriteString("''")
		case statement[i] == '\'' || statement[i] == '"' || statement[i] == '`':
			quote, start := statement[i], i+1
			closed := false
			for i++; i < len(statement); i++ {
				if statement[i] == '\\' {
					i++
					continue
				}
				if statement[i] == quote {
					if i+1 < len(statement) && statement[i+1] == quote {
						i++
						continue
					}
					closed = true
					break
				}
			}
			if !closed {
				return code.String(), false
			}
			name := statement[start:i]
			switch {
			case quote == '\'':
				code.WriteString("''")
			case strings.Contains(name, `\`):
				// An escape can spell a function's name
				return code.String(), false
			default:
				code.WriteString(quotedName(name))
			}
		case strings.HasPrefix(statement[i:], "‘"), strings.HasPrefix(statement[i:], "“"):
			// Typographic quotes, three bytes each, that a word processor makes of plain ones
			closing, text := "’", "''"
			if strings.HasPrefix(statement[i:], "“") {
				closing = "”"
			}
			end := strings.Index(statement[i:], closing)
			if end < 0 {
				return code.String(), false
			}
			if closing == "”" {
				name := statement[i+3 : i+end]
				if strings.Contains(name, `\`) {
					return code.String(), false
				}
				text = quotedName(name)
			}
			code.WriteString(text)
			i += end + 2
		case statement[i] == '\v' || statement[i] >= utf8.RuneSelf:
			// No name goes on past these outside quotes, and most of them are blanks to ClickHouse
			code.WriteByte(' ')
		default:
			code.WriteByte(statement[i])
		}
	}
	return code.String(), true
}

var (
	// heredocTag opens a string that ends at the same tag, such as $$ or $body$.
	heredocTag = regexp.MustCompile(`^\$\w*\$`)
	plainName  = regexp.MustCompile(`^\w+$`)
	// lineComment opens a comment that ends with its line. ClickHouse takes a minus sign for a hyphen too.
	lineComment = regexp.MustCompile(`^(?:[-−]{2}|//|#)`)
)

// quotedName is what sqlCode puts for a name in quotes. A function may be called by its name in quotes, so a plain one is kept.
func quotedName(name string) string {
	if plainName.MatchString(name) {
		return " " + name + " "
	}
	return " x "
}

// inWord reports whether the character at i goes on a name or number begun before it.
func inWord(s string, i int) bool {
	return i > 0 && (s[i-1] == '$' || plainName.MatchString(s[i-1:i]))
}

// commentEnd is where the block comment that s begins with ends, or -1. Comments nest in ClickHouse.
func commentEnd(s string) int {
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			i++
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// isReadStatement reports whether a statement's first keyword, after any comments and opening parentheses, is a read.
func isReadStatement(statement string) bool {
	code, ok := sqlCode(statement)
	if !ok {
		return false
	}
	rest := strings.TrimLeft(code, " \t\r\n(")
	end := strings.IndexFunc(rest, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	})
	if end < 0 {
		end = len(rest)
	}
	return readKeywords[strings.ToLower(rest[:end])]
}

// externalTableFunctionCall matches ClickHouse table functions that read data from outside ClickHouse itself, such as an arbitrary URL, a file on disk, or another database entirely. ClickHouse function names are case sensitive, but the match is case insensitive anyway so a miscased call is refused rather than let through on a technicality.
var externalTableFunctionCall = regexp.MustCompile(`(?i)\b(?:(?:url|s3|gcs|cosn|oss|file|hdfs|azureBlobStorage)(?:Cluster)?|(?:deltaLake|hudi|iceberg|paimon)(?:S3|Azure|HDFS|Local)?(?:Cluster)?|remote|remoteSecure|cluster|clusterAllReplicas|mysql|postgresql|mongodb|redis|sqlite|mssql|oracle|hive|bigquery|elasticsearch|ytsaurus|arrowFlight|prometheusQuery|prometheusQueryRange|odbc|jdbc|filesystem|executable|eval|input)\s*\(`)

// callsExternalTableFunction reports whether a statement calls a table function that reads outside ClickHouse. These are refused outright rather than merely marked incomplete, because planning must never risk a side effect such as dialling a URL.
func callsExternalTableFunction(statement string) bool {
	code, ok := sqlCode(statement)
	if !ok {
		// An unresolved comment or literal might be hiding a call, so the check fails closed.
		return true
	}
	return externalTableFunctionCall.MatchString(code)
}

// dictionaryFunctionCall matches ClickHouse's dictGet family, which reads a dictionary by name rather than a table the plan can resolve, and joinGet, which does the same with a Join table.
var dictionaryFunctionCall = regexp.MustCompile(`(?i)\b(?:dict[A-Za-z0-9]*|joinGet[A-Za-z]*)\s*\(`)

// callsDictionaryFunction reports whether a statement reads a dictionary, which PlanQuery cannot name as a table and so marks the plan incomplete instead of refusing it outright.
func callsDictionaryFunction(statement string) bool {
	code, ok := sqlCode(statement)
	if !ok {
		return true
	}
	return dictionaryFunctionCall.MatchString(code)
}

// relation is a database and table name as ClickHouse's query plan names it.
type relation struct {
	database string
	table    string
}

// planSummary is what a statement's plan says it reads.
type planSummary struct {
	relations []relation
	// unresolvedNodeTypes are plan node types that read storage the plan cannot name as a specific table, such as a non-MergeTree engine or a table function. The host then needs a grant on the whole source, because grants on the listed tables cannot cover what the statement really reads.
	unresolvedNodeTypes []string
}

// parsePlan walks ClickHouse's EXPLAIN PLAN (FORMAT JSON) output and
// collects every MergeTree-family table it scans. Views, normal and
// materialised, are expanded by the planner into the tables behind them, so
// a statement over a view names those tables rather than the view itself.
// Any other storage read, such as a non-MergeTree engine or a table
// function the planner did not already refuse, cannot be named as a table
// from this plan alone and is recorded as unresolved.
func parsePlan(planJSON []byte) (*planSummary, error) {
	var explained []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &explained); err != nil {
		return nil, fmt.Errorf("parsing plan: %w", err)
	}

	summary := &planSummary{}
	seenRelation := map[relation]bool{}
	seenNodeType := map[string]bool{}
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		nodeType, _ := node["Node Type"].(string)
		switch {
		case nodeType == "ReadFromMergeTree":
			if desc, _ := node["Description"].(string); desc != "" {
				if db, table, ok := strings.Cut(desc, "."); ok {
					r := relation{database: db, table: table}
					if !seenRelation[r] {
						seenRelation[r] = true
						summary.relations = append(summary.relations, r)
					}
				}
			}
		case strings.HasPrefix(nodeType, "ReadFrom"):
			if !seenNodeType[nodeType] {
				seenNodeType[nodeType] = true
				summary.unresolvedNodeTypes = append(summary.unresolvedNodeTypes, nodeType)
			}
		}
		if children, ok := node["Plans"].([]any); ok {
			for _, child := range children {
				if childMap, ok := child.(map[string]any); ok {
					walk(childMap)
				}
			}
		}
	}
	for _, e := range explained {
		walk(e.Plan)
	}
	return summary, nil
}

// relationMRN reproduces the MRN discovery gives a table, so grants written against catalog assets bind on the query path too. ReadFromMergeTree only ever backs a Table asset; a view never reaches this node because the planner expands it into its underlying tables first.
func relationMRN(cfg *Config, r relation) string {
	return assetMRN(cfg, "Table", r.database, r.table)
}

// PlanQuery asks ClickHouse what a statement would read via EXPLAIN PLAN,
// so the server does the SQL parsing, and maps each table to the MRN
// discovery gives it so grants written against catalog assets bind here
// too. A statement is refused outright, before ClickHouse ever sees it, if
// its first keyword is not a read or it calls a table function that reads
// outside ClickHouse.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if !isReadStatement(req.Statement) {
		return nil, errReadOnly
	}
	if callsExternalTableFunction(req.Statement) {
		return nil, errReadOnly
	}

	conn, err := s.connect(ctx, raw)
	if err != nil {
		return nil, err
	}
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}

	var planJSON string
	if err := conn.conn.QueryRow(conn.allow.apply(ctx, true, req.MaxRows), "EXPLAIN PLAN json=1 "+req.Statement).Scan(&planJSON); err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}

	summary, err := parsePlan([]byte(planJSON))
	if err != nil {
		return nil, err
	}

	plan := &pluginsdk.QueryPlan{Incomplete: len(summary.unresolvedNodeTypes) > 0 || callsDictionaryFunction(req.Statement)}
	if len(summary.unresolvedNodeTypes) > 0 {
		log.Info().Strs("node_types", summary.unresolvedNodeTypes).Msg("Statement reads storage the plan cannot name as a table; it needs access to the whole source")
	}
	for _, r := range summary.relations {
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, relationMRN(config, r))
	}
	return plan, nil
}

// ExecuteQuery runs the statement read-only and streams rows back in
// chunks, the first carrying the column schema. Marmot always plans a
// statement before executing it, so writes and external table functions
// have already been refused by PlanQuery; the same checks run here too, so
// ExecuteQuery is never the only thing standing between a write and
// ClickHouse.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if !isReadStatement(req.Statement) {
		return errReadOnly
	}
	if callsExternalTableFunction(req.Statement) {
		return errReadOnly
	}

	conn, err := s.connect(ctx, raw)
	if err != nil {
		return err
	}

	rows, err := conn.conn.Query(conn.allow.apply(ctx, true, req.MaxRows), req.Statement)
	if err != nil {
		return fmt.Errorf("executing statement: %w", err)
	}
	defer rows.Close()

	return streamRows(rows, req.MaxRows, emit)
}

// streamRows sends rows to emit in chunks of executeChunkRows, stopping at maxRows when it is set.
func streamRows(rows driver.Rows, maxRows int64, emit func(pluginsdk.QueryResultChunk) error) error {
	colTypes := rows.ColumnTypes()
	columns := make([]pluginsdk.QueryColumn, len(colTypes))
	for i, ct := range colTypes {
		columns[i] = pluginsdk.QueryColumn{Name: ct.Name(), Type: ct.DatabaseTypeName()}
	}

	chunk := pluginsdk.QueryResultChunk{Columns: columns}
	var sent int64
	for rows.Next() {
		scanDests := make([]any, len(colTypes))
		for i, ct := range colTypes {
			scanDests[i] = reflect.New(ct.ScanType()).Interface()
		}
		if err := rows.Scan(scanDests...); err != nil {
			return fmt.Errorf("scanning row: %w", err)
		}

		row := make([]any, len(colTypes))
		for i, dest := range scanDests {
			row[i] = convertClickHouseValue(reflect.ValueOf(dest).Elem().Interface())
		}

		chunk.Rows = append(chunk.Rows, row)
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
