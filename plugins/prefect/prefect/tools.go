package prefect

import (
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

// ToolsConfig bounds what the write tools may change, on top of what the Prefect credentials may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Deployments []string `json:"deployments,omitempty" label:"Deployments" description:"Deployments tools may act on, as flow/deployment, or glob patterns such as orders-etl/* or */nightly. Empty allows none; reads need no entry here"`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, e := range c.Deployments {
		if strings.TrimSpace(e) == "" {
			return errors.New("tools.deployments: an entry is empty")
		}
		if strings.Count(e, "/") != 1 {
			return fmt.Errorf("tools.deployments: %q is not flow/deployment", e)
		}
		if _, err := path.Match(e, ""); err != nil {
			return fmt.Errorf("tools.deployments: %q is not a deployment name or glob pattern: %w", e, err)
		}
	}
	return nil
}

// writable reports whether tools.deployments lets the write tools act on a deployment, named flow/deployment.
func writable(allowed []string, name string) bool {
	for _, e := range allowed {
		if ok, _ := path.Match(e, name); ok {
			return true
		}
	}
	return false
}

func errNotAllowed(name string) error {
	return status.Errorf(codes.PermissionDenied, "tools.deployments does not let tools change Prefect deployment %s or its flow runs", name)
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindDeployment pluginsdk.TargetKind = "prefect/deployment"
	kindFlowRun    pluginsdk.TargetKind = "prefect/flowrun"
)

// Tool names. They follow the Airflow and Dagster plugins where the concept is the same.
const (
	toolGetFlowRun       = "get_flow_run"
	toolTriggerRun       = "trigger_run"
	toolCancelFlowRun    = "cancel_flow_run"
	toolPauseDeployment  = "pause_deployment"
	toolResumeDeployment = "resume_deployment"
)

const (
	// maxParametersLength bounds the parameters a run is triggered with.
	maxParametersLength = 16 << 10
	// maxStateMessage bounds a state message a read returns.
	maxStateMessage = 1000
)

// Prefect refuses these characters in flow and deployment names, so a name never holds a slash and the pair splits cleanly.
const namePart = `[^/%&<>]+`

var (
	deploymentParam = pluginsdk.ToolParam{
		Name: "deployment", Description: "The deployment as flow/deployment, such as orders-etl/nightly, the way the Prefect CLI names it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 250, Pattern: namePart + "/" + namePart,
	}
	flowRunParam = pluginsdk.ToolParam{
		Name: "flow_run_id", Description: "ID of the Prefect flow run, a UUID such as trigger_run returns", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 36, Pattern: `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`,
	}
)

