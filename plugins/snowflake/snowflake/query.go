package snowflake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Data queries run one statement through the SQL API, which takes a single statement per request. Snowflake has no read-only transaction, so a statement must be one SELECT or WITH query, checked on its text with comments and literals removed, and may not call SYSTEM$ functions, some of which change state. The role the source signs in as is the hard boundary: give it read privileges only.

const (
	// queryChunkRows is the most rows one result chunk carries.
	queryChunkRows = 500
	// previewRows is how many rows a table preview shows.
	previewRows = 10
)

var errReadOnly = errors.New("only a single SELECT or WITH query can run through Marmot")

// changeKeywords change something. No query may use one outside literals and quoted names. Snowflake reserves these words, so a plain name never trips it.
var changeKeywords = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true, "create": true, "drop": true, "alter": true, "truncate": true, "grant": true,
	"revoke": true, "call": true, "copy": true, "put": true, "undrop": true, "execute": true,
}

// syntax is Snowflake's. ->> hands the result of one statement to another, so it is refused.
var syntax = sqlSyntax{lineComments: []string{"--", "//"}, names: `"`, texts: `'`, escapes: `'`, dollars: true, refused: []string{"->>"}}

// readOnlyStatement checks that a statement is a single query and returns it without a trailing semicolon.
func readOnlyStatement(sql string) (string, error) {
	words, err := syntax.read(sql)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errReadOnly, err)
	}
	end, single := words.single()
	if !single {
		return "", fmt.Errorf("%w: the text holds more than one statement", errReadOnly)
	}
	if !words.first().is("select", "with") {
		return "", errReadOnly
	}
	if w := words.uses(changeKeywords); w != "" {
		return "", fmt.Errorf("%w: %s is not allowed", errReadOnly, strings.ToUpper(w))
	}
	if slices.ContainsFunc(words, func(w sqlWord) bool { return w.kind != kindText && strings.Contains(w.text, "system$") }) {
		return "", fmt.Errorf("%w: SYSTEM$ functions are not allowed", errReadOnly)
	}
	return strings.TrimSpace(sql[:end]), nil
}

// planOperations are the EXPLAIN operations that read only the objects they name. A plan with any other operation, such as an external function, may read or send data the plan does not show, so it is marked incomplete.
var planOperations = map[string]bool{
	"Result": true, "TableScan": true, "ExternalScan": true, "Filter": true, "Projection": true,
	"Aggregate": true, "GroupingSets": true, "Sort": true, "SortWithLimit": true, "Limit": true, "TopK": true,
	"InnerJoin": true, "LeftOuterJoin": true, "RightOuterJoin": true, "FullOuterJoin": true, "CartesianJoin": true,
	"LeftSemiJoin": true, "LeftAntiJoin": true, "JoinFilter": true, "UnionAll": true, "Union": true,
	"WithClause": true, "WithReference": true, "WindowFunction": true, "Flatten": true, "ValuesClause": true,
	"Generator": true, "Pivot": true, "Unpivot": true,
}

type explainPlan struct {
	GlobalStats struct {
		// BytesAssigned is the size of the partitions that are left after pruning by the statement alone. Snowflake calls it an upper bound, as it may leave out more once the statement runs.
		BytesAssigned int64 `json:"bytesAssigned"`
	} `json:"GlobalStats"`
	Operations [][]struct {
		Operation string   `json:"operation"`
		Objects   []string `json:"objects"`
	} `json:"Operations"`
}

// PlanQuery asks Snowflake what a statement reads with EXPLAIN USING JSON, which compiles it without running it, and maps each object to the MRN discovery gives it.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	stmt, err := readOnlyStatement(req.Statement)
	if err != nil {
		return nil, err
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return nil, err
	}
	res, err := c.exec(ctx, statement{SQL: "/* marmot:explain */ EXPLAIN USING JSON " + stmt})
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	if len(res.Rows) == 0 || len(res.Rows[0]) == 0 || res.Rows[0][0] == nil {
		return nil, errors.New("planning statement: EXPLAIN returned no plan")
	}
	var explained explainPlan
	if err := json.Unmarshal([]byte(*res.Rows[0][0]), &explained); err != nil {
		return nil, fmt.Errorf("planning statement: reading the plan: %w", err)
	}

	plan := &pluginsdk.QueryPlan{EstimatedBytes: explained.GlobalStats.BytesAssigned}
	seen := map[string]bool{}
	for _, step := range explained.Operations {
		for _, op := range step {
			if !planOperations[op.Operation] {
				plan.Incomplete = true
			}
			for _, object := range op.Objects {
				if seen[object] {
					continue
				}
				seen[object] = true
				parts := splitName(object)
				if len(parts) != 3 {
					plan.Incomplete = true
					continue
				}
				assetType, err := objectType(ctx, c, parts[0], parts[1], parts[2])
				if err != nil {
					return nil, err
				}
				plan.ReferencedMRNs = append(plan.ReferencedMRNs, config.assetMRN(assetType, parts...))
			}
		}
	}
	return plan, nil
}

