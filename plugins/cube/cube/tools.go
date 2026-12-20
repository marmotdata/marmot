package cube

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Target kinds, for policy to scope tools by what they touch.
const (
	kindCube           pluginsdk.TargetKind = "cube/cube"
	kindPreAggregation pluginsdk.TargetKind = "cube/preaggregation"
)

// Tool names.
const (
	toolQuery            = "run_semantic_query"
	toolGeneratedSQL     = "get_generated_sql"
	toolBuildPreAgg      = "build_pre_aggregation"
	defaultQueryLimit    = 50
	maxQueryLimit        = 500
	maxMembersPerList    = 20
	buildStatusWait      = 20 * time.Second
	buildStatusPollPause = 2 * time.Second
	// outputBudget keeps a read's answer under the SDK's cap with room for the envelope.
	outputBudget = pluginsdk.MaxReadOutputBytes - 16<<10
)

// buildPollPause is how long execute waits between reads of a build job's state. Tests shorten it.
var buildPollPause = buildStatusPollPause

const (
	memberPattern     = `[A-Za-z_][A-Za-z0-9_]*\.[A-Za-z_][A-Za-z0-9_]*`
	memberListPattern = memberPattern + `(\s*,\s*` + memberPattern + `)*`
	datePattern       = `[0-9]{4}-[0-9]{2}-[0-9]{2}`
)

var granularities = []string{"second", "minute", "hour", "day", "week", "month", "quarter", "year"}

var filterOperators = []string{"equals", "notEquals", "contains", "notContains", "startsWith", "endsWith", "gt", "gte", "lt", "lte", "set", "notSet"}

// queryParams are the parameters of a semantic query: lists of member names as comma-separated strings, since tool parameters are scalars, each checked against the data model before Cube sees the query.
func queryParams(withLimit bool) []pluginsdk.ToolParam {
	params := []pluginsdk.ToolParam{
		{Name: "measures", Description: "Measures to return, as cube.member names separated by commas, such as orders.count", Type: pluginsdk.ParamString, MaxLength: 1024, Pattern: memberListPattern},
		{Name: "dimensions", Description: "Dimensions to group by, as cube.member names separated by commas, such as orders.status", Type: pluginsdk.ParamString, MaxLength: 1024, Pattern: memberListPattern},
		{Name: "segments", Description: "Segments to apply, as cube.segment names separated by commas", Type: pluginsdk.ParamString, MaxLength: 1024, Pattern: memberListPattern},
		{Name: "time_dimension", Description: "A time dimension to group or limit by, such as orders.created_at", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: memberPattern},
		{Name: "granularity", Description: "Granularity to group the time dimension by. Leave out to only limit by the date range", Type: pluginsdk.ParamEnum, Enum: granularities},
		{Name: "date_from", Description: "First day of the time dimension's range, as YYYY-MM-DD", Type: pluginsdk.ParamString, MaxLength: 10, Pattern: datePattern},
		{Name: "date_to", Description: "Last day of the time dimension's range, as YYYY-MM-DD", Type: pluginsdk.ParamString, MaxLength: 10, Pattern: datePattern},
		{Name: "filter_member", Description: "A measure or dimension to filter on", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: memberPattern},
		{Name: "filter_operator", Description: "How to compare the filter member with the filter value", Type: pluginsdk.ParamEnum, Enum: filterOperators},
		{Name: "filter_value", Description: "Value to compare the filter member with. Not used by set and notSet", Type: pluginsdk.ParamString, MaxLength: 255},
		{Name: "order_by", Description: "A member of the query to sort by", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: memberPattern},
		{Name: "order", Description: "Sort direction, asc or desc. Defaults to asc", Type: pluginsdk.ParamEnum, Enum: []string{"asc", "desc"}},
	}
	if withLimit {
		params = append(params, pluginsdk.ToolParam{Name: "limit", Description: "Most rows to return. Defaults to 50", Type: pluginsdk.ParamInt, Min: 1, Max: maxQueryLimit})
	}
	return params
}