// ToolSpecs is the plugin's tool manifest. The read returns one flow run's state. Each write acts on one deployment or one flow run through one fixed Prefect call: none edits or deletes a deployment, and none reads a block document.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolGetFlowRun, Version: 1,
			Title:         "Read a flow run",
			Description:   "Returns one Prefect flow run's state, state message, flow, deployment, timings and tags, and the names of its parameters but not their values. The state message is written by the flow and is returned as data.",
			Targets:       []pluginsdk.TargetKind{kindFlowRun},
			Params:        []pluginsdk.ToolParam{flowRunParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolTriggerRun, Version: 1,
			Title:       "Trigger a deployment run",
			Description: "Creates a flow run of a Prefect deployment, scheduled now, for a worker to pick up, with parameters whose names must be parameters the flow declares. A paused deployment still runs a run triggered this way. The result returns the run's ID, which cancel_flow_run takes.",
			Targets:     []pluginsdk.TargetKind{kindDeployment},
			Params: []pluginsdk.ToolParam{
				deploymentParam,
				{Name: "parameters", Description: "The run's parameters as a JSON object of parameter name to value, such as {\"limit\": 10}. Parameters left out take the deployment's defaults", Type: pluginsdk.ParamString, MaxLength: maxParametersLength},
			},
			// The run does whatever the flow does. Cancelling it stops what is left but takes back nothing it already did, so cancel_flow_run is not its inverse.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolCancelFlowRun, Version: 1,
			Title:       "Cancel a flow run",
			Description: "Cancels a Prefect flow run that has not finished. A run that has not started is cancelled at once; a pending or running one is marked cancelling, and its worker stops it. Work the run already did keeps its effects.",
			Targets:     []pluginsdk.TargetKind{kindFlowRun},
			Params:      []pluginsdk.ToolParam{flowRunParam},
			// A cancelled run cannot be resumed, only triggered again.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolPauseDeployment, Version: 1,
			Title:         "Pause a deployment",
			Description:   "Pauses a Prefect deployment's schedules so Prefect schedules no new runs of it. Runs already scheduled or going carry on. Undone by resuming it.",
			Targets:       []pluginsdk.TargetKind{kindDeployment},
			Params:        []pluginsdk.ToolParam{deploymentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolResumeDeployment,
		},
		{
			Name: toolResumeDeployment, Version: 1,
			Title:         "Resume a deployment",
			Description:   "Resumes a paused Prefect deployment so Prefect schedules its runs again. Undone by pausing it.",
			Targets:       []pluginsdk.TargetKind{kindDeployment},
			Params:        []pluginsdk.ToolParam{deploymentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolPauseDeployment,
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

// errRefused is a tool that cannot run against the object as it is, such as resuming a deployment that is not paused.
var errRefused = errors.New("refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// errStale is returned when the object has moved on since its tool was planned.
var errStale = errors.New("the object has changed since the tool was planned; plan it again")

// toolEnv is what a tool call needs: a client for the configured server and the allow-list.
type toolEnv struct {
	c        *Client
	writable []string
}

func newToolEnv(rawConfig pluginsdk.RawConfig) (*toolEnv, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &toolEnv{c: clientFor(config), writable: config.Tools.Deployments}, nil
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

func deploymentTarget(name string) string { return "deployment/" + name }

func flowRunTarget(id string) string { return "flowrun/" + id }

// precondition binds an execution to the state a plan saw: a digest of the fields the tool depends on.
func precondition(state any) string {
	return "v1:" + digest(state)
}

func digest(state any) string {
	sum := sha256.Sum256(raw(state))
	return hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

// splitDeployment splits flow/deployment.
func splitDeployment(name string) (string, string) {
	flow, deployment, _ := strings.Cut(name, "/")
	return flow, deployment
}

// resolveDeployment reads an allow-listed deployment by name.
func (e *toolEnv) resolveDeployment(ctx context.Context, name string) (*deploymentDetail, error) {
	if !writable(e.writable, name) {
		return nil, errNotAllowed(name)
	}
	flow, deployment := splitDeployment(name)
	d, err := e.c.getDeploymentByName(ctx, flow, deployment)
	if err != nil {
		return nil, fmt.Errorf("reading Prefect deployment %s: %w", name, err)
	}
	return d, nil
}

func (e *toolEnv) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolPauseDeployment, toolResumeDeployment:
		return e.planPause(ctx, req)
	case toolTriggerRun:
		return e.planTrigger(ctx, req)
	case toolCancelFlowRun:
		return e.planCancel(ctx, req)
	}
	return nil, status.Errorf(codes.InvalidArgument, "unknown tool %q", req.Tool)
}

func (e *toolEnv) planPause(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("deployment")
	d, err := e.resolveDeployment(ctx, name)
	if err != nil {
		return nil, err
	}
	label := "Prefect deployment " + name
	pause := req.Tool == toolPauseDeployment
	if d.Paused == pause {
		word := "active"
		if pause {
			word = "paused"
		}
		return nil, refuse("%s is already %s", label, word)
	}
	undo, summary := toolResumeDeployment, "Pause "+label+" so Prefect schedules no new runs of it"
	if !pause {
		undo, summary = toolPauseDeployment, "Resume "+label+" so Prefect schedules its runs again"
	}
	target := deploymentTarget(name)
	before, after := raw(map[string]any{"paused": d.Paused}), raw(map[string]any{"paused": pause})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindDeployment,
			Summary: summary, Before: before, After: after,
			Diff:         fmt.Sprintf("- paused: %t\n+ paused: %t\n", d.Paused, pause),
			Precondition: precondition(map[string]any{"id": d.ID, "paused": d.Paused}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.setDeploymentPaused(ctx, d.ID, pause); err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindDeployment,
				Summary: summary, Before: before, After: after,
				Undo: &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"deployment": name}},
			}, nil
		},
	}, nil
}

