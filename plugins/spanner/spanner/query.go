package spanner

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Data queries run against one database, query_instance and query_database, in a single-use read-only transaction. Spanner refuses DML in a read-only transaction and never runs DDL through a query, so nothing a statement says can change data or schema; the text check below is a second line that turns anything but one SELECT or WITH query away before it reaches Spanner, with a clearer message. The credentials are the outer boundary: give them read access only.

const (
	// queryChunkRows is the most rows one result chunk carries.
	queryChunkRows = 500
	// previewRows is how many rows a table preview shows.
	previewRows = 10
)

var errReadOnly = errors.New("only a single SELECT or WITH query can run through Marmot")

// changeKeywords change something. No query may use one outside literals and quoted names.
var changeKeywords = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true, "create": true, "drop": true, "alter": true, "truncate": true, "grant": true,
	"revoke": true, "call": true, "execute": true, "exec": true,
}

// googleSyntax and postgresSyntax are Spanner's two dialects. Which one a database has is not known here, so a statement has to be a read in both, or not closed in one, which then cannot run it.
var (
	googleSyntax   = sqlSyntax{lineComments: []string{"--", "#"}, names: "`", texts: `'"`, escapes: `'"`, triple: true}
	postgresSyntax = sqlSyntax{lineComments: []string{"--"}, names: `"`, texts: `'`, escapesAfter: []string{"e"}, tags: true}
)

// readOnlyStatement checks that a statement is a single query and returns it without a trailing semicolon.
func readOnlyStatement(sql string) (string, error) {
	end := -1
	for sign, syntax := range map[string]sqlSyntax{"$": googleSyntax, "`": postgresSyntax} {
		words, err := syntax.read(sql)
		// GoogleSQL has no dollar sign outside quotes, and PostgreSQL no backtick
		if errors.Is(err, errOpen) || slices.ContainsFunc(words, func(w sqlWord) bool { return w.sign(sign) }) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("%w: %w", errReadOnly, err)
		}
		to, single := words.single()
		if !single {
			return "", fmt.Errorf("%w: the text holds more than one statement", errReadOnly)
		}
		if !words.withoutHint().first().is("select", "with") {
			return "", errReadOnly
		}
		if w := words.uses(changeKeywords); w != "" {
			return "", fmt.Errorf("%w: %s is not allowed", errReadOnly, strings.ToUpper(w))
		}
		end = max(end, to)
	}
	if end < 0 {
		return "", fmt.Errorf("%w: %w", errReadOnly, errOpen)
	}
	return strings.TrimSpace(sql[:end]), nil
}

// withoutHint leaves out the @{...} that a GoogleSQL statement may begin with.
func (words sqlWords) withoutHint() sqlWords {
	at := 0
	for words.at(at).sign("(") {
		at++
	}
	if !words.at(at).sign("@") || !words.at(at+1).sign("{") {
		return words
	}
	for i := at; i < len(words); i++ {
		if words[i].sign("}") {
			return words[i+1:]
		}
	}
	return words
}

// knownScans are the scan types that read a table or index the plan names, or rows an earlier step produced. Any other scan may read data the plan does not name, so it marks the plan incomplete.
var knownScans = map[string]bool{"TableScan": true, "IndexScan": true, "BatchScan": true}

// PlanQuery asks Spanner for the statement's plan without running it and maps each table and index it scans to the MRN discovery gives the table.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	stmt, err := readOnlyStatement(req.Statement)
	if err != nil {
		return nil, err
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	instanceID, databaseID, err := config.queryTarget()
	if err != nil {
		return nil, err
	}
	b, err := s.backendFor(ctx, config)
	if err != nil {
		return nil, err
	}
	defer b.Close()

	nodes, err := b.Plan(ctx, instanceID, databaseID, stmt)
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	plan := &pluginsdk.QueryPlan{}
	var tables, indexes []string
	for _, n := range nodes {
		if n.DisplayName != "Scan" {
			continue
		}
		scanType, target := n.Metadata["scan_type"], n.Metadata["scan_target"]
		switch {
		case !knownScans[scanType]:
			plan.Incomplete = true
		case scanType == "TableScan" && target != "":
			tables = append(tables, target)
		case scanType == "IndexScan" && target != "":
			indexes = append(indexes, target)
		}
	}
	// The emulator, and any Spanner that answers without a plan, gives nothing to go on.
	if len(nodes) == 0 || (len(nodes) == 1 && nodes[0].DisplayName != "Scan" && len(nodes[0].Metadata) == 0) {
		plan.Incomplete = true
	}
	if len(tables) == 0 && len(indexes) == 0 {
		return plan, nil
	}

	dialect, err := databaseDialect(ctx, b, instanceID, databaseID)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	tableRows, err := (&catalogReader{b: b, instance: instanceID, database: databaseID}).read(ctx, "tables")
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	for _, r := range tableRows {
		known[qualified(schemaOf(dialect, r.str("table_schema")), r.str("table_name"))] = true
	}
	if len(indexes) > 0 {
		indexRows, err := (&catalogReader{b: b, instance: instanceID, database: databaseID}).read(ctx, "indexes")
		if err != nil {
			return nil, fmt.Errorf("planning statement: %w", err)
		}
		owner := map[string]string{}
		for _, r := range indexRows {
			schema := schemaOf(dialect, r.str("table_schema"))
			owner[qualified(schema, r.str("index_name"))] = qualified(schema, r.str("table_name"))
		}
		for _, ix := range indexes {
			if t, ok := owner[ix]; ok {
				tables = append(tables, t)
			} else {
				plan.Incomplete = true
			}
		}
	}
	seen := map[string]bool{}
	for _, t := range tables {
		if seen[t] {
			continue
		}
		seen[t] = true
		if !known[t] {
			plan.Incomplete = true
			continue
		}
		schema, name := "", t
		if i := strings.LastIndex(t, "."); i >= 0 {
			schema, name = t[:i], t[i+1:]
		}
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, config.objectMRN(typeTable, instanceID, databaseID, schema, name))
	}
	return plan, nil
}

