package snowflake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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

var (
	leadingKeyword = regexp.MustCompile(`(?i)^[\s(]*(SELECT|WITH)\b`)
	systemFunction = regexp.MustCompile(`(?i)\bSYSTEM\$`)
	// changeKeyword finds a statement keyword that changes something, outside literals and quoted names. Snowflake reserves these words, so a plain name never trips it.
	changeKeyword = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|MERGE|CREATE|DROP|ALTER|TRUNCATE|GRANT|REVOKE|CALL|COPY|PUT|UNDROP|EXECUTE)\b`)
)

// readOnlyStatement checks that a statement is a single query and returns it without a trailing semicolon.
func readOnlyStatement(sql string) (string, error) {
	code, err := codeOf(sql)
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimRight(code, " \t\r\n")
	cut := len(trimmed)
	if strings.HasSuffix(trimmed, ";") {
		trimmed = strings.TrimRight(strings.TrimSuffix(trimmed, ";"), " \t\r\n")
		cut = len(trimmed)
	}
	if strings.Contains(trimmed, ";") {
		return "", fmt.Errorf("%w: the text holds more than one statement", errReadOnly)
	}
	if !leadingKeyword.MatchString(trimmed) {
		return "", errReadOnly
	}
	if m := changeKeyword.FindString(trimmed); m != "" {
		return "", fmt.Errorf("%w: %s is not allowed", errReadOnly, strings.ToUpper(m))
	}
	if systemFunction.MatchString(trimmed) {
		return "", fmt.Errorf("%w: SYSTEM$ functions are not allowed", errReadOnly)
	}
	// code is the same length as sql, so the cut point carries over.
	return strings.TrimSpace(sql[:cut]), nil
}

// loneReturn finds a carriage return that is not part of a line's end. Engines differ in whether one ends a comment, so a comment that has one cannot be read for certain.
var loneReturn = regexp.MustCompile(`\r[^\n]`)

// codeOf returns a statement with its comments, string literals and quoted identifiers overwritten, byte for byte the same length, so what is left is only SQL keywords, names and punctuation.
func codeOf(sql string) (string, error) {
	out := []byte(sql)
	// fill overwrites a span, keeping line breaks: comments become spaces, and literals and quoted names a run of one word character, so they stay one token that matches no keyword.
	fill := func(from, to int, with byte) {
		for i := from; i < to && i < len(out); i++ {
			if out[i] != '\n' {
				out[i] = with
			}
		}
	}
	blank := func(from, to int) { fill(from, to, ' ') }
	for i := 0; i < len(sql); {
		switch {
		case strings.HasPrefix(sql[i:], "--"), strings.HasPrefix(sql[i:], "//"):
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				end = len(sql) - i
			}
			if loneReturn.MatchString(sql[i:min(i+end+1, len(sql))]) {
				return "", fmt.Errorf("%w: a comment holds a carriage return", errReadOnly)
			}
			blank(i, i+end)
			i += end
		case strings.HasPrefix(sql[i:], "/*"):
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				return "", fmt.Errorf("%w: a comment is not closed", errReadOnly)
			}
			blank(i, i+end+4)
			i += end + 4
		case strings.HasPrefix(sql[i:], "$$"):
			end := strings.Index(sql[i+2:], "$$")
			if end < 0 {
				return "", fmt.Errorf("%w: a $$ string is not closed", errReadOnly)
			}
			fill(i, i+end+4, '0')
			i += end + 4
		case sql[i] == '\'':
			j := i + 1
			for ; j < len(sql); j++ {
				if sql[j] == '\\' {
					j++
					continue
				}
				if sql[j] == '\'' {
					if j+1 < len(sql) && sql[j+1] == '\'' {
						j++
						continue
					}
					break
				}
			}
			if j >= len(sql) {
				return "", fmt.Errorf("%w: a string is not closed", errReadOnly)
			}
			fill(i, j+1, '0')
			i = j + 1
		case sql[i] == '"':
			j := i + 1
			for ; j < len(sql); j++ {
				if sql[j] == '"' {
					if j+1 < len(sql) && sql[j+1] == '"' {
						j++
						continue
					}
					break
				}
			}
			if j >= len(sql) {
				return "", fmt.Errorf("%w: a quoted name is not closed", errReadOnly)
			}
			fill(i, j+1, 'x')
			i = j + 1
		default:
			i++
		}
	}
	return string(out), nil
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

	plan := &pluginsdk.QueryPlan{}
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