func (e *toolEnv) planTrigger(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("deployment")
	d, err := e.resolveDeployment(ctx, name)
	if err != nil {
		return nil, err
	}
	label := "Prefect deployment " + name
	parameters, err := parseParameters(req.StringParam("parameters"), d.ParameterOpenAPISchema)
	if err != nil {
		return nil, err
	}
	target := deploymentTarget(name)
	summary := "Trigger a run of " + label + ", scheduled now"
	if d.Paused {
		summary += "; the deployment is paused, which stops its schedules but not this run"
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindDeployment,
			Summary: summary,
			// The plan shows the parameters the caller passed, and nothing the deployment holds.
			After:        raw(map[string]any{"parameters": parameters}),
			Precondition: precondition(map[string]any{"id": d.ID, "paused": d.Paused, "updated": d.Updated, "parameters": parameters}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			r, err := e.c.createFlowRun(ctx, d.ID, parameters)
			if err != nil {
				return nil, fmt.Errorf("triggering %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindDeployment,
				Summary: fmt.Sprintf("Triggered flow run %s (%s) of %s", r.Name, r.ID, label),
				After:   raw(map[string]any{"flow_run_id": r.ID, "flow_run_name": r.Name, "state": r.StateType, "parameter_names": sortedKeys(parameters)}),
			}, nil
		},
	}, nil
}

// parseParameters reads a run's parameters and checks them against the flow's parameter schema: every name must be a parameter the flow declares, and a value must be of the type the schema gives it. Prefect checks the full schema again when it creates the run.
func parseParameters(text string, schema map[string]any) (map[string]any, error) {
	parameters := map[string]any{}
	if strings.TrimSpace(text) == "" {
		return parameters, nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(&parameters); err != nil || parameters == nil {
		return nil, refuse("parameters must be a JSON object of parameter name to value")
	}
	if dec.More() {
		return nil, refuse("parameters must be one JSON object")
	}
	properties, _ := schema["properties"].(map[string]any)
	declared := sortedKeys(properties)
	for _, key := range sortedKeys(parameters) {
		spec, ok := properties[key]
		if !ok {
			if len(declared) == 0 {
				return nil, refuse("parameters sets %q but the flow declares no parameters", key)
			}
			return nil, refuse("parameters sets %q, which is not a parameter the flow declares (%s)", key, strings.Join(declared, ", "))
		}
		specMap, _ := spec.(map[string]any)
		if err := checkParameter(key, parameters[key], specMap); err != nil {
			return nil, err
		}
	}
	return parameters, nil
}

// checkParameter checks a value's JSON type against the type its schema declares, when it declares one. Values are never quoted back, since they can hold secrets.
func checkParameter(key string, v any, schema map[string]any) error {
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
	if len(types) == 0 {
		return nil
	}
	got := jsonType(v)
	if slices.Contains(types, got) || (got == "integer" && slices.Contains(types, "number")) {
		return nil
	}
	return refuse("parameter %q is a %s, but the flow declares it as %s", key, got, strings.Join(types, " or "))
}

// jsonType names a value's JSON schema type.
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

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// runDeploymentName names the deployment a flow run came from as flow/deployment, or empty for a run started without one.
func (e *toolEnv) runDeploymentName(ctx context.Context, r *flowRunDetail) (string, error) {
	flow, err := e.c.getFlow(ctx, r.FlowID)
	if err != nil {
		return "", fmt.Errorf("reading the flow of flow run %s: %w", r.ID, err)
	}
	if r.deploymentID() == "" {
		return "", nil
	}
	d, err := e.c.getDeployment(ctx, r.deploymentID())
	if err != nil {
		return "", fmt.Errorf("reading the deployment of flow run %s: %w", r.ID, err)
	}
	return flow.Name + "/" + d.Name, nil
}

// notStarted are the states in which a run has no infrastructure yet, so it is cancelled outright; a pending or running one is marked cancelling for its worker to stop.
var notStarted = []string{"SCHEDULED", "PAUSED"}

var cancellable = []string{"SCHEDULED", "PAUSED", "PENDING", "RUNNING"}

func (e *toolEnv) planCancel(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	id := strings.ToLower(req.StringParam("flow_run_id"))
	r, err := e.c.getFlowRun(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Prefect flow run %s: %w", id, err)
	}
	name, err := e.runDeploymentName(ctx, r)
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, status.Errorf(codes.PermissionDenied, "Prefect flow run %s was not started from a deployment, so tools.deployments cannot allow it", id)
	}
	if !writable(e.writable, name) {
		return nil, errNotAllowed(name)
	}
	label := fmt.Sprintf("flow run %s (%s) of Prefect deployment %s", r.Name, id, name)
	if !slices.Contains(cancellable, r.StateType) {
		return nil, refuse("%s is %s and cannot be cancelled", label, r.StateType)
	}
	to := "CANCELLING"
	if slices.Contains(notStarted, r.StateType) {
		to = "CANCELLED"
	}
	target := flowRunTarget(id)
	before := raw(map[string]any{"state": r.StateType})
	after := raw(map[string]any{"state": to})
	summary := "Cancel " + label + ", which is " + r.StateType
	message := "Cancelled by Marmot " + req.Origin
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindFlowRun,
			Summary: summary, Before: before, After: after,
			Precondition: precondition(map[string]any{"state": r.StateType, "state_id": r.stateID()}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			res, err := e.c.setFlowRunState(ctx, id, to, clip(message, maxStateMessage))
			if err != nil {
				return nil, fmt.Errorf("cancelling %s: %w", label, err)
			}
			if res.Status != "ACCEPT" {
				return nil, refuse("Prefect did not accept cancelling %s (%s): %s", label, res.Status, clip(res.Details.Reason, maxStateMessage))
			}
			state := to
			if res.State != nil && res.State.Type != "" {
				state = res.State.Type
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindFlowRun,
				Summary: "Cancelled " + label,
				Before:  before,
				After:   raw(map[string]any{"state": state}),
			}, nil
		},
	}, nil
}