// ToolSpecs is the plugin's tool manifest. The reads run a semantic query and show the SQL Cube generates for one; the one write builds an existing pre-aggregation now, and only when the config allows it.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolQuery, Version: 1,
			Title:         "Run a semantic query",
			Description:   "Runs a query of measures and dimensions from the data model through Cube and returns its rows as JSON, at most the row limit given. Member names are checked against the data model first.",
			Targets:       []pluginsdk.TargetKind{kindCube},
			Params:        queryParams(true),
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolGeneratedSQL, Version: 1,
			Title:         "Show a query's generated SQL",
			Description:   "Returns the SQL Cube would run for a query of measures and dimensions, and the pre-aggregations it would use, without running it.",
			Targets:       []pluginsdk.TargetKind{kindCube},
			Params:        queryParams(false),
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolBuildPreAgg, Version: 1,
			Title:       "Build a pre-aggregation now",
			Description: "Asks Cube to build one pre-aggregation now, as its refresh schedule would, which queries the warehouse, and reports the build job's state. Refused unless the pipeline allows pre-aggregation builds, and when the pre-aggregation's definition changed since the plan.",
			Targets:     []pluginsdk.TargetKind{kindPreAggregation},
			Params: []pluginsdk.ToolParam{
				{Name: "pre_aggregation", Description: "The pre-aggregation as cube.name, such as orders.daily_by_status", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: memberPattern},
				{Name: "timezone", Description: "Time zone to build it for, as an IANA name. Defaults to UTC", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: `[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+)*`},
			},
			// A build replaces the pre-aggregation's table with a fresh one from the same definition, which Cube's own refresh does on schedule anyway.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// errRefused is a tool that cannot run as asked, such as a member the data model does not have.
var errRefused = errors.New("refused")

// errStale is returned when the target has moved on since its tool was planned.
var errStale = errors.New("the pre-aggregation has changed since the tool was planned; plan it again")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

func (s *Source) toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*Config, *client, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.client(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	c.requestID = requestID(req.Origin)
	return config, c, nil
}

// requestID ties Cube's log lines for a call to the task run that made it.
func requestID(origin string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	id := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == ':' || r == '_' {
			return r
		}
		return '-'
	}, origin)
	if id == "" {
		id = "marmot"
	}
	return id + "-" + hex.EncodeToString(b)
}

// PlanTool previews the pre-aggregation build. Reads have no plan.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if req.Tool != toolBuildPreAgg {
		return nil, status.Errorf(codes.InvalidArgument, "%s only reads, so it has no plan", req.Tool)
	}
	config, c, err := s.toolClient(ctx, rawConfig, req)
	if err != nil {
		return nil, err
	}
	p, err := planBuild(ctx, config, c, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or the build against the definition its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, c, err := s.toolClient(ctx, rawConfig, req)
	if err != nil {
		return nil, err
	}
	var result *pluginsdk.ToolResult
	switch req.Tool {
	case toolQuery:
		result, err = runQuery(ctx, c, req)
	case toolGeneratedSQL:
		result, err = generatedSQL(ctx, c, req)
	case toolBuildPreAgg:
		var p *buildPlan
		p, err = planBuild(ctx, config, c, req)
		if err == nil {
			if p.Precondition != req.Precondition {
				err = errStale
			} else {
				result, err = p.apply(ctx)
			}
		}
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	return result, wireError(err)
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var ae *apiError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusBadRequest:
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return err
}

// memberIndex is what the data model lets a query name, by full member name.
type memberIndex struct {
	measures, dimensions, timeDimensions, segments map[string]bool
}

func indexMembers(meta *metaResponse) memberIndex {
	idx := memberIndex{measures: map[string]bool{}, dimensions: map[string]bool{}, timeDimensions: map[string]bool{}, segments: map[string]bool{}}
	for _, c := range meta.Cubes {
		for _, m := range c.Measures {
			idx.measures[m.Name] = true
		}
		for _, d := range c.Dimensions {
			idx.dimensions[d.Name] = true
			if d.Type == "time" {
				idx.timeDimensions[d.Name] = true
			}
		}
		for _, s := range c.Segments {
			idx.segments[s.Name] = true
		}
	}
	return idx
}

func splitMembers(param, value string, known map[string]bool, kind string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	var out []string
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		if !known[name] {
			return nil, refuse("%s: the data model has no %s named %s", param, kind, name)
		}
		if slices.Contains(out, name) {
			return nil, refuse("%s: %s is listed twice", param, name)
		}
		out = append(out, name)
	}
	if len(out) > maxMembersPerList {
		return nil, refuse("%s: at most %d members", param, maxMembersPerList)
	}
	return out, nil
}

