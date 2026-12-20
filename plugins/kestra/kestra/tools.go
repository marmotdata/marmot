package kestra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the write tools may change, on top of what the Kestra user may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Flows []string `json:"flows,omitempty" label:"Flows" description:"Flows the write tools may act on, as namespace/flow_id, or namespace/* for every flow in a namespace and the namespaces below it. Empty allows none"`
}

var writableEntry = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/([A-Za-z0-9][A-Za-z0-9._-]*|\*)$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, e := range c.Flows {
		if !writableEntry.MatchString(e) {
			return fmt.Errorf("tools.flows: %q is not namespace/flow_id or namespace/*", e)
		}
	}
	return nil
}

// writable reports whether tools.flows lets the write tools act on a flow.
func writable(allowed []string, ns, id string) bool {
	for _, e := range allowed {
		wantNS, wantID, _ := strings.Cut(e, "/")
		if wantID == "*" && inNamespaces(ns, []string{wantNS}) {
			return true
		}
		if wantNS == ns && wantID == id {
			return true
		}
	}
	return false
}

// errNotAllowed is a write to a flow tools.flows does not list.
func errNotAllowed(ns, id string) error {
	return status.Errorf(codes.PermissionDenied, "tools.flows does not let tools change Kestra flow %s/%s or its executions", ns, id)
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindFlow      pluginsdk.TargetKind = "kestra/flow"
	kindExecution pluginsdk.TargetKind = "kestra/execution"
)

// Tool names.
const (
	toolGetExecution     = "get_execution"
	toolListExecutions   = "list_executions"
	toolExecutionLogs    = "get_execution_logs"
	toolTriggerExecution = "trigger_execution"
	toolKillExecution    = "kill_execution"
	toolRestartExecution = "restart_execution"
	toolDisableFlow      = "disable_flow"
	toolEnableFlow       = "enable_flow"
)

const (
	defaultListLimit = 10
	maxListLimit     = 50
	defaultLogLimit  = 50
	maxLogLimit      = 200
	maxTaskRuns      = 100
	maxLogMessage    = 1000
	// maxLogOutput keeps a log read well under the SDK's read output cap.
	maxLogOutput = 200 << 10
)

// executionStates are Kestra's execution states, for filtering a list.
var executionStates = []string{"CREATED", "QUEUED", "RUNNING", "PAUSED", "RESTARTED", "KILLING", "SUCCESS", "WARNING", "FAILED", "KILLED", "CANCELLED", "RETRYING", "RETRIED", "SKIPPED", "BREAKPOINT"}

// killableStates are the states of an execution that is still going and can be killed.
var killableStates = []string{"CREATED", "QUEUED", "RUNNING", "PAUSED", "RESTARTED", "RETRYING", "BREAKPOINT"}

var logLevels = []string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR"}