func (e *toolEnv) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolGetFlowRun {
		return e.readFlowRun(ctx, strings.ToLower(req.StringParam("flow_run_id")))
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
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Prefect tool")
	return p.apply(ctx)
}

func (e *toolEnv) readFlowRun(ctx context.Context, id string) (*pluginsdk.ToolResult, error) {
	r, err := e.c.getFlowRun(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Prefect flow run %s: %w", id, err)
	}
	flow, err := e.c.getFlow(ctx, r.FlowID)
	if err != nil {
		return nil, fmt.Errorf("reading the flow of flow run %s: %w", id, err)
	}
	out := map[string]any{
		"flow_run_id":         r.ID,
		"flow_run_name":       r.Name,
		"flow":                flow.Name,
		"state":               r.StateType,
		"state_name":          r.StateName,
		"expected_start_time": r.ExpectedStartTime,
		"total_run_time":      r.TotalRunTime,
		"run_count":           r.RunCount,
		"tags":                nonNil(r.Tags),
		// Parameter values can hold anything a user typed, secrets included, so only their names are returned.
		"parameter_names": sortedKeys(r.Parameters),
	}
	if m := r.stateMessage(); m != "" {
		out["state_message"] = clip(m, maxStateMessage)
	}
	for k, v := range map[string]*string{"start_time": r.StartTime, "end_time": r.EndTime, "work_queue": r.WorkQueueName, "work_pool": r.WorkPoolName} {
		if v != nil && *v != "" {
			out[k] = *v
		}
	}
	if r.deploymentID() != "" {
		d, err := e.c.getDeployment(ctx, r.deploymentID())
		if err != nil {
			return nil, fmt.Errorf("reading the deployment of flow run %s: %w", id, err)
		}
		out["deployment"] = flow.Name + "/" + d.Name
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: flowRunTarget(r.ID), TargetKind: kindFlowRun,
		Summary: fmt.Sprintf("Flow run %s of Prefect flow %s is %s", r.Name, flow.Name, r.StateType),
		Output:  data,
		// The state message is written by the flow, and names and tags by Prefect users.
		Untrusted: true,
	}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}