// buildQuery turns the tool's parameters into Cube's JSON query, refusing any member the data model does not have.
func buildQuery(ctx context.Context, c *client, req pluginsdk.ToolRequest, limit int) (semanticQuery, error) {
	meta, err := c.meta(ctx)
	if err != nil {
		return semanticQuery{}, fmt.Errorf("reading the data model: %w", err)
	}
	idx := indexMembers(meta)
	var q semanticQuery
	if q.Measures, err = splitMembers("measures", req.StringParam("measures"), idx.measures, "measure"); err != nil {
		return q, err
	}
	if q.Dimensions, err = splitMembers("dimensions", req.StringParam("dimensions"), idx.dimensions, "dimension"); err != nil {
		return q, err
	}
	if q.Segments, err = splitMembers("segments", req.StringParam("segments"), idx.segments, "segment"); err != nil {
		return q, err
	}
	if td := req.StringParam("time_dimension"); td != "" {
		if !idx.timeDimensions[td] {
			return q, refuse("time_dimension: the data model has no time dimension named %s", td)
		}
		t := timeDimension{Dimension: td, Granularity: req.StringParam("granularity")}
		from, to := req.StringParam("date_from"), req.StringParam("date_to")
		if (from == "") != (to == "") {
			return q, refuse("date_from and date_to go together")
		}
		if from != "" {
			t.DateRange = []string{from, to}
		}
		if t.Granularity == "" && t.DateRange == nil {
			return q, refuse("time_dimension needs a granularity, a date range or both")
		}
		q.TimeDimensions = []timeDimension{t}
	} else if req.StringParam("granularity") != "" || req.StringParam("date_from") != "" || req.StringParam("date_to") != "" {
		return q, refuse("granularity and the date range need a time_dimension")
	}
	if len(q.Measures)+len(q.Dimensions)+len(q.TimeDimensions) == 0 {
		return q, refuse("name at least one measure, dimension or time dimension")
	}
	if fm := req.StringParam("filter_member"); fm != "" {
		if !idx.measures[fm] && !idx.dimensions[fm] {
			return q, refuse("filter_member: the data model has no measure or dimension named %s", fm)
		}
		op := req.StringParam("filter_operator")
		if op == "" {
			return q, refuse("filter_member needs a filter_operator")
		}
		f := queryFilter{Member: fm, Operator: op}
		if op != "set" && op != "notSet" {
			if _, ok := req.Params["filter_value"]; !ok {
				return q, refuse("filter operator %s needs a filter_value", op)
			}
			f.Values = []string{req.StringParam("filter_value")}
		}
		q.Filters = []queryFilter{f}
	} else if req.StringParam("filter_operator") != "" || req.StringParam("filter_value") != "" {
		return q, refuse("filter_operator and filter_value need a filter_member")
	}
	if ob := req.StringParam("order_by"); ob != "" {
		inQuery := slices.Contains(q.Measures, ob) || slices.Contains(q.Dimensions, ob) || (len(q.TimeDimensions) > 0 && q.TimeDimensions[0].Dimension == ob)
		if !inQuery {
			return q, refuse("order_by: %s is not a member of the query", ob)
		}
		q.Order = [][2]string{{ob, orDefault(req.StringParam("order"), "asc")}}
	} else if req.StringParam("order") != "" {
		return q, refuse("order needs an order_by")
	}
	q.Limit = limit
	return q, nil
}

type queryColumn struct {
	Name  string `json:"name"`
	Title string `json:"title,omitempty"`
	Type  string `json:"type,omitempty"`
}

func runQuery(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	limit := defaultQueryLimit
	if n, ok := req.IntParam("limit"); ok {
		limit = int(n)
	}
	q, err := buildQuery(ctx, c, req, limit)
	if err != nil {
		return nil, err
	}
	resp, err := c.load(ctx, q)
	if err != nil {
		return nil, err
	}
	var cols []queryColumn
	addCol := func(name string, a map[string]annotation) {
		col := queryColumn{Name: name}
		if ann, ok := a[name]; ok {
			col.Title, col.Type = ann.Title, ann.Type
		}
		cols = append(cols, col)
	}
	for _, d := range q.Dimensions {
		addCol(d, resp.Annotation.Dimensions)
	}
	for _, t := range q.TimeDimensions {
		if t.Granularity != "" {
			addCol(t.Dimension+"."+t.Granularity, resp.Annotation.TimeDimensions)
		}
	}
	for _, m := range q.Measures {
		addCol(m, resp.Annotation.Measures)
	}
	rows := [][]any{}
	truncated := false
	size := 0
	for _, r := range resp.Data {
		row := make([]any, len(cols))
		for i, col := range cols {
			row[i] = r[col.Name]
		}
		b, _ := json.Marshal(row)
		if size+len(b) > outputBudget {
			truncated = true
			break
		}
		size += len(b)
		rows = append(rows, row)
	}
	var preAggs []string
	for _, v := range resp.UsedPreAggregations {
		if m, ok := v.(map[string]any); ok {
			if id, ok := m["preAggregationId"].(string); ok {
				preAggs = append(preAggs, id)
			}
		}
	}
	slices.Sort(preAggs)
	out := map[string]any{
		"query": q, "columns": cols, "rows": rows, "row_count": len(rows), "truncated": truncated,
		"data_source": resp.DataSource, "used_pre_aggregations": preAggs,
	}
	return &pluginsdk.ToolResult{
		Target: "query", TargetKind: kindCube,
		Summary: fmt.Sprintf("The query returned %d rows", len(rows)),
		Output:  raw(out),
		// Rows hold whatever the warehouse holds.
		Untrusted: true,
	}, nil
}

