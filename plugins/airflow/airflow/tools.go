package airflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the write tools may change, on top of what the Airflow account may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	DAGs []string `json:"dags,omitempty" label:"DAGs" description:"DAG IDs the write tools may act on, or glob patterns such as sales_*. Empty allows none"`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, e := range c.DAGs {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("tools.dags: an entry is empty")
		}
		if _, err := path.Match(e, ""); err != nil {
			return fmt.Errorf("tools.dags: %q is not a DAG ID or glob pattern: %w", e, err)
		}
	}
	return nil
}

// writable reports whether tools.dags lets the write tools act on a DAG.
func writable(allowed []string, dagID string) bool {
	for _, e := range allowed {
		if ok, _ := path.Match(e, dagID); ok {
			return true
		}
	}
	return false
}

func errNotAllowed(dagID string) error {
	return status.Errorf(codes.PermissionDenied, "tools.dags does not let tools change Airflow DAG %s or its runs", dagID)
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindDAG    pluginsdk.TargetKind = "airflow/dag"
	kindDAGRun pluginsdk.TargetKind = "airflow/dagrun"
)

// Tool names.
const (
	toolListDAGRuns       = "list_dag_runs"
	toolListTaskInstances = "list_task_instances"
	toolGetTaskLog        = "get_task_log"
	toolTriggerDAGRun     = "trigger_dag_run"
	toolClearFailedTasks  = "clear_failed_tasks"
	toolPauseDAG          = "pause_dag"
	toolUnpauseDAG        = "unpause_dag"
)

const (
	defaultRunLimit  = 10
	maxRunLimit      = 50
	maxTaskInstances = 200
	defaultLogLines  = 200
	maxLogLines      = 1000
	maxLogLine       = 1000
	// maxLogOutput keeps a log read well under the SDK's read output cap.
	maxLogOutput = 200 << 10
	// maxConfLength bounds the conf a run is triggered with.
	maxConfLength = 16 << 10
	maxNoteLength = 1000
)

var runStates = []string{"queued", "running", "success", "failed"}

