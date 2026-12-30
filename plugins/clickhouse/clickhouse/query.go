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
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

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

// readKeywords are the statements that only read. Anything else is refused before a statement reaches ClickHouse, because PlanQuery must have no side effects.
var readKeywords = map[string]bool{"select": true, "with": true}

// syntax is ClickHouse's. Two minus signs of which one is typographic are refused, because whether they begin a comment depends on the server's version.
var syntax = sqlSyntax{lineComments: []string{"--", "//", "#"}, nests: true, names: "\"`", texts: `'`, escapes: "'\"`", tags: true, curly: true, refused: []string{"−−", "-−", "−-"}}

// isReadStatement reports whether a statement's first keyword, after any comments and opening parentheses, is a read.
func isReadStatement(statement string) bool {
	words, err := syntax.read(statement)
	return err == nil && !words.taggedAnyhow(statement) && words.first().kind == kindWord && readKeywords[words.first().text]
}

// maxDollars is how many dollar signs outside quotes are looked at, each of which takes a search through the statement.
const maxDollars = 1000

// taggedAnyhow reports whether a dollar sign outside quotes can begin a string. Up to version 25.3 whatever stands between it and the next one is a tag, when the same comes again. Where that ends at a dollar sign outside quotes too, both ways go on with the same words and hide none.
func (words sqlWords) taggedAnyhow(statement string) bool {
	seen := 0
	for _, w := range words {
		if !w.sign("$") {
			continue
		}
		if seen++; seen > maxDollars {
			return true
		}
		length := strings.IndexByte(statement[w.to:], '$')
		if length < 0 {
			return false
		}
		end := w.to + length + 1
		if again := strings.Index(statement[end:], statement[w.from:end]); again >= 0 {
			again = end + again + end - w.from
			if !slices.ContainsFunc(words, func(w sqlWord) bool { return w.sign("$") && w.to == again }) {
				return true
			}
		}
	}
	return false
}

// externalFunctions are those that are no table function alone, so that ClickHouse also takes them by name in APPLY and arrayMap.
const externalFunctions = `file|ai(?:Classify|Embed|Extract|Filter|Generate|Redact|Similarity|Translate)`

var externalFunction = regexp.MustCompile(`(?i)^(?:` + externalFunctions + `)$`)

// externalTableFunction matches the names of ClickHouse table functions that read data from outside ClickHouse itself, such as an arbitrary URL, a file on disk, or another database entirely, and of the functions that send data to a language model's provider. ClickHouse function names are case sensitive, but the match is case insensitive anyway so a miscased call is refused rather than let through on a technicality.
var externalTableFunction = regexp.MustCompile(`(?i)^(?:(?:url|s3|gcs|cosn|oss|file|hdfs|azureBlobStorage)(?:Cluster)?|(?:deltaLake|hudi|iceberg|paimon)(?:S3|Azure|HDFS|Local)?(?:Cluster)?|remote|remoteSecure|cluster|clusterAllReplicas|mysql|postgresql|mongodb|redis|sqlite|mssql|oracle|hive|bigquery|elasticsearch|ytsaurus|arrowFlight|prometheusQuery|prometheusQueryRange|odbc|jdbc|filesystem|executable|eval|input|` + externalFunctions + `)$`)

// callsExternalTableFunction reports whether a statement calls a table function that reads outside ClickHouse, or hands one of externalFunctions to APPLY or a function such as arrayMap by its name. These are refused outright rather than merely marked incomplete.
func callsExternalTableFunction(statement string) bool {
	words, err := syntax.read(statement)
	if err != nil {
		// What cannot be read might be hiding a call
		return true
	}
	if words.called(externalTableFunction.MatchString) {
		return true
	}
	for i := range words {
		if words[i].is("apply") && words.appliesExternal(i) {
			return true
		}
		if words[i].sign("(") && words.at(i-1).can(func(name string) bool {
			return len(name) > 5 && (strings.HasPrefix(name, "array") || strings.HasPrefix(name, "map"))
		}) && words.takesExternal(i) {
			return true
		}
	}
	return false
}

// appliesExternal reports whether the APPLY at i is given the name of one of externalFunctions, in brackets or without.
func (words sqlWords) appliesExternal(i int) bool {
	for i++; words.at(i).sign("("); i++ {
	}
	return externalFunction.MatchString(words.at(i).text)
}

// takesExternal reports whether the first argument in the brackets that open at i is the name of one of externalFunctions. It may have brackets of its own or be given another name. With neither it is a function only when another argument follows.
func (words sqlWords) takesExternal(i int) bool {
	inner := 0
	for i++; words.at(i).sign("("); i++ {
		inner++
	}
	if !externalFunction.MatchString(words.at(i).text) {
		return false
	}
	i++
	if words.at(i).is("as") {
		i += 2
	}
	return words.at(i).sign(",") || inner > 0 && words.at(i).sign(")")
}

// relationMRN reproduces the MRN discovery gives a table, so grants written against catalog assets bind on the query path too.
func relationMRN(cfg *Config, r relation) string {
	if r.view {
		return assetMRN(cfg, "View", r.database, r.table)
	}
	return assetMRN(cfg, "Table", r.database, r.table)
}

// PlanQuery says which tables a statement reads, by the MRNs discovery gives
// them, so grants written against catalog assets bind here too. ClickHouse
// parses the statement and runs no part of it, because this comes before
// anyone has decided whether it may run; see tableReader. A statement is
// refused outright, before ClickHouse ever sees it, if its first keyword is
// not a read or it calls a table function that reads outside ClickHouse.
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

	plan, err := (&tableReader{conn: conn}).plan(ctx, config, req.Statement)
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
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

// scanRow reads a row. The driver panics for some types, such as Map(UInt8, Int256), which would end the process and every query in it.
func scanRow(rows driver.Rows, dests []any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			var types []string
			for _, ct := range rows.ColumnTypes() {
				types = append(types, ct.DatabaseTypeName())
			}
			log.Error().Interface("panic", r).Strs("types", types).Bytes("stack", debug.Stack()).Msg("ClickHouse driver panicked on a row")
			err = fmt.Errorf("the ClickHouse driver cannot read a row of %s, wrap the maps in it in toString()", strings.Join(types, ", "))
		}
	}()
	return rows.Scan(dests...)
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
		if err := scanRow(rows, scanDests); err != nil {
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
