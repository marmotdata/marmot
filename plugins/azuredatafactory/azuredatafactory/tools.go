package azuredatafactory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools read pipeline runs and their activity runs, run a pipeline with typed parameters, cancel a run and start and stop a trigger. Writes reach only the factories tools.factories lists. None changes a pipeline, dataset, linked service or trigger definition, and none reads a credential.

// Target kinds, for policy to scope tools by what they touch.
const (
	kindPipeline    pluginsdk.TargetKind = "azuredatafactory/pipeline"
	kindPipelineRun pluginsdk.TargetKind = "azuredatafactory/pipelinerun"
	kindTrigger     pluginsdk.TargetKind = "azuredatafactory/trigger"
)

// Tool names.
const (
	toolGetRun        = "get_pipeline_run"
	toolListRuns      = "list_pipeline_runs"
	toolActivityRuns  = "list_activity_runs"
	toolRunPipeline   = "run_pipeline"
	toolCancelRun     = "cancel_pipeline_run"
	toolStartTrigger  = "start_trigger"
	toolStopTrigger   = "stop_trigger"
	defaultRunsTop    = 20
	maxRunsTop        = 100
	defaultRunsDays   = 7
	maxRunsDays       = 45
	maxActivityRuns   = 200
	maxMessageLength  = 1000
	maxParamsLength   = 4096
	maxQueryPages     = 20
	runStatusQueued   = "Queued"
	runStatusRunning  = "InProgress"
	runStatusFailed   = "Failed"
	triggerStarted    = "Started"
	triggerStopped    = "Stopped"
	uuidChars         = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	itemNameChars     = `[A-Za-z0-9_][^<>*#.%&:\\+?/]{0,259}`
	secureStringValue = "SecureString"
)

