package duckdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// safeTableFunctions are table functions DuckDB can run entirely from their own arguments, generating rows rather than reading them from anywhere. Any other can read data that the statement does not name.
var safeTableFunctions = map[string]bool{
	"range": true, "generate_series": true, "unnest": true, "repeat_row": true,
}

// outsideFunction matches the table functions that read files or other systems. The connection refuses them too, but only when the statement runs.
var outsideFunction = regexp.MustCompile(`(?i)^(read_|sniff_|parquet_|glob$)|_scan(_auto)?$`)

var (
	// runsText are the functions that work on a statement given to them as text. The plan of one has the tables' names, columns and, once optimised, some of their values.
	runsText = map[string]bool{"json_serialize_plan": true}
	// readsCatalog are the functions other than table functions that read a definition, a sequence, an index or the file itself, which the statement does not name. TestFunctionsOfDuckDB holds the list of all functions these were chosen from.
	readsCatalog = map[string]bool{
		"pg_get_viewdef": true, "pg_get_constraintdef": true, "format_type": true, "get_block_size": true,
		"currval": true, "nextval": true, "setval": true, "index_key": true,
	}
)

// tableRef is a schema-qualified table or view name, in the same shape discovery addresses one by.
type tableRef struct {
	schema, table string
}

// tableReader finds the tables a statement reads from its syntax alone. DuckDB parses the statement and runs no part of it, while its EXPLAIN leaves out a table it can answer for from statistics, and already reads the values of a PIVOT.
type tableReader struct {
	db *sql.DB
	// database is what DuckDB calls the file, which a name can begin with.
	database string
	// views holds each view's definition, and an empty one for a table.
	views  map[tableRef]string
	macros map[string]bool
	// builtin are the views DuckDB itself has and finds without their schema.
	builtin map[string]bool
	found   []tableRef
	opened  map[tableRef]bool
	// unsure is set when the tables found may not be all.
	unsure bool
}

func readTables(ctx context.Context, db *sql.DB, statement string) (*tableReader, error) {
	r := &tableReader{db: db, views: map[tableRef]string{}, macros: map[string]bool{}, builtin: map[string]bool{}, opened: map[tableRef]bool{}}
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&r.database); err != nil {
		return nil, fmt.Errorf("reading the database's name: %w", err)
	}
	err := r.each(ctx, "SELECT schema_name, table_name, '' FROM duckdb_tables() WHERE NOT internal AND NOT temporary UNION ALL SELECT schema_name, view_name, sql FROM duckdb_views() WHERE NOT internal AND NOT temporary", func(row [3]string) {
		r.views[tableRef{row[0], row[1]}] = row[2]
	})
	if err != nil {
		return nil, err
	}
	err = r.each(ctx, "SELECT DISTINCT function_name, '', '' FROM duckdb_functions() WHERE NOT internal", func(row [3]string) {
		r.macros[strings.ToLower(row[0])] = true
	})
	if err != nil {
		return nil, err
	}
	err = r.each(ctx, "SELECT DISTINCT view_name, '', '' FROM duckdb_views() WHERE internal AND schema_name IN ('main', 'pg_catalog')", func(row [3]string) {
		r.builtin[strings.ToLower(row[0])] = true
	})
	if err != nil {
		return nil, err
	}
	return r, r.read(ctx, statement, "")
}

func (r *tableReader) each(ctx context.Context, query string, take func(row [3]string)) error {
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("listing tables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row [3]string
		if err := rows.Scan(&row[0], &row[1], &row[2]); err != nil {
			return fmt.Errorf("listing tables: %w", err)
		}
		take(row)
	}
	return rows.Err()
}