var (
	// The ID shapes Airflow accepts by default, so a value only ever names an object: never a path, and never ~, which the API reads as every object.
	dagIDParam = pluginsdk.ToolParam{
		Name: "dag_id", Description: "ID of the Airflow DAG, as the DAG's dag_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 250, Pattern: `[A-Za-z0-9_-][A-Za-z0-9_.-]*`,
	}
	runIDParam = pluginsdk.ToolParam{
		Name: "run_id", Description: "ID of the DAG run, such as manual__2026-12-20T10:00:00+00:00, as list_dag_runs returns it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 250, Pattern: `[A-Za-z0-9_:+-][A-Za-z0-9_.~:+-]*`,
	}
	taskIDParam = pluginsdk.ToolParam{
		Name: "task_id", Description: "ID of the task within the DAG, as list_task_instances returns it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 250, Pattern: `[A-Za-z0-9_-][A-Za-z0-9_.-]*`,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return DAG runs, task instance states and task logs. Each write acts on one DAG or one run through one fixed Airflow call: none creates, edits or deletes a DAG or a run.
func ToolSpecs() []pluginsdk.ToolSpec {
	optionalTask := taskIDParam
	optionalTask.Required = false
	optionalTask.Description = "Only clear this task's failed instances. Leave it out to clear every failed task instance of the run"
	return []pluginsdk.ToolSpec{
		{
			Name: toolListDAGRuns, Version: 1,
			Title:       "List a DAG's recent runs",
			Description: "Returns an Airflow DAG's most recent runs, newest first, with each run's state, type, dates and note, and the names of the conf keys it was started with but not their values.",
			Targets:     []pluginsdk.TargetKind{kindDAG},
			Params: []pluginsdk.ToolParam{
				dagIDParam,
				{Name: "state", Description: "Only return runs in this state", Type: pluginsdk.ParamEnum, Enum: runStates},
				{Name: "limit", Description: "How many runs to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxRunLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolListTaskInstances, Version: 1,
			Title:         "List a run's task instances",
			Description:   "Returns the state, try number, dates and duration of each task instance in one Airflow DAG run, up to 200 of them.",
			Targets:       []pluginsdk.TargetKind{kindDAGRun},
			Params:        []pluginsdk.ToolParam{dagIDParam, runIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolGetTaskLog, Version: 1,
			Title:       "Read a task's log",
			Description: "Returns the last lines of the log of one try of an Airflow task instance, each line cut to 1,000 characters. The log is written by the task and is returned as data.",
			Targets:     []pluginsdk.TargetKind{kindDAGRun},
			Params: []pluginsdk.ToolParam{
				dagIDParam, runIDParam, taskIDParam,
				{Name: "try_number", Description: "Which try to read, counting from 1. Defaults to the task instance's latest try", Type: pluginsdk.ParamInt, Min: 1, Max: 100},
				{Name: "map_index", Description: "Index of the mapped task instance to read. Leave it out for a task that is not mapped", Type: pluginsdk.ParamInt, Min: 0, Max: 100000},
				{Name: "lines", Description: "How many lines from the end of the log to return. Defaults to 200", Type: pluginsdk.ParamInt, Min: 1, Max: maxLogLines},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolTriggerDAGRun, Version: 1,
			Title:       "Trigger a DAG run",
			Description: "Starts a new run of an Airflow DAG, due now, with a conf whose keys must be params the DAG declares and whose values must match their declared types. Refused while the DAG is paused, and refused if another run started after the plan.",
			Targets:     []pluginsdk.TargetKind{kindDAG},
			Params: []pluginsdk.ToolParam{
				dagIDParam,
				{Name: "conf", Description: "The run's conf as a JSON object of param name to value, such as {\"limit\": 10}. Values are strings, numbers, booleans, null or lists of those. Params left out take their defaults", Type: pluginsdk.ParamString, MaxLength: maxConfLength},
			},
			// The run does whatever the DAG does, which nothing can take back.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolClearFailedTasks, Version: 1,
			Title:       "Clear failed tasks of a run",
			Description: "Clears the failed task instances of one Airflow DAG run, or of one task in it, and queues the run again so the scheduler re-runs them. The plan lists exactly the task instances Airflow says it would clear.",
			Targets:     []pluginsdk.TargetKind{kindDAGRun},
			Params:      []pluginsdk.ToolParam{dagIDParam, runIDParam, optionalTask},
			// The cleared tasks run again and do their work again.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolPauseDAG, Version: 1,
			Title:         "Pause a DAG",
			Description:   "Pauses an Airflow DAG so the scheduler starts no new runs of it. Runs already going carry on. Undone by unpausing it.",
			Targets:       []pluginsdk.TargetKind{kindDAG},
			Params:        []pluginsdk.ToolParam{dagIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnpauseDAG,
		},
		{
			Name: toolUnpauseDAG, Version: 1,
			Title:         "Unpause a DAG",
			Description:   "Unpauses a paused Airflow DAG so the scheduler starts its runs again on its schedule. Undone by pausing it.",
			Targets:       []pluginsdk.TargetKind{kindDAG},
			Params:        []pluginsdk.ToolParam{dagIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolPauseDAG,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// errRefused is a tool that cannot run against the object as it is, such as unpausing a DAG that is not paused.
var errRefused = errors.New("refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// errStale is returned when the object has moved on since its tool was planned.
var errStale = errors.New("the object has changed since the tool was planned; plan it again")

// toolEnv is what a tool call needs: a client for the configured Airflow, the config for naming, and the allow-list.
type toolEnv struct {
	c        *Client
	config   *Config
	writable []string
}

func newToolEnv(rawConfig pluginsdk.RawConfig) (*toolEnv, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &toolEnv{c: clientFor(config), config: config, writable: config.Tools.DAGs}, nil
}

func clientFor(config *Config) *Client {
	return NewClient(ClientConfig{BaseURL: config.Host, Username: config.Username, Password: config.Password, APIToken: config.APIToken})
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	env, err := newToolEnv(rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := env.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	env, err := newToolEnv(rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := env.execute(ctx, req)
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
	var he *httpError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &he) && he.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &he) && he.Status == http.StatusConflict:
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &he) && (he.Status == http.StatusBadRequest || he.Status == http.StatusUnprocessableEntity):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.As(err, &he) && (he.Status == http.StatusForbidden || he.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

func (e *toolEnv) dagTarget(dagID string) string {
	return e.config.AssetMRN("Pipeline", "Airflow", dagID)
}

func runTarget(dagID, runID string) string { return "dagrun/" + dagID + "/" + runID }

// precondition binds an execution to the state a plan saw: a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}

func (e *toolEnv) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolTriggerDAGRun:
		return e.planTrigger(ctx, req)
	case toolPauseDAG, toolUnpauseDAG:
		return e.planPause(ctx, req)
	case toolClearFailedTasks:
		return e.planClear(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *toolEnv) planTrigger(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	dagID := req.StringParam("dag_id")
	if !writable(e.writable, dagID) {
		return nil, errNotAllowed(dagID)
	}
	d, err := e.c.getDAGDetail(ctx, dagID)
	if err != nil {
		return nil, fmt.Errorf("reading Airflow DAG %s: %w", dagID, err)
	}
	label := "Airflow DAG " + dagID
	if d.IsPaused {
		return nil, refuse("%s is paused; unpause it first", label)
	}
	conf, err := parseConf(req.StringParam("conf"), d.Params)
	if err != nil {
		return nil, err
	}
	latest, err := e.c.latestRunID(ctx, dagID)
	if err != nil {
		return nil, fmt.Errorf("reading the runs of %s: %w", label, err)
	}
	note := runNote(req)
	target := e.dagTarget(dagID)
	summary := "Trigger a run of " + label + ", due now"
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindDAG,
			Summary:      summary,
			After:        raw(map[string]any{"conf": conf}),
			Precondition: precondition(map[string]any{"paused": d.IsPaused, "latest_run_id": latest, "conf": conf}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			r, err := e.c.triggerRun(ctx, dagID, conf, note)
			if err != nil {
				return nil, fmt.Errorf("triggering %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindDAG,
				Summary: fmt.Sprintf("Triggered run %s of %s", r.DagRunID, label),
				After:   raw(map[string]any{"run_id": r.DagRunID, "state": r.State}),
			}, nil
		},
	}, nil
}

// runNote marks a run with the task run and the actor that triggered it, so it can be traced back from Airflow.
func runNote(req pluginsdk.ToolRequest) string {
	note := "Triggered by Marmot " + req.Origin
	if req.Identity != "" {
		note += " for " + req.Identity
	}
	if len(note) > maxNoteLength {
		note = note[:maxNoteLength]
	}
	return note
}

// parseConf reads a run's conf and checks it against the params the DAG declares: every key must be a declared param, every value a scalar or a list of scalars, and of a type and among the values the param's schema allows. Airflow checks the full schema again when it creates the run.
func parseConf(text string, params map[string]json.RawMessage) (map[string]any, error) {
	conf := map[string]any{}
	if strings.TrimSpace(text) == "" {
		return conf, nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(&conf); err != nil || conf == nil {
		return nil, refuse("conf must be a JSON object of param name to value")
	}
	if dec.More() {
		return nil, refuse("conf must be one JSON object")
	}
	declared := make([]string, 0, len(params))
	for name := range params {
		declared = append(declared, name)
	}
	sort.Strings(declared)
	for _, key := range sortedKeys(conf) {
		spec, ok := params[key]
		if !ok {
			if len(declared) == 0 {
				return nil, refuse("conf sets %q but the DAG declares no params", key)
			}
			return nil, refuse("conf sets %q, which is not a param the DAG declares (%s)", key, strings.Join(declared, ", "))
		}
		v := conf[key]
		if !scalarOrList(v) {
			return nil, refuse("conf %q must be a string, number, boolean, null or a list of those", key)
		}
		if err := checkParam(key, v, paramSchema(spec)); err != nil {
			return nil, err
		}
	}
	return conf, nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func scalarOrList(v any) bool {
	if list, ok := v.([]any); ok {
		for _, item := range list {
			if !scalar(item) {
				return false
			}
		}
		return true
	}
	return scalar(v)
}

func scalar(v any) bool {
	switch v.(type) {
	case nil, string, bool, json.Number:
		return true
	}
	return false
}

// paramSchema is the JSON schema of a declared param. Both APIs send a param as an object holding its default value, description and schema; anything else has no schema to check.
func paramSchema(spec json.RawMessage) map[string]any {
	var p struct {
		Schema map[string]any `json:"schema"`
	}
	if json.Unmarshal(spec, &p) != nil {
		return nil
	}
	return p.Schema
}

// jsonType names a conf value's JSON schema type.
func jsonType(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case json.Number:
		if !strings.ContainsAny(x.String(), ".eE") {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	}
	return "object"
}

func checkParam(key string, v any, schema map[string]any) error {
	if schema == nil {
		return nil
	}
	var types []string
	switch t := schema["type"].(type) {
	case string:
		types = []string{t}
	case []any:
		for _, x := range t {
			if s, ok := x.(string); ok {
				types = append(types, s)
			}
		}
	}
	got := jsonType(v)
	if len(types) > 0 && !slices.Contains(types, got) && (got != "integer" || !slices.Contains(types, "number")) {
		return refuse("conf %q is a %s, but the DAG declares it as %s", key, got, strings.Join(types, " or "))
	}
	if enum, ok := schema["enum"].([]any); ok && len(enum) > 0 {
		want := raw(v)
		for _, option := range enum {
			if bytes.Equal(canonical(option), canonical(v)) {
				return nil
			}
		}
		return refuse("conf %q is %s, which is not one of the values the DAG allows", key, want)
	}
	return nil
}

// canonical encodes a value so a number reads the same whether it was decoded as a float or as a json.Number.
func canonical(v any) []byte {
	if n, ok := v.(json.Number); ok {
		if f, err := n.Float64(); err == nil {
			return raw(f)
		}
	}
	return raw(v)
}

func (e *toolEnv) planPause(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	dagID := req.StringParam("dag_id")
	if !writable(e.writable, dagID) {
		return nil, errNotAllowed(dagID)
	}
	d, err := e.c.GetDAG(ctx, dagID)
	if err != nil {
		return nil, fmt.Errorf("reading Airflow DAG %s: %w", dagID, err)
	}
	label := "Airflow DAG " + dagID
	pause := req.Tool == toolPauseDAG
	if d.IsPaused == pause {
		word := "unpaused"
		if pause {
			word = "paused"
		}
		return nil, refuse("%s is already %s", label, word)
	}
	undo, summary := toolUnpauseDAG, "Pause "+label+" so the scheduler starts no new runs"
	if !pause {
		undo, summary = toolPauseDAG, "Unpause "+label+" so the scheduler starts its runs again"
	}
	target := e.dagTarget(dagID)
	before, after := raw(map[string]any{"is_paused": d.IsPaused}), raw(map[string]any{"is_paused": pause})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindDAG,
			Summary: summary, Before: before, After: after,
			Diff:         fmt.Sprintf("- is_paused: %t\n+ is_paused: %t\n", d.IsPaused, pause),
			Precondition: precondition(map[string]any{"is_paused": d.IsPaused}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.setPaused(ctx, dagID, pause); err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindDAG,
				Summary: summary, Before: before, After: after,
				Undo: &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"dag_id": dagID}},
			}, nil
		},
	}, nil
}

func (e *toolEnv) planClear(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	dagID, runID, taskID := req.StringParam("dag_id"), req.StringParam("run_id"), req.StringParam("task_id")
	if !writable(e.writable, dagID) {
		return nil, errNotAllowed(dagID)
	}
	label := fmt.Sprintf("run %s of Airflow DAG %s", runID, dagID)
	run, err := e.c.getRun(ctx, dagID, runID)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", label, err)
	}
	// Airflow's own dry run says what the clear would touch, so the plan is the server's answer.
	would, err := e.c.clearFailed(ctx, dagID, runID, taskID, true)
	if err != nil {
		return nil, fmt.Errorf("planning the clear of %s: %w", label, err)
	}
	if len(would) == 0 {
		if taskID != "" {
			return nil, refuse("task %s in %s has no failed instance to clear", taskID, label)
		}
		return nil, refuse("%s has no failed task instance to clear", label)
	}
	tis, _, err := e.c.listTaskInstances(ctx, dagID, runID, maxTaskInstances)
	if err != nil {
		return nil, fmt.Errorf("reading the task instances of %s: %w", label, err)
	}
	tries := map[string]taskInstance{}
	for _, ti := range tis {
		tries[fmt.Sprintf("%s[%d]", ti.TaskID, ti.MapIndex)] = ti
	}
	var cleared []map[string]any
	var names []string
	for _, t := range would {
		mi := -1
		if t.MapIndex != nil {
			mi = *t.MapIndex
		}
		key := fmt.Sprintf("%s[%d]", t.TaskID, mi)
		ti := tries[key]
		item := map[string]any{"task_id": t.TaskID, "state": str(ti.State), "try_number": ti.TryNumber}
		if mi >= 0 {
			item["map_index"] = mi
			names = append(names, key)
		} else {
			names = append(names, t.TaskID)
		}
		cleared = append(cleared, item)
	}
	sort.Slice(cleared, func(i, j int) bool { return fmt.Sprint(cleared[i]) < fmt.Sprint(cleared[j]) })
	sort.Strings(names)
	target := runTarget(dagID, runID)
	summary := fmt.Sprintf("Clear %d failed task instances of %s (%s) and queue the run again", len(names), label, strings.Join(names, ", "))
	before := raw(map[string]any{"run_state": run.State, "task_instances": cleared})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindDAGRun,
			Summary: summary, Before: before,
			After:        raw(map[string]any{"run_state": "queued", "cleared": names}),
			Precondition: precondition(map[string]any{"run_state": run.State, "task_instances": cleared}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			done, err := e.c.clearFailed(ctx, dagID, runID, taskID, false)
			if err != nil {
				return nil, fmt.Errorf("clearing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindDAGRun,
				Summary: fmt.Sprintf("Cleared %d failed task instances of %s", len(done), label),
				Before:  before,
				After:   raw(map[string]any{"cleared": len(done)}),
			}, nil
		},
	}, nil
}

func (e *toolEnv) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolListDAGRuns:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultRunLimit
		}
		return e.readRuns(ctx, req.StringParam("dag_id"), req.StringParam("state"), int(limit))
	case toolListTaskInstances:
		return e.readTaskInstances(ctx, req.StringParam("dag_id"), req.StringParam("run_id"))
	case toolGetTaskLog:
		return e.readLog(ctx, req)
	}

	// A write: plan again against the object as it is now, and refuse if that is not the state the caller approved.
	p, err := e.plan(ctx, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Airflow tool")
	return p.apply(ctx)
}

func (e *toolEnv) readRuns(ctx context.Context, dagID, state string, limit int) (*pluginsdk.ToolResult, error) {
	runs, err := e.c.listRuns(ctx, dagID, runQuery{State: state, Limit: limit})
	if err != nil {
		return nil, fmt.Errorf("listing the runs of Airflow DAG %s: %w", dagID, err)
	}
	list := []map[string]any{}
	for _, r := range runs {
		// A server that ignores the state filter is filtered here too.
		if state != "" && r.State != state {
			continue
		}
		item := map[string]any{
			"run_id": r.DagRunID, "state": r.State, "run_type": r.RunType,
			"logical_date": str(r.LogicalDate), "start_date": str(r.StartDate), "end_date": str(r.EndDate),
			// Conf values can hold anything a user typed, so only their names are returned.
			"conf_keys": sortedKeys(r.Conf),
		}
		if r.RunAfter != nil {
			item["run_after"] = *r.RunAfter
		}
		if r.Note != nil {
			item["note"] = clip(*r.Note, maxLogLine)
		}
		list = append(list, item)
		if len(list) == limit {
			break
		}
	}
	out, err := jsonOutput(map[string]any{"dag_id": dagID, "runs": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: e.dagTarget(dagID), TargetKind: kindDAG,
		Summary: fmt.Sprintf("Last %d runs of Airflow DAG %s", len(list), dagID),
		Output:  out,
		// Notes are written by Airflow users.
		Untrusted: true,
	}, nil
}

func (e *toolEnv) readTaskInstances(ctx context.Context, dagID, runID string) (*pluginsdk.ToolResult, error) {
	tis, total, err := e.c.listTaskInstances(ctx, dagID, runID, maxTaskInstances)
	if err != nil {
		return nil, fmt.Errorf("listing the task instances of run %s of Airflow DAG %s: %w", runID, dagID, err)
	}
	list := []map[string]any{}
	for _, ti := range tis {
		item := map[string]any{
			"task_id": ti.TaskID, "state": str(ti.State), "try_number": ti.TryNumber,
			"start_date": str(ti.StartDate), "end_date": str(ti.EndDate), "operator": str(ti.Operator),
		}
		if ti.MapIndex >= 0 {
			item["map_index"] = ti.MapIndex
		}
		if ti.Duration != nil {
			item["duration_seconds"] = *ti.Duration
		}
		list = append(list, item)
	}
	out, err := jsonOutput(map[string]any{"dag_id": dagID, "run_id": runID, "task_instances": list, "total": total, "truncated": total > len(list)})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: runTarget(dagID, runID), TargetKind: kindDAGRun,
		Summary:   fmt.Sprintf("%d task instances of run %s of Airflow DAG %s", len(list), runID, dagID),
		Output:    out,
		Untrusted: true,
	}, nil
}

func (e *toolEnv) readLog(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	dagID, runID, taskID := req.StringParam("dag_id"), req.StringParam("run_id"), req.StringParam("task_id")
	mapIndex := -1
	if n, ok := req.IntParam("map_index"); ok {
		mapIndex = int(n)
	}
	want, ok := req.IntParam("lines")
	if !ok {
		want = defaultLogLines
	}
	label := fmt.Sprintf("task %s in run %s of Airflow DAG %s", taskID, runID, dagID)
	try, ok := req.IntParam("try_number")
	if !ok {
		ti, err := e.c.getTaskInstance(ctx, dagID, runID, taskID, mapIndex)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", label, err)
		}
		try = int64(max(ti.TryNumber, 1))
	}
	lines, err := e.c.taskLog(ctx, dagID, runID, taskID, int(try), mapIndex)
	if err != nil {
		return nil, fmt.Errorf("reading the log of try %d of %s: %w", try, label, err)
	}
	tail, truncated := tailLines(lines, int(want))
	out, err := jsonOutput(map[string]any{"dag_id": dagID, "run_id": runID, "task_id": taskID, "try_number": try, "lines": tail, "truncated": truncated})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: runTarget(dagID, runID), TargetKind: kindDAGRun,
		Summary:   fmt.Sprintf("Last %d log lines of try %d of %s", len(tail), try, label),
		Output:    out,
		Untrusted: true,
	}, nil
}

// tailLines keeps the last want lines, each clipped, within maxLogOutput bytes, and says whether any were left out.
func tailLines(lines []string, want int) ([]string, bool) {
	start := max(len(lines)-want, 0)
	truncated := start > 0
	size := 0
	var kept []string
	for i := len(lines) - 1; i >= start; i-- {
		line := clip(lines[i], maxLogLine)
		encoded := len(raw(line)) + 1
		if size+encoded > maxLogOutput {
			truncated = true
			break
		}
		size += encoded
		kept = append(kept, line)
	}
	slices.Reverse(kept)
	if kept == nil {
		kept = []string{}
	}
	return kept, truncated
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}