// databaseDialect reads a database's dialect from its options.
func databaseDialect(ctx context.Context, b backend, instanceID, databaseID string) (string, error) {
	rows, err := (&catalogReader{b: b, instance: instanceID, database: databaseID}).read(ctx, "database_options")
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.str("option_name") == "database_dialect" && r.str("option_value") == dialectPostgreSQL {
			return dialectPostgreSQL, nil
		}
	}
	return dialectGoogleSQL, nil
}

// stampPattern keeps only characters that cannot end or break out of a SQL comment.
var stampPattern = regexp.MustCompile(`[^A-Za-z0-9@._:+-]`)

// ExecuteQuery runs the statement and streams its rows back in chunks, the first carrying the columns. The statement starts with a comment naming the caller, so Spanner's query statistics show who asked.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	stmt, err := readOnlyStatement(req.Statement)
	if err != nil {
		return err
	}
	config, err := loadConfig(raw)
	if err != nil {
		return err
	}
	instanceID, databaseID, err := config.queryTarget()
	if err != nil {
		return err
	}
	b, err := s.backendFor(ctx, config)
	if err != nil {
		return err
	}
	defer b.Close()

	identity := stampPattern.ReplaceAllString(req.Identity, "_")
	sql := "/* marmot:query identity=" + identity + " */\n" + stmt

	var sent int64
	chunk := pluginsdk.QueryResultChunk{}
	err = b.Stream(ctx, instanceID, databaseID, sql, func(cols []resultColumn) error {
		chunk.Columns = make([]pluginsdk.QueryColumn, len(cols))
		for i, c := range cols {
			chunk.Columns[i] = pluginsdk.QueryColumn{Name: c.Name, Type: c.Type}
		}
		return nil
	}, func(values []any) (bool, error) {
		if req.MaxRows > 0 && sent >= req.MaxRows {
			return false, nil
		}
		chunk.Rows = append(chunk.Rows, values)
		sent++
		if len(chunk.Rows) >= queryChunkRows {
			if err := emit(chunk); err != nil {
				return false, err
			}
			chunk = pluginsdk.QueryResultChunk{}
		}
		return req.MaxRows <= 0 || sent < req.MaxRows, nil
	})
	if err != nil {
		return fmt.Errorf("running query: %w", err)
	}
	// The first chunk is always sent, even empty, so the columns reach the host for a result with no rows.
	if len(chunk.Rows) > 0 || chunk.Columns != nil {
		return emit(chunk)
	}
	return nil
}

// FetchSampleData returns the first rows of a table or view for its preview, from the database the asset is in.
func (s *Source) FetchSampleData(ctx context.Context, raw pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || (a.Type != typeTable && a.Type != typeView) {
		return nil, nil, errors.New("only tables and views can be previewed")
	}
	instanceID, _ := a.Metadata["instance_id"].(string)
	databaseID, _ := a.Metadata["database_id"].(string)
	name, _ := a.Metadata["table_name"].(string)
	schema, _ := a.Metadata["schema"].(string)
	dialect, _ := a.Metadata["dialect"].(string)
	if instanceID == "" || databaseID == "" || name == "" {
		return nil, nil, errors.New("the asset does not say which instance, database and table it is")
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	if !config.wantInstance(instanceID) || !config.wantDatabase(databaseID) {
		return nil, nil, fmt.Errorf("%s/%s is outside the databases this pipeline catalogs", instanceID, databaseID)
	}
	b, err := s.backendFor(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	defer b.Close()

	sql := fmt.Sprintf("/* marmot:preview */ SELECT * FROM %s LIMIT %d", quoteName(dialect, schema, name), previewRows)
	var names []string
	var rows [][]any
	err = b.Stream(ctx, instanceID, databaseID, sql, func(cols []resultColumn) error {
		for _, c := range cols {
			names = append(names, c.Name)
		}
		return nil
	}, func(values []any) (bool, error) {
		rows = append(rows, values)
		return true, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("previewing %s: %w", qualified(schema, name), err)
	}
	return names, rows, nil
}

// quoteName quotes a table name for its dialect: backticks in GoogleSQL, double quotes in PostgreSQL.
func quoteName(dialect, schema, name string) string {
	quote := func(id string) string {
		if dialect == dialectPostgreSQL {
			return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
		}
		return "`" + strings.NewReplacer(`\`, `\\`, "`", "\\`").Replace(id) + "`"
	}
	if schema == "" {
		return quote(name)
	}
	return quote(schema) + "." + quote(name)
}
