package redshift

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsredshift "github.com/aws/aws-sdk-go-v2/service/redshift"
	"github.com/aws/aws-sdk-go-v2/service/redshiftdata"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// maxQueryText bounds the SQL text get_statement returns.
const maxQueryText = 4096

// engine plans and executes the plugin's tools.
type engine struct {
	config *Config
	cl     *clients
	run    *runner
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	cl, err := s.clients(ctx, config)
	if err != nil {
		return nil, err
	}
	r := s.runner(cl.data, config.target())
	// The statement name shows in the Data API's statement list, so a statement a tool ran can be traced to its task run. The SDK has already refused an origin that is not printable ASCII without spaces.
	r.name = statementName + " " + origin
	return &engine{config: config, cl: cl, run: r, origin: origin}, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. Neither the Redshift API nor SQL offers a conditional pause or refresh, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return e.read(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolPauseCluster:
		return e.setClusterState(ctx, req, true)
	case toolResumeCluster:
		return e.setClusterState(ctx, req, false)
	case toolRefreshMV:
		return e.refreshMV(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

type clusterState struct {
	status       string
	availability string
}

func (e *engine) cluster(ctx context.Context, id string) (*clusterState, error) {
	out, err := e.cl.clusters.DescribeClusters(ctx, &awsredshift.DescribeClustersInput{ClusterIdentifier: aws.String(id)})
	if err != nil {
		return nil, err
	}
	if len(out.Clusters) != 1 {
		return nil, fmt.Errorf("cluster %s: %w", id, ErrNotFound)
	}
	c := out.Clusters[0]
	return &clusterState{status: str(c.ClusterStatus), availability: str(c.ClusterAvailabilityStatus)}, nil
}

// setClusterState pauses or resumes a cluster. The refusal for a cluster off the allowed list comes before anything is read.
func (e *engine) setClusterState(ctx context.Context, req pluginsdk.ToolRequest, pause bool) (*prepared, error) {
	id := req.StringParam("cluster_identifier")
	if !e.config.Tools.clusterAllowed(id) {
		return nil, fmt.Errorf("cluster %s is %w: allow it in tools.clusters", id, ErrOutOfScope)
	}
	st, err := e.cluster(ctx, id)
	if err != nil {
		return nil, err
	}
	want, verb, next, inverse := "available", "Pause", "pausing", toolResumeCluster
	if !pause {
		want, verb, next, inverse = "paused", "Resume", "resuming", toolPauseCluster
	}
	if st.status != want {
		return nil, fmt.Errorf("cluster %s is %s, and only a %s cluster can be %sd: %w", id, st.status, want, strings.ToLower(verb), ErrState)
	}
	p := &prepared{
		target:       "cluster/" + id,
		kind:         kindCluster,
		summary:      fmt.Sprintf("%s cluster %s", verb, id),
		before:       map[string]string{"status": st.status},
		after:        map[string]string{"status": next},
		precondition: "status:" + st.status,
	}
	if pause {
		p.warnings = []string{"While the cluster is paused, every connection, query, load and dashboard that reads it fails."}
	} else {
		p.warnings = []string{"Compute billing starts again once the cluster is back."}
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var status string
		if pause {
			out, err := e.cl.clusters.PauseCluster(ctx, &awsredshift.PauseClusterInput{ClusterIdentifier: aws.String(id)})
			if err != nil {
				return nil, nil, err
			}
			if out.Cluster != nil {
				status = str(out.Cluster.ClusterStatus)
			}
		} else {
			out, err := e.cl.clusters.ResumeCluster(ctx, &awsredshift.ResumeClusterInput{ClusterIdentifier: aws.String(id)})
			if err != nil {
				return nil, nil, err
			}
			if out.Cluster != nil {
				status = str(out.Cluster.ClusterStatus)
			}
		}
		if status == "" {
			status = next
		}
		undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"cluster_identifier": id}}
		return map[string]string{"status": status}, undo, nil
	}
	return p, nil
}

// mvState is a materialised view's refresh state from stv_mv_info.
type mvState struct {
	stale       bool
	state       int64
	upToXID     string
	autoRefresh bool
}

const sqlMVState = `/* marmot:mv_state */ SELECT is_stale, state, updated_upto_xid, autorefresh FROM stv_mv_info WHERE db_name = current_database() AND "schema" = :schema AND name = :name`

// mvBroken are the stv_mv_info states of a view that cannot be refreshed until it is recreated, because a base table or column it reads was dropped, renamed or changed.
const mvBroken = 100

func (e *engine) refreshMV(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	database, schema, name := req.StringParam("database"), req.StringParam("schema"), req.StringParam("name")
	if !e.config.Tools.schemaAllowed(database, schema) {
		return nil, fmt.Errorf("schema %s.%s is %w: allow it in tools.schemas", database, schema, ErrOutOfScope)
	}
	res, err := e.run.query(ctx, database, sqlMVState, map[string]string{"schema": schema, "name": name}, 0)
	if err != nil {
		return nil, err
	}
	if len(res.rows) != 1 {
		return nil, fmt.Errorf("materialised view %s.%s.%s: %w", database, schema, name, ErrNotFound)
	}
	r := row(res.rows[0])
	st := mvState{stale: r.bool(0), state: r.int(1), upToXID: r.str(2), autoRefresh: r.bool(3)}
	if st.state > mvBroken {
		return nil, fmt.Errorf("materialised view %s.%s.%s cannot be refreshed until it is recreated, because something it reads was dropped, renamed or changed (state %d): %w", database, schema, name, st.state, ErrState)
	}
	full := database + "." + schema + "." + name
	p := &prepared{
		target:       "materialized_view/" + full,
		kind:         kindMaterializedView,
		summary:      fmt.Sprintf("Refresh materialised view %s", full),
		before:       map[string]any{"stale": st.stale, "updated_upto_xid": st.upToXID},
		after:        map[string]any{"stale": false},
		precondition: fmt.Sprintf("mv:%s:%t", st.upToXID, st.stale),
	}
	if !st.stale {
		p.warnings = append(p.warnings, "The view is not stale, so the refresh changes nothing but spends compute.")
	}
	if st.state == 0 {
		p.warnings = append(p.warnings, "The view cannot be refreshed incrementally, so the refresh recomputes it in full.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		sql := "/* marmot:refresh_materialized_view */ REFRESH MATERIALIZED VIEW " + quoteIdent(schema) + "." + quoteIdent(name)
		id, err := e.run.submit(ctx, database, sql, nil)
		if err != nil {
			return nil, nil, err
		}
		d, err := e.run.wait(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"stale": false, "statement_id": id, "duration_ms": d.Duration / int64(time.Millisecond)}, nil, nil
	}
	return p, nil
}

// read answers a read tool. SQL text, errors, file names and reasons are written by people, programs and the loaded data, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target string
		kind   pluginsdk.TargetKind
		output any
	)
	switch req.Tool {
	case toolGetStatement:
		id := req.StringParam("statement_id")
		d, err := e.cl.data.DescribeStatement(ctx, &redshiftdata.DescribeStatementInput{Id: aws.String(id)})
		if err != nil {
			return nil, err
		}
		out := map[string]any{
			"id":                str(d.Id),
			"status":            string(d.Status),
			"database":          str(d.Database),
			"has_result_set":    aws.ToBool(d.HasResultSet),
			"result_rows":       d.ResultRows,
			"redshift_query_id": d.RedshiftQueryId,
			"duration_ms":       d.Duration / int64(time.Millisecond),
			"query":             capText(stripControl(str(d.QueryString)), maxQueryText),
		}
		if msg := str(d.Error); msg != "" {
			out["error"] = capText(stripControl(msg), maxQueryText)
		}
		if d.CreatedAt != nil {
			out["created_at"] = d.CreatedAt.UTC().Format(time.RFC3339)
		}
		if d.UpdatedAt != nil {
			out["updated_at"] = d.UpdatedAt.UTC().Format(time.RFC3339)
		}
		if c := str(d.ClusterIdentifier); c != "" {
			out["cluster_identifier"] = c
		}
		if w := str(d.WorkgroupName); w != "" {
			out["workgroup_name"] = w
		}
		target, kind, output = "statement/"+id, kindStatement, out
	case toolListLoadErrors:
		database, schema, table := req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultLoadErrorLimit
		}
		tableID, err := e.tableID(ctx, database, schema, table)
		if err != nil {
			return nil, err
		}
		errs, err := loadErrors(ctx, e.run, e.config, database, []int64{tableID}, "", limit)
		if err != nil {
			return nil, err
		}
		list := make([]map[string]any, 0, len(errs))
		for _, le := range errs {
			list = append(list, le.output())
		}
		target, kind = "table/"+database+"."+schema+"."+table, kindTable
		output = map[string]any{"database": database, "schema": schema, "table": table, "errors": list}
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}

