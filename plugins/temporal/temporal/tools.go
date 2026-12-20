package temporal

import (
	"context"
	"errors"
	"fmt"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the credential itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Namespaces     []string `json:"namespaces,omitempty" label:"Namespaces tools may change" description:"Namespaces whose schedules and workflows tools may change. Empty allows no changes; reading needs no entry here."`
	AllowTerminate bool     `json:"allow_terminate,omitempty" label:"Allow terminating workflows" description:"Let tools terminate workflows, which stops them at once without running their cleanup. Off by default; cancelling stays allowed."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, ns := range c.Namespaces {
		if !namespacePattern.MatchString(ns) {
			return fmt.Errorf("tools.namespaces: %q is not a Temporal namespace name", ns)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(namespace string) bool {
	return slices.Contains(c.Namespaces, namespace)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindWorkflow  pluginsdk.TargetKind = "temporal/workflow"
	kindSchedule  pluginsdk.TargetKind = "temporal/schedule"
	kindNamespace pluginsdk.TargetKind = "temporal/namespace"
)

// Tool names.
const (
	toolDescribeWorkflow = "describe_workflow"
	toolListExecutions   = "list_workflow_executions"
	toolDescribeSchedule = "describe_schedule"
	toolTriggerSchedule  = "trigger_schedule"
	toolPauseSchedule    = "pause_schedule"
	toolUnpauseSchedule  = "unpause_schedule"
	toolCancelWorkflow   = "cancel_workflow"
	toolTerminate        = "terminate_workflow"
)

// Temporal's own default limit on workflow and schedule IDs.
const maxIDLength = 1000

// statusNames maps the status parameter to the names visibility queries take.
var statusNames = map[string]string{
	"running":          "Running",
	"completed":        "Completed",
	"failed":           "Failed",
	"canceled":         "Canceled",
	"terminated":       "Terminated",
	"continued_as_new": "ContinuedAsNew",
	"timed_out":        "TimedOut",
}

var statusEnum = []string{"running", "completed", "failed", "canceled", "terminated", "continued_as_new", "timed_out"}

var (
	namespaceParam = pluginsdk.ToolParam{
		Name: "namespace", Description: "Temporal namespace, such as orders", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: `[A-Za-z0-9][A-Za-z0-9._-]{0,254}`,
	}
	workflowIDParam = pluginsdk.ToolParam{
		Name: "workflow_id", Description: "Workflow ID", Type: pluginsdk.ParamString, Required: true, MaxLength: maxIDLength,
	}
	runIDParam = pluginsdk.ToolParam{
		Name: "run_id", Description: "Run ID of one execution. Defaults to the workflow's latest run", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: `[0-9A-Za-z-]{1,64}`,
	}
	scheduleIDParam = pluginsdk.ToolParam{
		Name: "schedule_id", Description: "Schedule ID", Type: pluginsdk.ParamString, Required: true, MaxLength: maxIDLength,
	}
	reasonParam = pluginsdk.ToolParam{
		Name: "reason", Description: "Why, recorded in Temporal with the task run that asked", Type: pluginsdk.ParamString, Required: true, MaxLength: 512,
	}
	noteParam = pluginsdk.ToolParam{
		Name: "reason", Description: "Why, kept as the schedule's notes with the task run that asked", Type: pluginsdk.ParamString, MaxLength: 512,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes trigger, pause and unpause schedules and cancel or terminate workflow executions, each only in a namespace the runner allows; terminating also needs the runner's opt-in. None creates, updates or deletes a schedule, starts a workflow outside a schedule, signals a workflow or changes a namespace. The reads, at the end, return executions and schedules and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolTriggerSchedule,
			Version:     1,
			Title:       "Trigger a schedule now",
			Description: "Starts the schedule's workflow once now, outside its calendar, under the schedule's overlap policy. Works on a paused schedule too. The started workflow runs to its end: undo it by cancelling the workflow.",
			Targets:     []pluginsdk.TargetKind{kindSchedule},
			Params:      []pluginsdk.ToolParam{namespaceParam, scheduleIDParam},
			// Irreversible, so at least costly: the workflow it starts does real work, and cancelling it does not undo what it already did.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolPauseSchedule,
			Version:       1,
			Title:         "Pause a schedule",
			Description:   "Pauses a schedule so it starts no workflows until unpaused; running workflows carry on. The reason becomes the schedule's notes. Undone by unpausing it, though actions due meanwhile run only if they fall inside the catch-up window.",
			Targets:       []pluginsdk.TargetKind{kindSchedule},
			Params:        []pluginsdk.ToolParam{namespaceParam, scheduleIDParam, noteParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnpauseSchedule,
		},
		{
			Name:          toolUnpauseSchedule,
			Version:       1,
			Title:         "Unpause a schedule",
			Description:   "Unpauses a paused schedule so it starts workflows on its calendar again. Undone by pausing it.",
			Targets:       []pluginsdk.TargetKind{kindSchedule},
			Params:        []pluginsdk.ToolParam{namespaceParam, scheduleIDParam, noteParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolPauseSchedule,
		},
		{
			Name:        toolCancelWorkflow,
			Version:     1,
			Title:       "Cancel a workflow",
			Description: "Asks a running workflow execution to cancel. The workflow's own code decides what cancelling means and can run cleanup first, or ignore the request. A cancelled workflow cannot be resumed.",
			Targets:     []pluginsdk.TargetKind{kindWorkflow},
			Params:      []pluginsdk.ToolParam{namespaceParam, workflowIDParam, runIDParam, reasonParam},
			// Irreversible: once the workflow has acted on the request, nothing restores it.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolTerminate,
			Version:     1,
			Title:       "Terminate a workflow",
			Description: "Stops a running workflow execution at once, without running any of its code: no cleanup, no compensation, and its activities are abandoned. Only when the runner allows terminating. Cannot be undone.",
			Targets:     []pluginsdk.TargetKind{kindWorkflow},
			Params:      []pluginsdk.ToolParam{namespaceParam, workflowIDParam, runIDParam, reasonParam},
			// Destructive: a workflow stopped halfway can leave the systems it was changing in a state its code never meant.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskDestructive,
		},
		{
			Name:          toolDescribeWorkflow,
			Version:       1,
			Title:         "Read a workflow execution",
			Description:   "Returns one workflow execution: type, status, task queue, times, history length, parent, and its pending activities with their attempts and last failure, and pending child workflows. Failure messages are text the workflow's code wrote.",
			Targets:       []pluginsdk.TargetKind{kindWorkflow},
			Params:        []pluginsdk.ToolParam{namespaceParam, workflowIDParam, runIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListExecutions,
			Version:     1,
			Title:       "List recent executions of a workflow type",
			Description: "Returns the most recent executions of a workflow type, running ones first: workflow and run ID, status, task queue and start and close times. Workflow IDs are text the workflows' starters chose.",
			Targets:     []pluginsdk.TargetKind{kindNamespace},
			Params: []pluginsdk.ToolParam{
				namespaceParam,
				{Name: "workflow_type", Description: "Workflow type name", Type: pluginsdk.ParamString, Required: true, MaxLength: maxIDLength},
				{Name: "status", Description: "Only executions with this status", Type: pluginsdk.ParamEnum, Enum: statusEnum},
				{Name: "limit", Description: "Most executions to return. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: 100},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolDescribeSchedule,
			Version:       1,
			Title:         "Read a schedule",
			Description:   "Returns one schedule: when it fires, the workflow it starts, whether it is paused and why, its overlap policy, its recent and next actions and the workflows it has running. Notes are text people wrote.",
			Targets:       []pluginsdk.TargetKind{kindSchedule},
			Params:        []pluginsdk.ToolParam{namespaceParam, scheduleIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := newEngine(ctx, rawConfig, req)
	if err != nil {
		return nil, err
	}
	defer e.close()
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := newEngine(ctx, rawConfig, req)
	if err != nil {
		return nil, err
	}
	defer e.close()
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a namespace the runner's config does not let tools change or read.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as cancelling a closed workflow.
	ErrState = errors.New("not in a state that allows this")
	// ErrTerminateOff refuses terminate_workflow unless the runner opted in.
	ErrTerminateOff = errors.New("terminating workflows is off: allow it in the tools settings, or cancel the workflow instead")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrTerminateOff):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}
