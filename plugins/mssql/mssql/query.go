package mssql

import (
	"context"
	"database/sql"
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Marmot keeps this plugin's process long-running and may call it
// concurrently, once for each source that uses the plugin, so the query path
// never reads the Source's config (which the SDK rewrites on every call). Each
// call opens its own connection and closes it when done, so nothing one call
// leaves on a session can reach another caller with different grants.
//
// SQL Server has no read-only transaction, so a statement is held to a read
// three ways before it runs. First the text: it must open with SELECT or
// WITH, and outside comments, strings and quoted names it may not hold any of
// the reserved words that write, run code, change the session or reach
// another server; every one of them is reserved in T-SQL, so a name that
// spells one must be quoted, and a scan of the unquoted text cannot be fooled.
// Then the server: with SHOWPLAN_XML on, SQL Server compiles the batch without
// running it and returns one plan per statement, and the batch must be exactly
// one SELECT. Only then does it run, inside a READ COMMITTED transaction that
// is always rolled back. The login's own permissions remain the hard boundary,
// so the README asks for a login that can only read.

const executeChunkRows = 500

// queryExecuteTimeout caps how long a statement may run, whatever the caller's deadline.
const queryExecuteTimeout = 5 * time.Minute

var errReadOnly = errors.New("only a single SELECT statement can run through Marmot")

// leadingKeyword finds a statement's first word after comments, whitespace and opening parentheses.
var leadingKeyword = regexp.MustCompile(`^[\s(]*([A-Za-z]+)`)

// refusedWords are the reserved words that write data or schema, run code, change the session, control transactions or reach another server. A SELECT needs none of them. INTO refuses SELECT INTO, which creates a table.
var refusedWords = regexp.MustCompile(`(?i)\b(?:INSERT|UPDATE|DELETE|MERGE|TRUNCATE|DROP|CREATE|ALTER|GRANT|REVOKE|DENY|EXEC|EXECUTE|INTO|SET|DECLARE|USE|BEGIN|COMMIT|ROLLBACK|SAVE|TRAN|TRANSACTION|BACKUP|RESTORE|DBCC|BULK|KILL|SHUTDOWN|RECONFIGURE|WAITFOR|OPENROWSET|OPENQUERY|OPENDATASOURCE|OPENXML|WRITETEXT|UPDATETEXT|READTEXT|CHECKPOINT|SETUSER|REVERT)\b`)

// refusedClauses are reads with a side effect: NEXT VALUE FOR advances a sequence, which no rollback undoes, and the locking hints hold locks other sessions wait on.
var refusedClauses = regexp.MustCompile(`(?i)\bNEXT\s+VALUE\s+FOR\b|\b(?:UPDLOCK|XLOCK|TABLOCK|TABLOCKX|HOLDLOCK|PAGLOCK|SERIALIZABLE|REPEATABLEREAD)\b`)

// checkReadStatement refuses a statement whose text is not a single read, before anything reaches the server.
func checkReadStatement(statement string) error {
	masked, ok := maskTSQL(statement)
	if !ok {
		return errReadOnly
	}
	m := leadingKeyword.FindStringSubmatch(masked)
	if m == nil {
		return errReadOnly
	}
	switch strings.ToUpper(m[1]) {
	case "SELECT", "WITH":
	default:
		return errReadOnly
	}
	if refusedWords.MatchString(masked) || refusedClauses.MatchString(masked) {
		return errReadOnly
	}
	// A semicolon may end the statement but not start another.
	if i := strings.IndexByte(masked, ';'); i >= 0 && strings.TrimSpace(masked[i+1:]) != "" {
		return errReadOnly
	}
	return nil
}

// maskTSQL blanks comments and the contents of string literals and quoted
// names, keeping the text's shape, so a scan for keywords only sees the
// statement's own words. Block comments nest in T-SQL. It reports false for
// anything left open, which fails closed.
func maskTSQL(statement string) (string, bool) {
	var out strings.Builder
	out.Grow(len(statement))
	for i := 0; i < len(statement); {
		switch {
		case strings.HasPrefix(statement[i:], "--"):
			// A carriage return ends the comment too
			end := strings.IndexAny(statement[i:], "\r\n")
			if end < 0 {
				return out.String(), true
			}
			out.WriteByte('\n')
			i += end + 1
		case strings.HasPrefix(statement[i:], "/*"):
			depth := 0
			for i < len(statement) {
				if strings.HasPrefix(statement[i:], "/*") {
					depth++
					i += 2
					continue
				}
				if strings.HasPrefix(statement[i:], "*/") {
					depth--
					i += 2
					if depth == 0 {
						break
					}
					continue
				}
				i++
			}
			if depth != 0 {
				return "", false
			}
			out.WriteByte(' ')
		case statement[i] == '\'' || statement[i] == '"' || statement[i] == '[':
			closer := statement[i]
			if closer == '[' {
				closer = ']'
			}
			out.WriteByte(statement[i])
			i++
			closed := false
			for i < len(statement) {
				if statement[i] == closer {
					if i+1 < len(statement) && statement[i+1] == closer {
						i += 2
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", false
			}
			out.WriteByte(closer)
			i++
		default:
			out.WriteByte(statement[i])
			i++
		}
	}
	return out.String(), true
}

// showPlan is the part of a SHOWPLAN_XML document the plan check reads.
type showPlan struct {
	Statements []planStatement `xml:"BatchSequence>Batch>Statements>StmtSimple"`
	// Other statement kinds, such as a condition or a cursor, are never a plain SELECT.
	Conditions []struct{} `xml:"BatchSequence>Batch>Statements>StmtCond"`
	Cursors    []struct{} `xml:"BatchSequence>Batch>Statements>StmtCursor"`
	Receives   []struct{} `xml:"BatchSequence>Batch>Statements>StmtReceive"`
	UseDBs     []struct{} `xml:"BatchSequence>Batch>Statements>StmtUseDb"`
}

type planStatement struct {
	Type string `xml:"StatementType,attr"`
}

// planObject is an object a plan reads, with its names in brackets as the plan writes them.
type planObject struct {
	Server, Database, Schema, Table string
}

// planSummary is what a statement's plan says it reads.
type planSummary struct {
	objects []planObject
	// opaque is set when the plan reads something it cannot name: a user-defined function, which may run a query of its own, or a remote server.
	opaque bool
}

// readStatementTypes are the plan statement types of a plain read.
var readStatementTypes = map[string]bool{"SELECT": true, "SELECT WITHOUT QUERY": true}

// parseShowPlan checks a batch's plans are one read and returns what it reads. Every Object element names a table, view or index the plan touches, wherever it sits in the operator tree.
func parseShowPlan(plans [][]byte) (*planSummary, error) {
	summary := &planSummary{}
	statements := 0
	seen := map[planObject]bool{}
	for _, doc := range plans {
		var p showPlan
		if err := xml.Unmarshal(doc, &p); err != nil {
			return nil, fmt.Errorf("parsing plan: %w", err)
		}
		if len(p.Conditions)+len(p.Cursors)+len(p.Receives)+len(p.UseDBs) > 0 {
			return nil, errReadOnly
		}
		for _, st := range p.Statements {
			statements++
			if !readStatementTypes[st.Type] {
				return nil, errReadOnly
			}
		}
		dec := xml.NewDecoder(strings.NewReader(string(doc)))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			el, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			switch el.Name.Local {
			case "Object":
				o := planObject{}
				for _, a := range el.Attr {
					switch a.Name.Local {
					case "Server":
						o.Server = a.Value
					case "Database":
						o.Database = a.Value
					case "Schema":
						o.Schema = a.Value
					case "Table":
						o.Table = a.Value
					}
				}
				if o.Server != "" {
					summary.opaque = true
					continue
				}
				if o.Table == "" || seen[o] {
					continue
				}
				seen[o] = true
				summary.objects = append(summary.objects, o)
			case "UserDefinedFunction", "RemoteQuery", "RemoteScan", "RemoteRange", "RemoteFetch":
				summary.opaque = true
			case "RelOp":
				for _, a := range el.Attr {
					if a.Name.Local == "PhysicalOp" && strings.HasPrefix(a.Value, "Remote") {
						summary.opaque = true
					}
				}
			}
		}
	}
	if statements != 1 {
		return nil, errReadOnly
	}
	return summary, nil
}

// openQueryDB opens a connection for one query call on the configured query database.
func openQueryDB(ctx context.Context, raw pluginsdk.RawConfig) (*sql.DB, *Config, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	db, err := openDBAs(ctx, config, config.queryDatabase(), "marmot-query")
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to SQL Server: %w", err)
	}
	return db, config, nil
}

// showPlanFor has SQL Server compile the statement without running it and checks the result is one read. It runs on conn, which is left with SHOWPLAN_XML off again.
func showPlanFor(ctx context.Context, conn *sql.Conn, statement string) (*planSummary, error) {
	if _, err := conn.ExecContext(ctx, "SET SHOWPLAN_XML ON"); err != nil {
		return nil, fmt.Errorf("turning on SHOWPLAN_XML, which needs the SHOWPLAN permission: %w", err)
	}
	plans, planErr := readPlans(ctx, conn, statement)
	if _, err := conn.ExecContext(context.WithoutCancel(ctx), "SET SHOWPLAN_XML OFF"); err != nil {
		// The connection is closed with the call, so a session stuck with SHOWPLAN on never runs anything.
		return nil, fmt.Errorf("turning off SHOWPLAN_XML: %w", err)
	}
	if planErr != nil {
		return nil, planErr
	}
	return parseShowPlan(plans)
}

// readPlans reads the plan documents SHOWPLAN_XML returns for a batch, one result set per statement.
func readPlans(ctx context.Context, conn *sql.Conn, statement string) ([][]byte, error) {
	rows, err := conn.QueryContext(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	defer rows.Close()
	var plans [][]byte
	for {
		for rows.Next() {
			var doc string
			if err := rows.Scan(&doc); err != nil {
				return nil, fmt.Errorf("reading plan: %w", err)
			}
			plans = append(plans, []byte(doc))
		}
		if !rows.NextResultSet() {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	return plans, nil
}

// PlanQuery asks SQL Server what a statement would read via SHOWPLAN_XML, so
// the server does the parsing, and maps each table and view to the MRN
// discovery gives it so grants written against catalog assets bind here too.
// Views are expanded in a plan, so a statement over a view lists its base
// tables.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if err := checkReadStatement(req.Statement); err != nil {
		return nil, err
	}
	db, config, err := openQueryDB(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("opening a session: %w", err)
	}
	defer conn.Close()

	summary, err := showPlanFor(ctx, conn, req.Statement)
	if err != nil {
		return nil, err
	}

	plan := &pluginsdk.QueryPlan{Incomplete: summary.opaque}
	seen := map[string]bool{}
	for _, o := range summary.objects {
		database := unquoteIdent(o.Database)
		if database == "" {
			database = config.queryDatabase()
		}
		schema, table := unquoteIdent(o.Schema), unquoteIdent(o.Table)
		assetType, ok := objectAssetType(ctx, conn, database, schema, table)
		if !ok {
			// A temporary table, a table-valued function or anything else discovery does not catalogue cannot be granted by MRN.
			plan.Incomplete = true
			continue
		}
		m := assetMRN(config, assetType, database, schema, table)
		if !seen[m] {
			seen[m] = true
			plan.ReferencedMRNs = append(plan.ReferencedMRNs, m)
		}
	}
	if plan.Incomplete {
		log.Info().Msg("Statement reads something its plan cannot name as a catalogued table; it needs access to the whole source")
	}
	return plan, nil
}

// objectAssetType is the asset type discovery gives an object, or false for an object it does not catalogue.
func objectAssetType(ctx context.Context, conn *sql.Conn, database, schema, table string) (string, bool) {
	// A database name cannot be a bound parameter, so it is bracket quoted; the schema and object names are bound.
	var objectType string
	err := conn.QueryRowContext(ctx, `
		SELECT RTRIM(o.type) FROM `+quoteIdent(database)+`.sys.objects o
		JOIN `+quoteIdent(database)+`.sys.schemas s ON s.schema_id = o.schema_id
		WHERE s.name = @p1 AND o.name = @p2`, schema, table).Scan(&objectType)
	if err != nil {
		return "", false
	}
	switch objectType {
	case "U":
		return "Table", true
	case "V":
		return "View", true
	}
	return "", false
}

// ExecuteQuery checks the statement is one read, then runs it in a READ
// COMMITTED transaction that is always rolled back, and streams rows back in
// chunks, the first carrying the column schema.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if err := checkReadStatement(req.Statement); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, queryExecuteTimeout)
	defer cancel()

	db, _, err := openQueryDB(ctx, raw)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("opening a session: %w", err)
	}
	defer conn.Close()

	if _, err := showPlanFor(ctx, conn, req.Statement); err != nil {
		return err
	}

	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, req.Statement)
	if err != nil {
		return fmt.Errorf("executing statement: %w", err)
	}
	defer rows.Close()
	return streamRows(rows, req.MaxRows, emit)
}

// streamRows sends rows to emit in chunks of executeChunkRows, stopping at maxRows when it is set.
func streamRows(rows *sql.Rows, maxRows int64, emit func(pluginsdk.QueryResultChunk) error) error {
	columnTypes, err := rows.ColumnTypes()
	if err != nil {
		return fmt.Errorf("reading columns: %w", err)
	}
	columns := make([]pluginsdk.QueryColumn, len(columnTypes))
	dbTypes := make([]string, len(columnTypes))
	for i, ct := range columnTypes {
		dbTypes[i] = ct.DatabaseTypeName()
		columns[i] = pluginsdk.QueryColumn{Name: ct.Name(), Type: strings.ToLower(dbTypes[i])}
	}

	chunk := pluginsdk.QueryResultChunk{Columns: columns}
	var sent int64
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return fmt.Errorf("scanning row: %w", err)
		}
		for i, v := range values {
			values[i] = convertValue(v, dbTypes[i])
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