// read reads one statement, or the definition of a view in schema.
func (r *tableReader) read(ctx context.Context, statement, schema string) error {
	var text string
	if err := r.db.QueryRowContext(ctx, "SELECT CAST(json_serialize_sql(CAST(? AS VARCHAR)) AS VARCHAR)", statement).Scan(&text); err != nil {
		return fmt.Errorf("planning statement: %w", err)
	}
	var parsed struct {
		Error      bool   `json:"error"`
		Type       string `json:"error_type"`
		Message    string `json:"error_message"`
		Statements []any  `json:"statements"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return fmt.Errorf("parsing plan: %w", err)
	}
	if parsed.Error && parsed.Type == "parser" {
		return errors.New("planning statement: " + parsed.Message)
	}
	if parsed.Error || len(parsed.Statements) != 1 {
		// DuckDB turns a PIVOT without its values into several statements, of which it shows none
		r.unsure = true
		return nil
	}
	given := map[string]bool{}
	names(parsed.Statements, given)
	return r.walk(ctx, parsed.Statements, schema, given)
}

// names collects the names that WITH gives to queries, wherever they hold.
func names(v any, given map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		if ctes, ok := v["cte_map"].(map[string]any); ok {
			list, _ := ctes["map"].([]any)
			for _, entry := range list {
				if e, ok := entry.(map[string]any); ok {
					name, _ := e["key"].(string)
					given[strings.ToLower(name)] = true
				}
			}
		}
		for _, child := range v {
			names(child, given)
		}
	case []any:
		for _, child := range v {
			names(child, given)
		}
	}
}

var (
	// knownNodes are the kinds of query, and knownTables what can stand in a FROM.
	knownNodes  = []string{"SELECT_NODE", "SET_OPERATION_NODE", "RECURSIVE_CTE_NODE", "CTE_NODE"}
	knownTables = []string{"BASE_TABLE", "SUBQUERY", "JOIN", "TABLE_FUNCTION", "EMPTY", "EMPTY_FROM", "EXPRESSION_LIST", "PIVOT"}
	// knownExpressions are the classes of what is worked out, which read nothing but by a subquery or a function in them, and knownParts what else has a type.
	knownExpressions = []string{"CONSTANT", "COLUMN_REF", "FUNCTION", "OPERATOR", "COMPARISON", "CONJUNCTION", "CASE", "CAST", "SUBQUERY", "STAR", "WINDOW", "LAMBDA", "LAMBDA_REF", "BETWEEN", "COLLATE", "TYPE", "POSITIONAL_REFERENCE"}
	knownParts       = regexp.MustCompile(`^(?:|(?:LIMIT|LIMIT_PERCENT|ORDER|DISTINCT)_MODIFIER|ORDER_DEFAULT|ASCENDING|DESCENDING|\w+_TYPE_INFO)$`)
)

func (r *tableReader) walk(ctx context.Context, v any, schema string, given map[string]bool) error {
	switch v := v.(type) {
	case []any:
		for _, child := range v {
			if err := r.walk(ctx, child, schema, given); err != nil {
				return err
			}
		}
	case map[string]any:
		kind, _ := v["type"].(string)
		_, query := v["cte_map"]
		_, table := v["sample"]
		class, expression := v["class"].(string)
		switch {
		case query:
			r.unsure = r.unsure || !slices.Contains(knownNodes, kind)
		case table:
			r.unsure = r.unsure || !slices.Contains(knownTables, kind)
		case expression:
			r.unsure = r.unsure || !slices.Contains(knownExpressions, class)
		default:
			r.unsure = r.unsure || !knownParts.MatchString(kind)
		}
		if name, ok := v["function_name"].(string); ok {
			name = strings.ToLower(name)
			if runsText[name] {
				return fmt.Errorf("planning statement: %s reads what a text says, which Marmot does not allow", name)
			}
			// A macro can hold a query of its own
			r.unsure = r.unsure || r.macros[name] || readsCatalog[name]
		}
		switch kind {
		case "BASE_TABLE":
			if err := r.table(ctx, v, schema, given); err != nil {
				return err
			}
		case "TABLE_FUNCTION":
			call, _ := v["function"].(map[string]any)
			name, _ := call["function_name"].(string)
			if outsideFunction.MatchString(name) {
				return fmt.Errorf("planning statement: %s reads from outside the database file, which Marmot does not allow", name)
			}
			r.unsure = r.unsure || !safeTableFunctions[strings.ToLower(name)]
		}
		for _, child := range v {
			if err := r.walk(ctx, child, schema, given); err != nil {
				return err
			}
		}
	}
	return nil
}

// table looks up a table by its name as written. The name of a query and of a table can be the same, and then the table counts as read.
func (r *tableReader) table(ctx context.Context, v map[string]any, viewSchema string, given map[string]bool) error {
	part := func(key string) string { s, _ := v[key].(string); return s }
	catalog, schema, name := part("catalog_name"), part("schema_name"), part("table_name")
	var schemas []string
	switch {
	case catalog != "" && !strings.EqualFold(catalog, r.database):
		r.unsure = true
		return nil
	case catalog != "" || schema != "" && !strings.EqualFold(schema, r.database):
		schemas = []string{schema}
	case schema != "":
		// It names the database or a schema that has its name
		schemas = []string{schema, "main"}
	default:
		schemas = []string{"main"}
		if viewSchema != "" && !strings.EqualFold(viewSchema, "main") {
			schemas = append(schemas, viewSchema)
		}
	}
	var refs []tableRef
	for ref := range r.views {
		if strings.EqualFold(ref.table, name) && slices.ContainsFunc(schemas, func(s string) bool { return strings.EqualFold(s, ref.schema) }) {
			refs = append(refs, ref)
		}
	}
	if len(refs) != 1 {
		r.unsure = r.unsure || len(refs) > 1 || schema != "" || !given[strings.ToLower(name)] || r.builtin[strings.ToLower(name)]
		return nil
	}
	ref := refs[0]
	if r.opened[ref] {
		return nil
	}
	r.opened[ref] = true
	definition := r.views[ref]
	if definition == "" {
		r.found = append(r.found, ref)
		return nil
	}
	query := viewQuery.FindStringSubmatch(definition)
	if query == nil {
		r.unsure = true
		return nil
	}
	return r.read(ctx, query[1], ref.schema)
}

// viewQuery finds the query in the statement that makes a view.
var viewQuery = regexp.MustCompile(`(?is)^\s*CREATE\s+VIEW\s+(?:(?:"(?:[^"]|"")*"|[^\s."(]+)\.?)+\s*(?:\((?:"(?:[^"]|"")*"|[^")])*\))?\s*AS\s+(.*?);?\s*$`)