var (
	// The ID shapes Kestra accepts, so a value can only ever name an object, never a path.
	executionIDParam = pluginsdk.ToolParam{
		Name: "execution_id", Description: "Kestra execution ID", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9_-]+`,
	}
	namespaceParam = pluginsdk.ToolParam{
		Name: "namespace", Description: "Namespace of the flow, as the flow's namespace metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 150, Pattern: `[A-Za-z0-9][A-Za-z0-9._-]*`,
	}
	flowIDParam = pluginsdk.ToolParam{
		Name: "flow_id", Description: "ID of the flow, as the flow's flow_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 100, Pattern: `[A-Za-z0-9][A-Za-z0-9._-]*`,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return executions and their logs. Each write acts on one existing flow or execution through one fixed Kestra call: none creates, edits or deletes a flow, and none deletes an execution.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolGetExecution, Version: 1,
			Title:         "Read an execution",
			Description:   "Returns a Kestra execution's state, when it started and ended, its labels and the state of each task run.",
			Targets:       []pluginsdk.TargetKind{kindExecution},
			Params:        []pluginsdk.ToolParam{executionIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolListExecutions, Version: 1,
			Title:       "List a flow's recent executions",
			Description: "Returns a Kestra flow's most recent executions, newest first, with the state each is in.",
			Targets:     []pluginsdk.TargetKind{kindFlow},
			Params: []pluginsdk.ToolParam{
				namespaceParam, flowIDParam,
				{Name: "limit", Description: "How many executions to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxListLimit},
				{Name: "state", Description: "Only return executions in this state", Type: pluginsdk.ParamEnum, Enum: executionStates},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolExecutionLogs, Version: 1,
			Title:       "Read an execution's logs",
			Description: "Returns the first log lines of a Kestra execution at a level or above, oldest first, each cut to 1,000 characters.",
			Targets:     []pluginsdk.TargetKind{kindExecution},
			Params: []pluginsdk.ToolParam{
				executionIDParam,
				{Name: "min_level", Description: "Lowest level to return. Defaults to WARN", Type: pluginsdk.ParamEnum, Enum: logLevels},
				{Name: "limit", Description: "How many lines to return. Defaults to 50", Type: pluginsdk.ParamInt, Min: 1, Max: maxLogLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolTriggerExecution, Version: 1,
			Title:       "Start a flow",
			Description: "Starts an execution of a Kestra flow's current revision with the given inputs, checked against the types the flow declares and by Kestra itself. Refused while the flow is disabled.",
			Targets:     []pluginsdk.TargetKind{kindFlow},
			Params: []pluginsdk.ToolParam{
				namespaceParam, flowIDParam,
				{Name: "inputs", Description: "Inputs as a JSON object of input ID to value, such as {\"limit\": 10}. Inputs left out take their defaults. FILE, SECRET, YAML, ION and FORM inputs cannot be set", Type: pluginsdk.ParamString, MaxLength: maxInputsLength},
			},
			// The execution runs whatever the flow does, which nothing can take back.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolKillExecution, Version: 1,
			Title:         "Kill an execution",
			Description:   "Kills a Kestra execution that is still going, and the subflow executions it started. Refused once the execution has ended.",
			Targets:       []pluginsdk.TargetKind{kindExecution},
			Params:        []pluginsdk.ToolParam{executionIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolRestartExecution, Version: 1,
			Title:       "Restart a failed execution",
			Description: "Restarts a failed Kestra execution from its failed tasks, as the same execution. Refused unless the execution failed.",
			Targets:     []pluginsdk.TargetKind{kindExecution},
			Params:      []pluginsdk.ToolParam{executionIDParam},
			// The execution re-runs the tasks it was already meant to run and ends as it would have.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolDisableFlow, Version: 1,
			Title:         "Disable a flow",
			Description:   "Disables a Kestra flow so its triggers start no executions, as a new revision of the flow. Undone by enabling it.",
			Targets:       []pluginsdk.TargetKind{kindFlow},
			Params:        []pluginsdk.ToolParam{namespaceParam, flowIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEnableFlow,
		},
		{
			Name: toolEnableFlow, Version: 1,
			Title:         "Enable a flow",
			Description:   "Enables a disabled Kestra flow so its triggers start executions again, as a new revision of the flow. Undone by disabling it.",
			Targets:       []pluginsdk.TargetKind{kindFlow},
			Params:        []pluginsdk.ToolParam{namespaceParam, flowIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDisableFlow,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// errRefused is a tool that cannot run against the object as it is, such as killing an execution that has ended.
var errRefused = errors.New("refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// errStale is returned when the object has moved on since its tool was planned.
var errStale = errors.New("the object has changed since the tool was planned; plan it again")

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, c, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, c, req)
	return result, wireError(err)
}

func (s *Source) toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig) (*client, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	return s.client(ctx, config), nil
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
	case errors.As(err, &ae) && ae.Status == http.StatusConflict:
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error)
}

func flowTarget(ns, id string) string  { return "flow/" + ns + "/" + id }
func executionTarget(id string) string { return "execution/" + id }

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

// executionFingerprint is what kill and restart look at: a state change since the plan means it is stale.
func executionFingerprint(e *execution) map[string]any {
	return map[string]any{"state": e.State.Current, "transitions": len(e.State.Histories)}
}

func plan(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolTriggerExecution:
		return planTrigger(ctx, c, req)
	case toolDisableFlow, toolEnableFlow:
		return planDisable(ctx, c, req)
	case toolKillExecution, toolRestartExecution:
		return planExecutionAction(ctx, c, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func planTrigger(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, id := req.StringParam("namespace"), req.StringParam("flow_id")
	if !writable(c.writable, ns, id) {
		return nil, errNotAllowed(ns, id)
	}
	f, err := c.getFlow(ctx, ns, id)
	if err != nil {
		return nil, fmt.Errorf("reading Kestra flow %s/%s: %w", ns, id, err)
	}
	label := fmt.Sprintf("Kestra flow %s/%s", f.Namespace, f.ID)
	if f.Disabled {
		return nil, refuse("%s is disabled; enable it first", label)
	}
	form, err := parseInputs(req.StringParam("inputs"), f.Inputs)
	if err != nil {
		return nil, err
	}
	// Kestra's own check catches what the declared types do not say, such as a validator pattern or a dependent input.
	v, err := c.validateInputs(ctx, f.Namespace, f.ID, form)
	if err != nil {
		return nil, fmt.Errorf("checking the inputs of %s: %w", label, err)
	}
	if problems := validationProblems(v); len(problems) > 0 {
		return nil, refuse("Kestra refused the inputs of %s: %v", label, problems)
	}
	var warnings []string
	resolved := map[string]any{}
	for _, in := range v.Inputs {
		if in.Enabled {
			resolved[in.Input.ID] = in.Value
		}
	}
	for _, chk := range v.Checks {
		if chk.Message != "" {
			warnings = append(warnings, "flow check: "+clean(chk.Message))
		}
	}
	state := map[string]any{"revision": f.Revision, "disabled": f.Disabled, "inputs": form}
	summary := fmt.Sprintf("Start an execution of %s at revision %d", label, f.Revision)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: flowTarget(f.Namespace, f.ID), TargetKind: kindFlow,
			Summary:      summary,
			After:        raw(map[string]any{"revision": f.Revision, "inputs": resolved}),
			Precondition: precondition(state),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
			e, err := c.createExecution(ctx, f.Namespace, f.ID, f.Revision, form, stampLabels(req))
			if err != nil {
				return nil, fmt.Errorf("starting %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: flowTarget(f.Namespace, f.ID), TargetKind: kindFlow,
				Summary:  fmt.Sprintf("Started execution %s of %s", e.ID, label),
				After:    raw(map[string]any{"execution_id": e.ID, "state": e.State.Current, "revision": e.FlowRevision}),
				Warnings: warnings,
			}, nil
		},
	}, nil
}

// stampLabels marks an execution with the task run and the actor that started it, so it can be traced back from Kestra.
func stampLabels(req pluginsdk.ToolRequest) []string {
	out := []string{"marmot.origin:" + req.Origin}
	if req.Identity != "" {
		out = append(out, "marmot.identity:"+req.Identity)
	}
	return out
}

func planDisable(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, id := req.StringParam("namespace"), req.StringParam("flow_id")
	if !writable(c.writable, ns, id) {
		return nil, errNotAllowed(ns, id)
	}
	f, err := c.getFlow(ctx, ns, id)
	if err != nil {
		return nil, fmt.Errorf("reading Kestra flow %s/%s: %w", ns, id, err)
	}
	label := fmt.Sprintf("Kestra flow %s/%s", f.Namespace, f.ID)
	disable := req.Tool == toolDisableFlow
	if f.Disabled == disable {
		word := "enabled"
		if disable {
			word = "disabled"
		}
		return nil, refuse("%s is already %s", label, word)
	}
	undo, summary := toolEnableFlow, fmt.Sprintf("Disable %s so its triggers start no executions", label)
	if !disable {
		undo, summary = toolDisableFlow, fmt.Sprintf("Enable %s", label)
	}
	warnings := []string{"Kestra saves the change as a new revision of the flow"}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: flowTarget(f.Namespace, f.ID), TargetKind: kindFlow,
			Summary:      summary,
			Before:       raw(map[string]any{"disabled": f.Disabled}),
			After:        raw(map[string]any{"disabled": disable}),
			Diff:         fmt.Sprintf("- disabled: %t\n+ disabled: %t\n", f.Disabled, disable),
			Precondition: precondition(map[string]any{"revision": f.Revision, "disabled": f.Disabled}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context, _ pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
			if err := c.setFlowDisabled(ctx, f.Namespace, f.ID, disable); err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: flowTarget(f.Namespace, f.ID), TargetKind: kindFlow,
				Summary: summary,
				Before:  raw(map[string]any{"disabled": f.Disabled}),
				After:   raw(map[string]any{"disabled": disable}),
				Undo:    &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"namespace": f.Namespace, "flow_id": f.ID}},
			}, nil
		},
	}, nil
}

func planExecutionAction(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*toolPlan, error) {
	id := req.StringParam("execution_id")
	e, err := c.getExecution(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Kestra execution %s: %w", id, err)
	}
	if !writable(c.writable, e.Namespace, e.FlowID) {
		return nil, errNotAllowed(e.Namespace, e.FlowID)
	}
	label := fmt.Sprintf("execution %s of Kestra flow %s/%s", e.ID, e.Namespace, e.FlowID)
	target := executionTarget(e.ID)
	before := raw(map[string]any{"state": e.State.Current})

	if req.Tool == toolKillExecution {
		if !slices.Contains(killableStates, e.State.Current) {
			return nil, refuse("%s is %s and has nothing left to kill", label, e.State.Current)
		}
		summary := fmt.Sprintf("Kill %s and the subflow executions it started", label)
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindExecution, Summary: summary,
				Before: before, After: raw(map[string]any{"state": "KILLED"}),
				Precondition: precondition(executionFingerprint(e)),
			},
			apply: func(ctx context.Context, _ pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
				if err := c.killExecution(ctx, e.ID); err != nil {
					return nil, fmt.Errorf("killing %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{Target: target, TargetKind: kindExecution, Summary: summary, Before: before, After: raw(map[string]any{"state": "KILLING"})}, nil
			},
		}, nil
	}

	if e.State.Current != "FAILED" {
		return nil, refuse("%s is %s; only a failed execution is restarted", label, e.State.Current)
	}
	summary := fmt.Sprintf("Restart %s from its failed tasks", label)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindExecution, Summary: summary,
			Before: before, After: raw(map[string]any{"state": "RESTARTED"}),
			Precondition: precondition(executionFingerprint(e)),
		},
		apply: func(ctx context.Context, _ pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
			restarted, err := c.restartExecution(ctx, e.ID)
			if err != nil {
				return nil, fmt.Errorf("restarting %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindExecution, Summary: summary, Before: before,
				After: raw(map[string]any{"state": restarted.State.Current, "execution_id": restarted.ID}),
			}, nil
		},
	}, nil
}

func execute(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolGetExecution:
		return readExecution(ctx, c, req.StringParam("execution_id"))
	case toolListExecutions:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultListLimit
		}
		return readExecutions(ctx, c, req.StringParam("namespace"), req.StringParam("flow_id"), req.StringParam("state"), int(limit))
	case toolExecutionLogs:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultLogLimit
		}
		level := req.StringParam("min_level")
		if level == "" {
			level = "WARN"
		}
		return readLogs(ctx, c, req.StringParam("execution_id"), level, int(limit))
	}

	// A write: plan again against the object as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Kestra tool")
	return p.apply(ctx, req)
}

func readExecution(ctx context.Context, c *client, id string) (*pluginsdk.ToolResult, error) {
	e, err := c.getExecution(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Kestra execution %s: %w", id, err)
	}
	runs := []map[string]any{}
	for i, tr := range e.TaskRunList {
		if i == maxTaskRuns {
			break
		}
		r := map[string]any{"task_id": tr.TaskID, "state": tr.State.Current, "attempts": len(tr.Attempts), "start_date": tr.State.StartDate, "end_date": tr.State.EndDate}
		if tr.Value != "" {
			r["value"] = tr.Value
		}
		runs = append(runs, r)
	}
	inputNames := sortedKeys(e.Inputs)
	labelMap := map[string]string{}
	for _, l := range e.Labels {
		labelMap[l.Key] = l.Value
	}
	out, err := jsonOutput(map[string]any{
		"execution_id":   e.ID,
		"namespace":      e.Namespace,
		"flow_id":        e.FlowID,
		"flow_revision":  e.FlowRevision,
		"state":          e.State.Current,
		"start_date":     e.State.StartDate,
		"end_date":       e.State.EndDate,
		"duration":       e.State.Duration,
		"labels":         labelMap,
		"inputs":         inputNames,
		"task_runs":      runs,
		"task_run_count": len(e.TaskRunList),
		"original_id":    e.OriginalID,
		"parent_id":      e.ParentID,
	})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: executionTarget(e.ID), TargetKind: kindExecution,
		Summary: fmt.Sprintf("Execution %s of Kestra flow %s/%s is %s", e.ID, e.Namespace, e.FlowID, e.State.Current),
		Output:  out,
		// Labels and task run values are written by flows and their users.
		Untrusted: true,
	}, nil
}

func readExecutions(ctx context.Context, c *client, ns, flowID, state string, limit int) (*pluginsdk.ToolResult, error) {
	f := executionFilter{Namespace: ns, FlowID: flowID}
	if state != "" {
		f.States = []string{state}
	}
	execs, err := c.searchExecutions(ctx, f, limit)
	if err != nil {
		return nil, fmt.Errorf("listing the executions of Kestra flow %s/%s: %w", ns, flowID, err)
	}
	list := []map[string]any{}
	for _, e := range execs {
		// Older servers ignore filters they do not know, so the flow is checked here too.
		if e.Namespace != ns || e.FlowID != flowID || (state != "" && e.State.Current != state) {
			continue
		}
		list = append(list, map[string]any{
			"execution_id": e.ID, "state": e.State.Current, "flow_revision": e.FlowRevision,
			"start_date": e.State.StartDate, "end_date": e.State.EndDate, "duration": e.State.Duration,
		})
		if len(list) == limit {
			break
		}
	}
	out, err := jsonOutput(map[string]any{"namespace": ns, "flow_id": flowID, "executions": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: flowTarget(ns, flowID), TargetKind: kindFlow,
		Summary: fmt.Sprintf("Last %d executions of Kestra flow %s/%s", len(list), ns, flowID),
		Output:  out,
	}, nil
}

func readLogs(ctx context.Context, c *client, id, level string, limit int) (*pluginsdk.ToolResult, error) {
	entries, err := c.executionLogs(ctx, id, level, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the logs of Kestra execution %s: %w", id, err)
	}
	minRank := slices.Index(logLevels, level)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Timestamp < entries[j].Timestamp })
	lines := []map[string]any{}
	size, truncated := 0, false
	for _, e := range entries {
		if slices.Index(logLevels, e.Level) < minRank {
			continue
		}
		if len(lines) == limit {
			truncated = true
			break
		}
		msg := e.Message
		if utf8.RuneCountInString(msg) > maxLogMessage {
			msg = string([]rune(msg)[:maxLogMessage]) + "..."
		}
		line := map[string]any{"timestamp": e.Timestamp, "level": e.Level, "task_id": e.TaskID, "message": msg}
		encoded, _ := json.Marshal(line)
		if size+len(encoded) > maxLogOutput {
			truncated = true
			break
		}
		size += len(encoded)
		lines = append(lines, line)
	}
	if len(lines) == limit && len(entries) >= limit {
		truncated = true
	}
	out, err := jsonOutput(map[string]any{"execution_id": id, "min_level": level, "lines": lines, "truncated": truncated})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: executionTarget(id), TargetKind: kindExecution,
		Summary:   fmt.Sprintf("%d log lines of Kestra execution %s at %s or above", len(lines), id, level),
		Output:    out,
		Untrusted: true,
	}, nil
}
