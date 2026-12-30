package dremio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Data queries run one statement as a Dremio job through the SQL API. Dremio has no read-only session, so a statement must be one SELECT or WITH query, checked on its text with comments and literals removed, and may not call EXTERNAL_QUERY, which passes text to the source to run. The user the source signs in as is the hard boundary: give it read privileges only.

// previewRows is how many rows a dataset preview shows.
const previewRows = 10

var errReadOnly = errors.New("only a single SELECT or WITH query can run through Marmot")

// changeKeywords change something. No query may use one outside literals and quoted names. Dremio reserves these words, so an unquoted name never trips it.
var changeKeywords = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true, "upsert": true, "create": true, "drop": true, "alter": true, "truncate": true,
	"grant": true, "revoke": true, "copy": true, "optimize": true, "vacuum": true, "rollback": true, "refresh": true, "call": true, "execute": true,
}

// syntax is Dremio's. Its documentation does not say whether // begins a comment, so that is refused outside a string.
var syntax = sqlSyntax{lineComments: []string{"--"}, names: `"`, texts: `'`, refused: []string{"//"}}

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
	// EXTERNAL_QUERY sends its text to the source to run as it is
	if slices.ContainsFunc(words, func(w sqlWord) bool {
		return w.kind != kindText && w.can(func(name string) bool { return name == "external_query" })
	}) {
		return "", fmt.Errorf("%w: EXTERNAL_QUERY is not allowed", errReadOnly)
	}
	return strings.TrimSpace(sql[:end]), nil
}

// stampPattern keeps only characters that cannot end or break out of a SQL comment.
var stampPattern = regexp.MustCompile(`[^A-Za-z0-9@._:+-]`)

var jobIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

func (c *Config) queryTimeout() time.Duration {
	return time.Duration(c.QueryTimeout) * time.Second
}

// jobsTable is the system table of recent jobs: sys.jobs_recent on Dremio Software, sys.project.jobs_recent on Dremio Cloud.
func (c *client) jobsTable() string {
	if c.cloud() {
		return "sys.project.jobs_recent"
	}
	return "sys.jobs_recent"
}