// objectType returns the asset type discovery gives an object: View for views and materialised views, Table for everything else.
func objectType(ctx context.Context, c *client, db, schema, name string) (string, error) {
	res, err := c.exec(ctx, statement{
		SQL:      "/* marmot:object_type */ SELECT TABLE_TYPE FROM " + quote(db) + ".INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?",
		Bindings: []binding{text(schema), text(name)},
	})
	if err != nil {
		return "", fmt.Errorf("planning statement: looking up %s.%s.%s: %w", db, schema, name, err)
	}
	if len(res.Rows) > 0 && len(res.Rows[0]) > 0 && res.Rows[0][0] != nil {
		switch strings.ToUpper(*res.Rows[0][0]) {
		case "VIEW", "MATERIALIZED VIEW":
			return typeView, nil
		}
		return typeTable, nil
	}
	// Not in TABLES: discovery also reads views from VIEWS, so look there before calling it a table.
	res, err = c.exec(ctx, statement{
		SQL:      "/* marmot:object_view */ SELECT TABLE_NAME FROM " + quote(db) + ".INFORMATION_SCHEMA.VIEWS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?",
		Bindings: []binding{text(schema), text(name)},
	})
	if err != nil {
		return "", fmt.Errorf("planning statement: looking up %s.%s.%s: %w", db, schema, name, err)
	}
	if len(res.Rows) > 0 {
		return typeView, nil
	}
	return typeTable, nil
}

// stampPattern keeps only characters that cannot end or break out of a SQL comment.
var stampPattern = regexp.MustCompile(`[^A-Za-z0-9@._:+-]`)

// ExecuteQuery runs the statement and streams its rows back in chunks, the first carrying the columns. The statement starts with a comment naming the caller, so Snowflake's query history shows who asked.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	stmt, err := readOnlyStatement(req.Statement)
	if err != nil {
		return err
	}
	config, err := loadConfig(raw)
	if err != nil {
		return err
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return err
	}
	identity := stampPattern.ReplaceAllString(req.Identity, "_")
	sql := "/* marmot:query identity=" + identity + " */\n" + stmt

	var sent int64
	first := true
	err = c.run(ctx, statement{SQL: sql}, func(cols []column, rows [][]*string) (bool, error) {
		chunk := pluginsdk.QueryResultChunk{}
		if first {
			first = false
			chunk.Columns = make([]pluginsdk.QueryColumn, len(cols))
			for i, col := range cols {
				chunk.Columns[i] = pluginsdk.QueryColumn{Name: col.Name, Type: strings.ToUpper(col.Type)}
			}
		}
		for _, r := range rows {
			if req.MaxRows > 0 && sent >= req.MaxRows {
				break
			}
			values := make([]any, len(cols))
			for i := range cols {
				if i < len(r) {
					values[i] = convert(cols[i], r[i])
				}
			}
			chunk.Rows = append(chunk.Rows, values)
			sent++
			if len(chunk.Rows) >= queryChunkRows {
				if err := emit(chunk); err != nil {
					return false, err
				}
				chunk = pluginsdk.QueryResultChunk{}
			}
		}
		// The first chunk is always sent, even empty, so the columns reach the host for a result with no rows.
		if len(chunk.Rows) > 0 || chunk.Columns != nil {
			if err := emit(chunk); err != nil {
				return false, err
			}
		}
		return req.MaxRows <= 0 || sent < req.MaxRows, nil
	})
	return err
}

// FetchSampleData returns the first rows of a table or view for its preview.
func (s *Source) FetchSampleData(ctx context.Context, raw pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || (a.Type != typeTable && a.Type != typeView) {
		return nil, nil, errors.New("only tables and views can be previewed")
	}
	db, _ := a.Metadata["database"].(string)
	schema, _ := a.Metadata["schema"].(string)
	name, _ := a.Metadata["table_name"].(string)
	if db == "" || schema == "" || name == "" {
		return nil, nil, errors.New("the asset does not say which database, schema and table it is")
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	res, err := c.exec(ctx, statement{SQL: fmt.Sprintf("/* marmot:preview */ SELECT * FROM %s LIMIT %d", qualified(db, schema, name), previewRows)})
	if err != nil {
		return nil, nil, fmt.Errorf("previewing %s.%s.%s: %w", db, schema, name, err)
	}
	names := make([]string, len(res.Columns))
	for i, col := range res.Columns {
		names[i] = col.Name
	}
	rows := make([][]any, 0, len(res.Rows))
	for _, r := range res.Rows {
		values := make([]any, len(res.Columns))
		for i, col := range res.Columns {
			if i < len(r) {
				values[i] = convert(col, r[i])
			}
		}
		rows = append(rows, values)
	}
	return names, rows, nil
}