var (
	resourceGroupParam = pluginsdk.ToolParam{Name: "resource_group", Description: "Resource group holding the factory", Type: pluginsdk.ParamString, Required: true, MaxLength: 90, Pattern: resourceGroupChars}
	factoryParam       = pluginsdk.ToolParam{Name: "factory", Description: "Name of the data factory", Type: pluginsdk.ParamString, Required: true, MaxLength: 63, Pattern: factoryChars}
	pipelineParam      = pluginsdk.ToolParam{Name: "pipeline", Description: "Name of the pipeline", Type: pluginsdk.ParamString, Required: true, MaxLength: 260, Pattern: itemNameChars}
	runParam           = pluginsdk.ToolParam{Name: "run_id", Description: "ID of the pipeline run", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
	triggerParam       = pluginsdk.ToolParam{Name: "trigger", Description: "Name of the trigger", Type: pluginsdk.ParamString, Required: true, MaxLength: 260, Pattern: itemNameChars}
)

func params(ps ...pluginsdk.ToolParam) []pluginsdk.ToolParam {
	return append([]pluginsdk.ToolParam{resourceGroupParam, factoryParam}, ps...)
}

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolRunPipeline, Version: 1, Title: "Run a pipeline",
			Description: "Starts a run of a pipeline with the parameters given, each checked against the type the pipeline declares, and refuses one it does not declare, one with no default left out or a pipeline published again since the plan. A run moves data and is billed, and cannot be undone, only cancelled.",
			Targets:     []pluginsdk.TargetKind{kindPipeline},
			Params: params(pipelineParam, pluginsdk.ToolParam{
				Name: "parameters", Description: "The run's parameters as a JSON object of name to value, such as {\"run_date\": \"2026-01-31\", \"batch_size\": 500}. Leave it out to use every default", Type: pluginsdk.ParamString, MaxLength: maxParamsLength,
			}),
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolCancelRun, Version: 1, Title: "Cancel a pipeline run",
			Description: "Cancels a pipeline run that is queued or in progress. Activities that already finished keep what they wrote, and a cancelled run cannot be resumed.",
			Targets:     []pluginsdk.TargetKind{kindPipelineRun},
			Params: params(runParam, pluginsdk.ToolParam{
				Name: "recursive", Description: "Also cancel the runs of the pipelines this run started. Defaults to false", Type: pluginsdk.ParamBool,
			}),
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolStopTrigger, Version: 1, Title: "Stop a trigger",
			Description: "Stops a started trigger, so it starts no more pipeline runs, and changes nothing else about it. Runs it already started go on, and starting it again undoes the stop.",
			Targets:     []pluginsdk.TargetKind{kindTrigger}, Params: params(triggerParam),
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolStartTrigger,
		},
		{
			Name: toolStartTrigger, Version: 1, Title: "Start a trigger",
			Description: "Starts a stopped trigger with the schedule or events it already has, so it starts pipeline runs again. Undone by stopping it.",
			Targets:     []pluginsdk.TargetKind{kindTrigger}, Params: params(triggerParam),
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolStopTrigger,
		},
		{
			Name: toolGetRun, Version: 1, Title: "Read a pipeline run",
			Description: "Returns one pipeline run: its pipeline, status, start and end times, duration, what started it and, for a failed run, the message Data Factory recorded.",
			Targets:     []pluginsdk.TargetKind{kindPipelineRun}, Params: params(runParam),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListRuns, Version: 1, Title: "Read recent runs of a pipeline",
			Description: "Returns a pipeline's most recent runs, newest first: status, start and end times, duration, what started each and, for a failed one, its message.",
			Targets:     []pluginsdk.TargetKind{kindPipeline},
			Params: params(pipelineParam,
				pluginsdk.ToolParam{Name: "days", Description: "How many days back to look, from 1 to 45. Defaults to 7", Type: pluginsdk.ParamInt, Min: 1, Max: maxRunsDays},
				pluginsdk.ToolParam{Name: "top", Description: "How many runs to return, from 1 to 100. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: maxRunsTop},
			),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolActivityRuns, Version: 1, Title: "Read the activity runs of a pipeline run",
			Description: "Returns the activity runs of one pipeline run, in the order they started: activity, type, status, times and, for a failed one, the error code and message. Activity inputs and outputs are left out.",
			Targets:     []pluginsdk.TargetKind{kindPipelineRun}, Params: params(runParam),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a factory tools.factories does not list.
	ErrOutOfScope = errors.New("outside the tools scope: the factory is not in tools.factories")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
	// ErrBadParameters is returned for run parameters that do not match the pipeline's declaration.
	ErrBadParameters = errors.New("the parameters do not match the pipeline")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	plan, _, err := e.plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

type engine struct {
	config *Config
	client *client
	now    time.Time
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The run that asked is stamped on every call, so the Azure activity log, which records each call's user agent, traces a change back to it.
	c, err := newClient(ctx, config, s, "marmot-plugin-azuredatafactory ("+req.Origin+")")
	if err != nil {
		return nil, err
	}
	return &engine{config: config, client: c, now: s.clock()}, nil
}

func (e *engine) factoryPath(req pluginsdk.ToolRequest) string {
	return e.client.factoryPath(req.StringParam("resource_group"), req.StringParam("factory"))
}

func (e *engine) inScope(req pluginsdk.ToolRequest) error {
	want := req.StringParam("resource_group") + "/" + req.StringParam("factory")
	if !slices.ContainsFunc(e.config.Tools.Factories, func(f string) bool { return strings.EqualFold(f, want) }) {
		return ErrOutOfScope
	}
	return nil
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

func (e *engine) pipeline(ctx context.Context, req pluginsdk.ToolRequest) (*pipelineResource, error) {
	var p pipelineResource
	if err := e.client.do(ctx, http.MethodGet, withVersion(e.factoryPath(req)+"/pipelines/"+url.PathEscape(req.StringParam("pipeline"))), nil, &p); err != nil {
		return nil, fmt.Errorf("reading the pipeline: %w", err)
	}
	return &p, nil
}

func (e *engine) run(ctx context.Context, req pluginsdk.ToolRequest) (*pipelineRun, error) {
	var r pipelineRun
	if err := e.client.do(ctx, http.MethodGet, withVersion(e.factoryPath(req)+"/pipelineruns/"+strings.ToLower(req.StringParam("run_id"))), nil, &r); err != nil {
		return nil, fmt.Errorf("reading the pipeline run: %w", err)
	}
	return &r, nil
}

func (e *engine) trigger(ctx context.Context, req pluginsdk.ToolRequest) (*triggerResource, error) {
	var t triggerResource
	if err := e.client.do(ctx, http.MethodGet, withVersion(e.factoryPath(req)+"/triggers/"+url.PathEscape(req.StringParam("trigger"))), nil, &t); err != nil {
		return nil, fmt.Errorf("reading the trigger: %w", err)
	}
	return &t, nil
}

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, any, error) {
	if err := e.inScope(req); err != nil {
		return nil, nil, err
	}
	factory := req.StringParam("factory")
	switch req.Tool {
	case toolRunPipeline:
		p, err := e.pipeline(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		values, err := checkRunParameters(req.StringParam("parameters"), p.Properties.Parameters)
		if err != nil {
			return nil, nil, err
		}
		return &pluginsdk.ToolPlan{
			Target: "pipeline/" + factory + "/" + p.Name, TargetKind: kindPipeline,
			Summary:      "Run pipeline " + p.Name + " of factory " + factory,
			Before:       mustJSON(map[string]any{"pipeline": p.Name}),
			After:        mustJSON(map[string]any{"run": "requested", "parameters": masked(values, p.Properties.Parameters)}),
			Precondition: fingerprint(toolRunPipeline, p.Etag, values),
			Warnings:     []string{"A run moves data with the pipeline's activities and is billed. It cannot be undone, only cancelled."},
		}, values, nil
	case toolCancelRun:
		r, err := e.run(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		if r.Status != runStatusQueued && r.Status != runStatusRunning {
			return nil, nil, fmt.Errorf("run %s is %s, not queued or in progress: %w", r.RunID, r.Status, ErrNotReady)
		}
		summary := "Cancel run " + r.RunID + " of pipeline " + r.PipelineName
		if req.BoolParam("recursive") {
			summary += " and the runs it started"
		}
		return &pluginsdk.ToolPlan{
			Target: "pipelinerun/" + factory + "/" + r.RunID, TargetKind: kindPipelineRun,
			Summary:      summary,
			Before:       mustJSON(map[string]any{"status": r.Status}),
			After:        mustJSON(map[string]any{"status": "Cancelled"}),
			Precondition: fingerprint(toolCancelRun, r.RunID, r.Status, req.BoolParam("recursive")),
		}, r, nil
	case toolStartTrigger, toolStopTrigger:
		t, err := e.trigger(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		start := req.Tool == toolStartTrigger
		from, to, verb := triggerStarted, triggerStopped, "Stop"
		if start {
			from, to, verb = triggerStopped, triggerStarted, "Start"
		}
		if t.Properties.RuntimeState != from {
			return nil, nil, fmt.Errorf("trigger %s is %s, not %s: %w", t.Name, t.Properties.RuntimeState, from, ErrNotReady)
		}
		return &pluginsdk.ToolPlan{
			Target: "trigger/" + factory + "/" + t.Name, TargetKind: kindTrigger,
			Summary:      verb + " trigger " + t.Name + " of factory " + factory,
			Before:       mustJSON(map[string]any{"runtime_state": from}),
			After:        mustJSON(map[string]any{"runtime_state": to}),
			Diff:         fmt.Sprintf("- runtime_state: %s\n+ runtime_state: %s\n", from, to),
			Precondition: fingerprint(req.Tool, t.Etag, t.Properties.RuntimeState),
		}, t, nil
	}
	return nil, nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolGetRun:
		r, err := e.run(ctx, req)
		if err != nil {
			return nil, err
		}
		out := trimRun(*r)
		return &pluginsdk.ToolResult{
			Target: "pipelinerun/" + req.StringParam("factory") + "/" + r.RunID, TargetKind: kindPipelineRun,
			Summary: "Run " + r.RunID + " of pipeline " + r.PipelineName + " is " + r.Status,
			Output:  mustJSON(out),
			// A failed run's message carries text from the systems the pipeline reached.
			Untrusted: true,
		}, nil
	case toolListRuns:
		return e.listRuns(ctx, req)
	case toolActivityRuns:
		return e.activityRuns(ctx, req)
	}

	plan, state, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	result := &pluginsdk.ToolResult{Target: plan.Target, TargetKind: plan.TargetKind, Before: plan.Before, After: plan.After}
	base := e.factoryPath(req)
	switch req.Tool {
	case toolRunPipeline:
		values, _ := state.(map[string]any)
		var out struct {
			RunID string `json:"runId"`
		}
		if values == nil {
			values = map[string]any{}
		}
		if err := e.client.do(ctx, http.MethodPost, withVersion(base+"/pipelines/"+url.PathEscape(req.StringParam("pipeline"))+"/createRun"), values, &out); err != nil {
			return nil, fmt.Errorf("starting the run: %w", err)
		}
		result.Summary = "Started a run of pipeline " + req.StringParam("pipeline")
		if uuidPattern.MatchString(out.RunID) {
			result.Summary += " as run " + strings.ToLower(out.RunID)
			result.After = mustJSON(map[string]any{"run_id": strings.ToLower(out.RunID)})
		}
	case toolCancelRun:
		r := state.(*pipelineRun)
		path := base + "/pipelineruns/" + strings.ToLower(r.RunID) + "/cancel"
		if req.BoolParam("recursive") {
			path += "?isRecursive=true"
		}
		if err := e.client.do(ctx, http.MethodPost, withVersion(path), nil, nil); err != nil {
			return nil, fmt.Errorf("cancelling the run: %w", err)
		}
		result.Summary = "Cancelled run " + r.RunID + " of pipeline " + r.PipelineName
	case toolStartTrigger, toolStopTrigger:
		start := req.Tool == toolStartTrigger
		action, inverse, verb := "/stop", toolStartTrigger, "Stopped"
		if start {
			action, inverse, verb = "/start", toolStopTrigger, "Started"
		}
		if err := e.client.do(ctx, http.MethodPost, withVersion(base+"/triggers/"+url.PathEscape(req.StringParam("trigger"))+action), nil, nil); err != nil {
			return nil, fmt.Errorf("changing the trigger: %w", err)
		}
		result.Summary = verb + " trigger " + req.StringParam("trigger") + " of factory " + req.StringParam("factory")
		result.Undo = &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{
			"resource_group": req.StringParam("resource_group"), "factory": req.StringParam("factory"), "trigger": req.StringParam("trigger"),
		}}
	}
	return result, nil
}

// checkRunParameters decodes a run's parameters and checks each against the type the pipeline declares: a name it does not declare, a value of another type or a parameter with no default left out is refused. Numbers keep the exact text they were given.
func checkRunParameters(raw string, specs map[string]paramSpec) (map[string]any, error) {
	values := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil || dec.More() {
			return nil, fmt.Errorf("parameters must be one JSON object: %w", ErrBadParameters)
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("parameters must be a JSON object: %w", ErrBadParameters)
		}
		values = obj
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		spec, ok := specs[name]
		if !ok {
			return nil, fmt.Errorf("the pipeline declares no parameter %q: %w", name, ErrBadParameters)
		}
		if !typeMatches(spec.Type, values[name]) {
			return nil, fmt.Errorf("parameter %q must be %s: %w", name, describeType(spec.Type), ErrBadParameters)
		}
	}
	var missing []string
	for name, spec := range specs {
		if _, given := values[name]; !given && spec.DefaultValue == nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("parameters %s have no default and must be given: %w", strings.Join(missing, ", "), ErrBadParameters)
	}
	return values, nil
}

func typeMatches(declared string, v any) bool {
	switch strings.ToLower(declared) {
	case "string", "securestring":
		_, ok := v.(string)
		return ok
	case "int":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := strconv.ParseInt(n.String(), 10, 64)
		return err == nil
	case "float":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := n.Float64()
		return err == nil
	case "bool":
		_, ok := v.(bool)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	}
	return false
}

func describeType(declared string) string {
	switch strings.ToLower(declared) {
	case "string", "securestring":
		return "a string"
	case "int":
		return "a whole number"
	case "float":
		return "a number"
	case "bool":
		return "true or false"
	case "array":
		return "a JSON array"
	case "object":
		return "a JSON object"
	}
	return "of type " + declared + ", which the plugin does not know"
}

// masked shows a run's parameters with every SecureString value hidden.
func masked(values map[string]any, specs map[string]paramSpec) map[string]any {
	out := make(map[string]any, len(values))
	for k, v := range values {
		if strings.EqualFold(specs[k].Type, secureStringValue) {
			v = "***"
		}
		out[k] = v
	}
	return out
}

// trimRun leaves out a run's parameters, which may hold secure values, and caps its message.
func trimRun(r pipelineRun) pipelineRun {
	r.Parameters = nil
	r.Message = capText(r.Message, maxMessageLength)
	return r
}

func capText(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// runFilter is the body of queryPipelineRuns and queryActivityruns.
type runFilter struct {
	ContinuationToken string        `json:"continuationToken,omitempty"`
	LastUpdatedAfter  string        `json:"lastUpdatedAfter"`
	LastUpdatedBefore string        `json:"lastUpdatedBefore"`
	Filters           []queryFilter `json:"filters,omitempty"`
	OrderBy           []queryOrder  `json:"orderBy,omitempty"`
}

type queryFilter struct {
	Operand  string   `json:"operand"`
	Operator string   `json:"operator"`
	Values   []string `json:"values"`
}

type queryOrder struct {
	OrderBy string `json:"orderBy"`
	Order   string `json:"order"`
}

func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// queryRuns runs queryPipelineRuns with the filter given, following continuation tokens until limit runs are read.
func (c *client) queryRuns(ctx context.Context, factoryPath string, filter runFilter, limit int) ([]pipelineRun, bool, error) {
	var out []pipelineRun
	for page := 0; page < maxQueryPages; page++ {
		var resp struct {
			Value             []pipelineRun `json:"value"`
			ContinuationToken string        `json:"continuationToken"`
		}
		if err := c.do(ctx, http.MethodPost, withVersion(factoryPath+"/queryPipelineRuns"), filter, &resp); err != nil {
			return nil, false, fmt.Errorf("querying pipeline runs: %w", err)
		}
		out = append(out, resp.Value...)
		if len(out) >= limit {
			return out[:limit], resp.ContinuationToken != "" || len(out) > limit, nil
		}
		if resp.ContinuationToken == "" {
			return out, false, nil
		}
		filter.ContinuationToken = resp.ContinuationToken
	}
	return out, true, nil
}

func (e *engine) listRuns(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	days, ok := req.IntParam("days")
	if !ok {
		days = defaultRunsDays
	}
	top, ok := req.IntParam("top")
	if !ok {
		top = defaultRunsTop
	}
	filter := runFilter{
		LastUpdatedAfter:  timestamp(e.now.Add(-time.Duration(days) * 24 * time.Hour)),
		LastUpdatedBefore: timestamp(e.now.Add(time.Minute)),
		Filters:           []queryFilter{{Operand: "PipelineName", Operator: "Equals", Values: []string{req.StringParam("pipeline")}}},
		OrderBy:           []queryOrder{{OrderBy: "RunStart", Order: "DESC"}},
	}
	runs, more, err := e.client.queryRuns(ctx, e.factoryPath(req), filter, int(top))
	if err != nil {
		return nil, err
	}
	out := make([]pipelineRun, 0, len(runs))
	for _, r := range runs {
		out = append(out, trimRun(r))
	}
	return &pluginsdk.ToolResult{
		Target: "pipeline/" + req.StringParam("factory") + "/" + req.StringParam("pipeline"), TargetKind: kindPipeline,
		Summary:   fmt.Sprintf("%d runs of pipeline %s in the last %d days", len(out), req.StringParam("pipeline"), days),
		Output:    mustJSON(map[string]any{"runs": out, "more": more}),
		Untrusted: true,
	}, nil
}

func (e *engine) activityRuns(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	r, err := e.run(ctx, req)
	if err != nil {
		return nil, err
	}
	// Activity runs are looked up by when they were last updated, which is within the pipeline run's own span.
	after := e.now.Add(-maxRunsDays * 24 * time.Hour)
	if start, err := time.Parse(time.RFC3339Nano, r.RunStart); err == nil {
		after = start.Add(-time.Hour)
	}
	filter := runFilter{
		LastUpdatedAfter:  timestamp(after),
		LastUpdatedBefore: timestamp(e.now.Add(time.Hour)),
		OrderBy:           []queryOrder{{OrderBy: "ActivityRunStart", Order: "ASC"}},
	}
	path := withVersion(e.factoryPath(req) + "/pipelineruns/" + strings.ToLower(r.RunID) + "/queryActivityruns")
	var runs []activityRun
	more := false
	for page := 0; page < maxQueryPages; page++ {
		var resp struct {
			Value             []activityRun `json:"value"`
			ContinuationToken string        `json:"continuationToken"`
		}
		if err := e.client.do(ctx, http.MethodPost, path, filter, &resp); err != nil {
			return nil, fmt.Errorf("querying activity runs: %w", err)
		}
		runs = append(runs, resp.Value...)
		if len(runs) >= maxActivityRuns {
			more = len(runs) > maxActivityRuns || resp.ContinuationToken != ""
			runs = runs[:maxActivityRuns]
			break
		}
		if resp.ContinuationToken == "" {
			break
		}
		filter.ContinuationToken = resp.ContinuationToken
	}
	for i := range runs {
		if runs[i].Error != nil {
			runs[i].Error.Message = capText(runs[i].Error.Message, maxMessageLength)
			if *runs[i].Error == (activityError{}) {
				runs[i].Error = nil
			}
		}
	}
	if runs == nil {
		runs = []activityRun{}
	}
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(map[string]any{"pipeline": r.PipelineName, "run_id": r.RunID, "status": r.Status, "activity_runs": runs, "more": more})
	return &pluginsdk.ToolResult{
		Target: "pipelinerun/" + req.StringParam("factory") + "/" + r.RunID, TargetKind: kindPipelineRun,
		Summary:   fmt.Sprintf("%d activity runs of run %s of pipeline %s", len(runs), r.RunID, r.PipelineName),
		Output:    bytes.TrimSpace(buf.Bytes()),
		Untrusted: true,
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrBadParameters):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