// queriedDatasets reads which datasets a job read from the recent jobs table, which Dremio fills as the job is planned. It looks a few times, as the row can trail the job by a moment.
func (c *client) queriedDatasets(ctx context.Context, jobID string, timeout time.Duration) ([][]string, error) {
	if !jobIDPattern.MatchString(jobID) {
		return nil, fmt.Errorf("%q is not a Dremio job ID", jobID)
	}
	sql := "/* marmot:queried_datasets */ SELECT queried_datasets FROM " + c.jobsTable() + " WHERE job_id = '" + jobID + "'"
	for attempt := 0; ; attempt++ {
		res, err := c.rows(ctx, sql, timeout, 1)
		if err != nil {
			return nil, err
		}
		if len(res.Rows) > 0 {
			raw, _ := res.Rows[0]["queried_datasets"].(string)
			paths, ok := splitDatasetList(raw)
			if !ok {
				return nil, fmt.Errorf("cannot read the datasets job %s read from %q", jobID, raw)
			}
			return paths, nil
		}
		if attempt == 4 {
			return nil, fmt.Errorf("job %s is not in %s", jobID, c.jobsTable())
		}
		if err := c.sleep(ctx, 200*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

// systemRoots are Dremio's own schemas, which no pipeline catalogues.
var systemRoots = map[string]bool{"sys": true, "INFORMATION_SCHEMA": true, "information_schema": true}

// PlanQuery asks Dremio what a statement reads by planning it with EXPLAIN PLAN FOR, which reads no data, and then reading the datasets that planning job touched, views as named rather than expanded. Each maps to the MRN discovery gives it.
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
	id, err := c.submit(ctx, "/* marmot:explain */ EXPLAIN PLAN FOR "+stmt, nil)
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	if _, err := c.wait(ctx, id, config.queryTimeout()); err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	paths, err := c.queriedDatasets(ctx, id, config.queryTimeout())
	if err != nil {
		return nil, fmt.Errorf("planning statement: %w", err)
	}
	plan := &pluginsdk.QueryPlan{}
	for _, p := range paths {
		if len(p) < 2 || systemRoots[p[0]] {
			plan.Incomplete = true
			continue
		}
		e, err := c.entityByPath(ctx, p)
		if err != nil {
			return nil, fmt.Errorf("planning statement: looking up %s: %w", dottedPath(p), err)
		}
		assetType := typeTable
		if e.Type == "VIRTUAL_DATASET" {
			assetType = typeView
		}
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, config.assetMRN(assetType, p...))
	}
	return plan, nil
}

// ExecuteQuery runs the statement and streams its rows back in chunks, the first carrying the columns. The statement starts with a comment naming the caller, so Dremio's job history shows who asked.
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
	id, err := c.submit(ctx, "/* marmot:query identity="+identity+" */\n"+stmt, nil)
	if err != nil {
		return err
	}
	if _, err := c.wait(ctx, id, config.queryTimeout()); err != nil {
		return err
	}
	var sent int64
	first := true
	for {
		limit := int64(resultsPage)
		if req.MaxRows > 0 {
			limit = min(limit, req.MaxRows-sent)
		}
		page, err := c.results(ctx, id, sent, limit)
		if err != nil {
			return err
		}
		chunk := pluginsdk.QueryResultChunk{}
		if first {
			first = false
			chunk.Columns = make([]pluginsdk.QueryColumn, len(page.Schema))
			for i, col := range page.Schema {
				chunk.Columns[i] = pluginsdk.QueryColumn{Name: col.Name, Type: col.Type.String()}
			}
		}
		for _, r := range page.Rows {
			chunk.Rows = append(chunk.Rows, rowValues(page.Schema, r))
		}
		sent += int64(len(page.Rows))
		// The first chunk is always sent, even empty, so the columns reach the host for a result with no rows.
		if err := emit(chunk); err != nil {
			return err
		}
		if len(page.Rows) == 0 || sent >= page.RowCount || (req.MaxRows > 0 && sent >= req.MaxRows) {
			return nil
		}
	}
}

// rowValues orders a result row by the result's columns and converts numbers by column type.
func rowValues(schema []resultColumn, row map[string]any) []any {
	values := make([]any, len(schema))
	for i, col := range schema {
		values[i] = convert(col.Type.Name, row[col.Name])
	}
	return values
}

func convert(typeName string, v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	switch typeName {
	case "INTEGER", "BIGINT", "SMALLINT", "TINYINT":
		if i, err := n.Int64(); err == nil {
			return i
		}
	case "DECIMAL":
		// Kept as written, so no precision is lost to a float.
		return n.String()
	}
	if f, err := n.Float64(); err == nil {
		return f
	}
	return n.String()
}

// FetchSampleData returns the first rows of a table or view for its preview.
func (s *Source) FetchSampleData(ctx context.Context, raw pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || (a.Type != typeTable && a.Type != typeView) {
		return nil, nil, errors.New("only tables and views can be previewed")
	}
	path, ok := splitQualified(a.Metadata["qualified_name"])
	if !ok {
		return nil, nil, errors.New("the asset does not say which dataset it is")
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	res, err := c.rows(ctx, fmt.Sprintf("/* marmot:preview */ SELECT * FROM %s LIMIT %d", qualifiedName(path), previewRows), config.queryTimeout(), previewRows)
	if err != nil {
		return nil, nil, fmt.Errorf("previewing %s: %w", dottedPath(path), err)
	}
	names := make([]string, len(res.Schema))
	for i, col := range res.Schema {
		names[i] = col.Name
	}
	rows := make([][]any, 0, len(res.Rows))
	for _, r := range res.Rows {
		rows = append(rows, rowValues(res.Schema, r))
	}
	return names, rows, nil
}

// splitQualified reads a qualified_name metadata value back into its levels. Every level is quoted again when the statement is written, so nothing in the value can leave its name.
func splitQualified(v any) ([]string, bool) {
	s, _ := v.(string)
	if s == "" {
		return nil, false
	}
	path, ok := splitDotted(s)
	return path, ok && len(path) >= 2
}