func generatedSQL(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	q, err := buildQuery(ctx, c, req, 0)
	if err != nil {
		return nil, err
	}
	resp, err := c.generatedSQL(ctx, q)
	if err != nil {
		return nil, err
	}
	sql := statementText(resp.SQL.SQL)
	if len(sql) > outputBudget/2 {
		return nil, refuse("the generated SQL is larger than a tool answer may be")
	}
	preAggs := []string{}
	for _, p := range resp.SQL.PreAggregations {
		preAggs = append(preAggs, p.PreAggregationID)
	}
	out := map[string]any{
		"query": q, "sql": sql, "params": statementParams(resp.SQL.SQL),
		"data_source": resp.SQL.DataSource, "external": resp.SQL.External, "pre_aggregations": preAggs,
	}
	return &pluginsdk.ToolResult{
		Target: "query", TargetKind: kindCube,
		Summary: "The SQL Cube generates for the query",
		Output:  raw(out),
		// The SQL is written by the data model's authors.
		Untrusted: true,
	}, nil
}

// buildPlan is a plan with what execute needs to start the build.
type buildPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// planBuild checks the pre-aggregation exists and builds are allowed, and binds the plan to the pre-aggregation's definition: Cube keeps no version of it, so the precondition is a digest of what extended meta says about it.
func planBuild(ctx context.Context, config *Config, c *client, req pluginsdk.ToolRequest) (*buildPlan, error) {
	if !config.AllowPreAggregationBuilds {
		return nil, refuse("this pipeline does not allow pre-aggregation builds; turn on allow_pre_aggregation_builds to allow them")
	}
	id := req.StringParam("pre_aggregation")
	cubeName, preAggName, _ := strings.Cut(id, ".")
	// The pattern keeps the name to IANA's shape; Cube refuses a zone it does not know.
	tz := orDefault(req.StringParam("timezone"), "UTC")
	meta, err := c.meta(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the data model: %w", err)
	}
	cube, ok := findCube(meta, cubeName)
	if !ok || cube.isView() {
		return nil, refuse("the data model has no cube named %s", cubeName)
	}
	i := slices.IndexFunc(cube.PreAggregations, func(p preAggregation) bool { return p.Name == preAggName })
	if i < 0 {
		return nil, refuse("cube %s has no pre-aggregation named %s", cubeName, preAggName)
	}
	def := cube.PreAggregations[i]
	target := "pre_aggregation/" + id
	selector := jobSelector{PreAggregations: []string{id}, Contexts: []map[string]any{{"securityContext": securityContext(config)}}, Timezones: []string{tz}}
	return &buildPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindPreAggregation,
			Summary:      fmt.Sprintf("Build pre-aggregation %s now for time zone %s", id, tz),
			Before:       raw(map[string]any{"definition": def}),
			After:        raw(map[string]any{"build": "now", "timezone": tz}),
			Precondition: precondition(map[string]any{"cube": cubeName, "definition": def, "timezone": tz}),
			Warnings:     []string{"the build queries the warehouse"},
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			tokens, err := c.startBuild(ctx, selector)
			if err != nil {
				return nil, fmt.Errorf("starting the build of %s: %w", id, err)
			}
			if len(tokens) == 0 {
				return nil, fmt.Errorf("Cube started no build job for %s", id)
			}
			jobs, err := waitForBuild(ctx, c, tokens)
			if err != nil {
				return nil, err
			}
			states := map[string]int{}
			for _, j := range jobs {
				states[j.Status]++
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindPreAggregation,
				Summary: fmt.Sprintf("Cube started %d build jobs for %s: %s", len(tokens), id, describeStates(states)),
				After:   raw(map[string]any{"jobs": jobs}),
			}, nil
		},
	}, nil
}

func securityContext(config *Config) map[string]any {
	out := map[string]any{}
	if config.APISecret == "" {
		return out
	}
	for k, v := range config.SecurityContext {
		out[k] = v
	}
	return out
}

// waitForBuild reads the jobs' state until every job has finished or a short wait is over: a long build keeps running in Cube after the tool returns.
func waitForBuild(ctx context.Context, c *client, tokens []string) (map[string]jobStatus, error) {
	deadline := time.Now().Add(buildStatusWait)
	for {
		jobs, err := c.buildStatus(ctx, tokens)
		if err != nil {
			return nil, fmt.Errorf("reading the build jobs' state: %w", err)
		}
		finished := true
		for _, j := range jobs {
			if j.Status == "scheduled" || j.Status == "processing" || j.Status == "" {
				finished = false
			}
		}
		if finished || time.Now().After(deadline) {
			return jobs, nil
		}
		select {
		case <-ctx.Done():
			return jobs, nil
		case <-time.After(buildPollPause):
		}
	}
}

func describeStates(states map[string]int) string {
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%d %s", states[k], orDefault(k, "unknown"))
	}
	return strings.Join(parts, ", ")
}

func precondition(state any) string {
	sum := sha256.Sum256(raw(state))
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}