const sqlTableID = `/* marmot:table_id */ SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = :schema AND c.relname = :table AND c.relkind = 'r'`

// tableID looks a table's oid up on its own, because Redshift refuses to join the catalog tables on the leader node with the load error log.
func (e *engine) tableID(ctx context.Context, database, schema, table string) (int64, error) {
	res, err := e.run.query(ctx, database, sqlTableID, map[string]string{"schema": schema, "table": table}, 0)
	if err != nil {
		return 0, err
	}
	if len(res.rows) != 1 {
		return 0, fmt.Errorf("table %s.%s.%s: %w", database, schema, table, ErrNotFound)
	}
	return row(res.rows[0]).int(0), nil
}

// loadError is one row of the load error log.
type loadError struct {
	queryID   int64
	startTime string
	tableID   int64
	file      string
	line      int64
	column    string
	code      int64
	reason    string
}

func (le loadError) output() map[string]any {
	return map[string]any{
		"query_id": le.queryID, "start_time": le.startTime, "file": capText(stripControl(le.file), 1024),
		"line": le.line, "column": oneLine(le.column), "error_code": le.code, "reason": capText(stripControl(le.reason), 1024),
	}
}

// loadErrors reads the load error log, newest first: STL_LOAD_ERRORS on a provisioned cluster and SYS_LOAD_ERROR_DETAIL on Serverless, which has no STL tables. It reads the given tables, or every table when none is given, and only rows after since when it is set.
func loadErrors(ctx context.Context, r *runner, config *Config, database string, tableIDs []int64, since string, limit int64) ([]loadError, error) {
	var sql string
	if config.WorkgroupName != "" {
		sql = `/* marmot:load_errors */ SELECT query_id, start_time, table_id, TRIM(file_name), line_number, TRIM(column_name), error_code, TRIM(error_message) FROM sys_load_error_detail WHERE database_name = current_database()`
	} else {
		sql = `/* marmot:load_errors */ SELECT query, starttime, tbl, TRIM(filename), line_number, TRIM(colname), err_code, TRIM(err_reason) FROM stl_load_errors WHERE 1 = 1`
	}
	timeColumn, tableColumn := "starttime", "tbl"
	if config.WorkgroupName != "" {
		timeColumn, tableColumn = "start_time", "table_id"
	}
	if len(tableIDs) > 0 {
		ids := make([]string, len(tableIDs))
		for i, id := range tableIDs {
			ids[i] = strconv.FormatInt(id, 10)
		}
		sql += " AND " + tableColumn + " IN (" + strings.Join(ids, ", ") + ")"
	}
	params := map[string]string{}
	if since != "" {
		sql += " AND " + timeColumn + " > CAST(:since AS TIMESTAMP)"
		params["since"] = since
	}
	sql += " ORDER BY " + timeColumn + " DESC"
	if limit > 0 {
		sql += " LIMIT " + strconv.FormatInt(limit, 10)
	}
	res, err := r.query(ctx, database, sql, params, 0)
	if err != nil {
		return nil, err
	}
	out := make([]loadError, 0, len(res.rows))
	for _, x := range res.rows {
		x := row(x)
		out = append(out, loadError{
			queryID: x.int(0), startTime: x.str(1), tableID: x.int(2), file: x.str(3), line: x.int(4), column: x.str(5), code: x.int(6), reason: x.str(7),
		})
	}
	return out, nil
}

// oneLine collapses a value to one line of printable text.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// stripControl removes control characters other than line breaks and tabs.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// capText cuts s to at most n bytes on a rune boundary.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }
