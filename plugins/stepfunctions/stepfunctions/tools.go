package stepfunctions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	evtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	schtypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the AWS principal may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	StateMachines []string `json:"state_machines,omitempty" label:"State machines" description:"State machines whose executions tools may start, stop and redrive, by name or ARN. Empty allows none"`
	Rules         []string `json:"rules,omitempty" label:"EventBridge rules" description:"Rules that tools may enable and disable, as bus/rule, or the rule name alone for the default bus. Empty allows none"`
	Schedules     []string `json:"schedules,omitempty" label:"EventBridge schedules" description:"Schedules that tools may enable and disable, as group/schedule, or the schedule name alone for the default group. Empty allows none"`
}

// allowsStateMachine reports whether a state machine, by ARN, is one tools may change.
func (c ToolsConfig) allowsStateMachine(smARN string) bool {
	name := smARN
	if i := strings.LastIndex(smARN, ":stateMachine:"); i >= 0 {
		name, _, _ = strings.Cut(smARN[i+len(":stateMachine:"):], ":")
	}
	return slices.Contains(c.StateMachines, smARN) || slices.Contains(c.StateMachines, name)
}

// allowsIn reports whether container/name is in list, where a bare name stands for the default container.
func allowsIn(list []string, container, fallback, name string) bool {
	return slices.Contains(list, container+"/"+name) || (container == fallback && slices.Contains(list, name))
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindStateMachine pluginsdk.TargetKind = "stepfunctions/statemachine"
	kindExecution    pluginsdk.TargetKind = "stepfunctions/execution"
	kindRule         pluginsdk.TargetKind = "eventbridge/rule"
	kindSchedule     pluginsdk.TargetKind = "eventbridge/schedule"
)

// Tool names.
const (
	toolDescribeExecution = "describe_execution"
	toolListExecutions    = "list_executions"
	toolExecutionHistory  = "get_execution_history"
	toolStartExecution    = "start_execution"
	toolStopExecution     = "stop_execution"
	toolRedriveExecution  = "redrive_execution"
	toolEnableRule        = "enable_rule"
	toolDisableRule       = "disable_rule"
	toolEnableSchedule    = "enable_schedule"
	toolDisableSchedule   = "disable_schedule"
)

const (
	defaultExecutionLimit = 10
	maxExecutionLimit     = 50
	defaultHistoryLimit   = 25
	maxHistoryLimit       = 100
	// maxInputBytes caps an execution's input. AWS takes up to 256 KiB; a task that needs more is not starting a workflow by hand.
	maxInputBytes = 32 << 10
	// maxCauseBytes caps the error causes a read returns, which carry text from the failed task.
	maxCauseBytes = 2048
	defaultBus    = "default"
	defaultGroup  = "default"
)

var (
	// The ARN patterns accept only Step Functions ARNs in their documented shape, so a value can never name another service or carry anything else.
	stateMachineARNParam = pluginsdk.ToolParam{
		Name: "state_machine_arn", Description: "ARN of the state machine, as its state_machine_arn metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256, Pattern: `arn:aws[a-z-]*:states:[a-z0-9-]+:[0-9]{12}:stateMachine:[A-Za-z0-9_-]{1,80}`,
	}
	executionARNParam = pluginsdk.ToolParam{
		Name: "execution_arn", Description: "ARN of a standard workflow execution", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256, Pattern: `arn:aws[a-z-]*:states:[a-z0-9-]+:[0-9]{12}:execution:[A-Za-z0-9_-]{1,80}:[^\s:/]{1,80}`,
	}
	eventBusParam = pluginsdk.ToolParam{
		Name: "event_bus", Description: "Event bus the rule is on, as the rule's event_bus metadata shows. Defaults to the default bus", Type: pluginsdk.ParamString,
		MaxLength: 256, Pattern: `[A-Za-z0-9._/-]{1,256}`,
	}
	ruleNameParam = pluginsdk.ToolParam{
		Name: "rule_name", Description: "Name of the rule", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9._-]{1,64}`,
	}
	groupParam = pluginsdk.ToolParam{
		Name: "group", Description: "Schedule group, as the schedule's group metadata shows. Defaults to the default group", Type: pluginsdk.ParamString,
		MaxLength: 64, Pattern: `[A-Za-z0-9._-]{1,64}`,
	}
	scheduleNameParam = pluginsdk.ToolParam{
		Name: "schedule_name", Description: "Name of the schedule", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9._-]{1,64}`,
	}
	executionStatuses = []string{"RUNNING", "SUCCEEDED", "FAILED", "TIMED_OUT", "ABORTED", "PENDING_REDRIVE"}
)

// ToolSpecs is the plugin's tool manifest. The reads return an execution, a state machine's recent executions and an execution's history, never execution input or output. Each write changes one existing execution, rule or schedule that the runner's tools config names, through one fixed AWS call: none creates, deletes or redefines anything.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolDescribeExecution, Version: 1,
			Title:         "Read an execution",
			Description:   "Returns a Step Functions execution's status, when it started and stopped, and the error and cause it failed with. Input and output are left out; only their sizes are shown.",
			Targets:       []pluginsdk.TargetKind{kindExecution},
			Params:        []pluginsdk.ToolParam{executionARNParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolListExecutions, Version: 1,
			Title:       "List a state machine's executions",
			Description: "Returns a state machine's most recent executions, newest first, with how each ended.",
			Targets:     []pluginsdk.TargetKind{kindStateMachine},
			Params: []pluginsdk.ToolParam{
				stateMachineARNParam,
				{Name: "status", Description: "Only executions with this status", Type: pluginsdk.ParamEnum, Enum: executionStatuses},
				{Name: "limit", Description: "How many executions to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxExecutionLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolExecutionHistory, Version: 1,
			Title:       "Read an execution's history",
			Description: "Returns an execution's most recent history events, newest first: the states it entered and left, the tasks it ran and the errors it met. Event input and output are left out.",
			Targets:     []pluginsdk.TargetKind{kindExecution},
			Params: []pluginsdk.ToolParam{
				executionARNParam,
				{Name: "limit", Description: "How many events to return. Defaults to 25", Type: pluginsdk.ParamInt, Min: 1, Max: maxHistoryLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolStartExecution, Version: 1,
			Title:       "Start an execution",
			Description: "Starts one execution of an active state machine with a JSON object as its input, as its schedule or a caller would. A standard workflow keeps execution names, so a start under a name it already used is refused rather than run twice.",
			Targets:     []pluginsdk.TargetKind{kindStateMachine},
			Params: []pluginsdk.ToolParam{
				stateMachineARNParam,
				{Name: "input", Description: "The execution's input, a JSON object of at most 32 KiB. Defaults to {}", Type: pluginsdk.ParamString, MaxLength: maxInputBytes, Multiline: true},
				{Name: "name", Description: "Name for the execution. Defaults to one made from the task run and the input", Type: pluginsdk.ParamString, MaxLength: 80, Pattern: `[A-Za-z0-9_-]{1,80}`},
			},
			// One run of a workflow its schedule or callers start anyway; it ends by itself and leaves the state machine as it was.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolStopExecution, Version: 1,
			Title:       "Stop an execution",
			Description: "Stops a running execution, which ends as aborted. The steps it skipped do not run, and the stop names the task run that asked for it.",
			Targets:     []pluginsdk.TargetKind{kindExecution},
			Params: []pluginsdk.ToolParam{
				executionARNParam,
				{Name: "reason", Description: "Why the execution is stopped, recorded in its cause", Type: pluginsdk.ParamString, MaxLength: 256},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolRedriveExecution, Version: 1,
			Title:       "Redrive an execution",
			Description: "Restarts a failed, timed out or aborted standard workflow execution from the step that did not succeed, when AWS says it can be redriven. Steps run again with their side effects.",
			Targets:     []pluginsdk.TargetKind{kindExecution},
			Params:      []pluginsdk.ToolParam{executionARNParam},
			// The redriven steps run again for real; nothing takes them back.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolEnableRule, Version: 1,
			Title:         "Enable a rule",
			Description:   "Enables a disabled EventBridge rule that starts a state machine or Lambda function, so it starts them again; a rule managed by another AWS service is refused. Undone by disabling it.",
			Targets:       []pluginsdk.TargetKind{kindRule},
			Params:        []pluginsdk.ToolParam{eventBusParam, ruleNameParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDisableRule,
		},
		{
			Name: toolDisableRule, Version: 1,
			Title:         "Disable a rule",
			Description:   "Disables an EventBridge rule that starts a state machine or Lambda function, so it starts nothing until enabled; a rule managed by another AWS service is refused. Undone by enabling it.",
			Targets:       []pluginsdk.TargetKind{kindRule},
			Params:        []pluginsdk.ToolParam{eventBusParam, ruleNameParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEnableRule,
		},
		{
			Name: toolEnableSchedule, Version: 1,
			Title:         "Enable a schedule",
			Description:   "Enables a disabled EventBridge Scheduler schedule that starts a state machine or Lambda function. Undone by disabling it.",
			Targets:       []pluginsdk.TargetKind{kindSchedule},
			Params:        []pluginsdk.ToolParam{groupParam, scheduleNameParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDisableSchedule,
		},
		{
			Name: toolDisableSchedule, Version: 1,
			Title:         "Disable a schedule",
			Description:   "Disables an EventBridge Scheduler schedule that starts a state machine or Lambda function, so it starts nothing until enabled. Undone by enabling it.",
			Targets:       []pluginsdk.TargetKind{kindSchedule},
			Params:        []pluginsdk.ToolParam{groupParam, scheduleNameParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEnableSchedule,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errRefused is a tool that cannot run against the target as it is, such as stopping an execution that already ended.
	errRefused = errors.New("refused")
	// errStale is an execution whose target moved on since it was planned.
	errStale = errors.New("the target changed since the plan; plan the tool again")
	// errOutOfScope is a target the runner's tools config does not allow.
	errOutOfScope = errors.New("outside the tools scope")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, c, err := s.clientsFor(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, c, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, c, err := s.clientsFor(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, c, config, req)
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
	if errors.Is(err, errOutOfScope) {
		return status.Error(codes.PermissionDenied, err.Error())
	}
	if errors.Is(err, errStale) || errors.Is(err, errRefused) {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "ExecutionDoesNotExist", "StateMachineDoesNotExist", "ResourceNotFoundException", "ActivityDoesNotExist":
			return status.Error(codes.NotFound, err.Error())
		case "AccessDeniedException", "AccessDenied", "UnauthorizedOperation":
			return status.Error(codes.PermissionDenied, err.Error())
		case "ExecutionAlreadyExists", "ExecutionNotRedrivable", "ConflictException":
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw, as a digest of the fields the tool depends on.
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

func plan(ctx context.Context, c *clients, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolStartExecution:
		return planStart(ctx, c, config, req)
	case toolStopExecution:
		return planStop(ctx, c, config, req)
	case toolRedriveExecution:
		return planRedrive(ctx, c, config, req)
	case toolEnableRule, toolDisableRule:
		return planRule(ctx, c, config, req)
	case toolEnableSchedule, toolDisableSchedule:
		return planSchedule(ctx, c, config, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func execute(ctx context.Context, c *clients, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolDescribeExecution:
		return readExecution(ctx, c, req.StringParam("execution_arn"))
	case toolListExecutions:
		return readExecutions(ctx, c, req)
	case toolExecutionHistory:
		return readHistory(ctx, c, req)
	}
	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, config, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Step Functions tool")
	return p.apply(ctx)
}

// executionInput checks that an input is one JSON object and returns it.
func executionInput(input string) (string, error) {
	if strings.TrimSpace(input) == "" {
		return "{}", nil
	}
	dec := json.NewDecoder(strings.NewReader(input))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return "", refuse("the input must be a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", refuse("the input must be a single JSON object")
	}
	return input, nil
}

var nameUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// executionName names an execution after the task run that started it and its input, so the run shows in the console and a retried start of a standard workflow finds the execution it already started rather than starting a second one.
func executionName(origin, input string) string {
	run := nameUnsafe.ReplaceAllString(strings.TrimPrefix(origin, pluginsdk.TaskRunOrigin), "-")
	sum := sha256.Sum256([]byte(input))
	const prefix = "marmot-"
	suffix := "-" + hex.EncodeToString(sum[:4])
	if limit := 80 - len(prefix) - len(suffix); len(run) > limit {
		run = run[:limit]
	}
	return prefix + run + suffix
}

// executionARN builds the ARN a standard execution of a state machine gets for a name.
func executionARN(stateMachineARN, name string) string {
	return strings.Replace(stateMachineARN, ":stateMachine:", ":execution:", 1) + ":" + name
}

func notFound(err error) bool {
	var ae smithy.APIError
	return errors.As(err, &ae) && (ae.ErrorCode() == "ExecutionDoesNotExist" || ae.ErrorCode() == "ResourceNotFoundException")
}

func planStart(ctx context.Context, c *clients, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	smARN := req.StringParam("state_machine_arn")
	if !config.Tools.allowsStateMachine(smARN) {
		return nil, fmt.Errorf("state machine %s is %w: add it to tools.state_machines", smARN, errOutOfScope)
	}
	input, err := executionInput(req.StringParam("input"))
	if err != nil {
		return nil, err
	}
	sm, err := c.sfn.DescribeStateMachine(ctx, &sfn.DescribeStateMachineInput{StateMachineArn: aws.String(smARN)})
	if err != nil {
		return nil, fmt.Errorf("describing state machine %s: %w", smARN, err)
	}
	if sm.Status != sfntypes.StateMachineStatusActive {
		return nil, refuse("state machine %s is %s", smARN, sm.Status)
	}
	name := req.StringParam("name")
	if name == "" {
		name = executionName(req.Origin, input)
	}
	var warnings []string
	if sm.Type == sfntypes.StateMachineTypeExpress {
		warnings = append(warnings, "an express workflow does not keep execution names, so starting it again starts a second execution")
	} else {
		existing, err := c.sfn.DescribeExecution(ctx, &sfn.DescribeExecutionInput{ExecutionArn: aws.String(executionARN(smARN, name))})
		switch {
		case err == nil:
			return nil, refuse("state machine %s already has an execution named %s, which is %s", smARN, name, existing.Status)
		case !notFound(err):
			return nil, fmt.Errorf("checking for an execution named %s: %w", name, err)
		}
	}
	defSum := sha256.Sum256([]byte(aws.ToString(sm.Definition)))
	state := map[string]any{"status": sm.Status, "type": sm.Type, "role_arn": aws.ToString(sm.RoleArn), "revision_id": aws.ToString(sm.RevisionId), "definition": hex.EncodeToString(defSum[:])}
	summary := fmt.Sprintf("Start execution %s of state machine %s with %d bytes of input", name, aws.ToString(sm.Name), len(input))
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: smARN, TargetKind: kindStateMachine,
			Summary:      summary,
			After:        raw(map[string]any{"execution_name": name, "status": "RUNNING"}),
			Precondition: precondition(state),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			out, err := c.sfn.StartExecution(ctx, &sfn.StartExecutionInput{StateMachineArn: aws.String(smARN), Name: aws.String(name), Input: aws.String(input)})
			if err != nil {
				return nil, fmt.Errorf("starting state machine %s: %w", smARN, err)
			}
			return &pluginsdk.ToolResult{
				Target: smARN, TargetKind: kindStateMachine,
				Summary:  summary,
				After:    raw(map[string]any{"execution_arn": aws.ToString(out.ExecutionArn), "start_date": formatTime(out.StartDate)}),
				Warnings: warnings,
			}, nil
		},
	}, nil
}

// describeAllowedExecution reads an execution and refuses one whose state machine the tools config does not allow.
func describeAllowedExecution(ctx context.Context, c *clients, config *Config, exARN string) (*sfn.DescribeExecutionOutput, error) {
	ex, err := describeExecution(ctx, c, exARN)
	if err != nil {
		return nil, err
	}
	if smARN := aws.ToString(ex.StateMachineArn); !config.Tools.allowsStateMachine(smARN) {
		return nil, fmt.Errorf("execution %s belongs to state machine %s, which is %w: add it to tools.state_machines", exARN, smARN, errOutOfScope)
	}
	return ex, nil
}

func describeExecution(ctx context.Context, c *clients, executionARN string) (*sfn.DescribeExecutionOutput, error) {
	ex, err := c.sfn.DescribeExecution(ctx, &sfn.DescribeExecutionInput{ExecutionArn: aws.String(executionARN)})
	if err != nil {
		return nil, fmt.Errorf("describing execution %s: %w", executionARN, err)
	}
	return ex, nil
}

func planStop(ctx context.Context, c *clients, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	exARN := req.StringParam("execution_arn")
	ex, err := describeAllowedExecution(ctx, c, config, exARN)
	if err != nil {
		return nil, err
	}
	if ex.Status != sfntypes.ExecutionStatusRunning {
		return nil, refuse("execution %s is %s, not running", exARN, ex.Status)
	}
	cause := fmt.Sprintf("Stopped by %s from %s", req.Identity, req.Origin)
	if reason := req.StringParam("reason"); reason != "" {
		cause += ": " + reason
	}
	summary := fmt.Sprintf("Stop execution %s of %s", aws.ToString(ex.Name), aws.ToString(ex.StateMachineArn))
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: exARN, TargetKind: kindExecution,
			Summary:      summary,
			Before:       raw(map[string]any{"status": ex.Status}),
			After:        raw(map[string]any{"status": sfntypes.ExecutionStatusAborted}),
			Diff:         fmt.Sprintf("- status: %s\n+ status: %s\n", ex.Status, sfntypes.ExecutionStatusAborted),
			Precondition: precondition(map[string]any{"status": ex.Status, "start_date": formatTime(ex.StartDate), "redrive_count": aws.ToInt32(ex.RedriveCount)}),
			Warnings:     []string{"the steps the execution has not reached will not run, and a stopped execution cannot be resumed except by redriving it"},
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			out, err := c.sfn.StopExecution(ctx, &sfn.StopExecutionInput{ExecutionArn: aws.String(exARN), Error: aws.String("Marmot.Stopped"), Cause: aws.String(cause)})
			if err != nil {
				return nil, fmt.Errorf("stopping execution %s: %w", exARN, err)
			}
			return &pluginsdk.ToolResult{
				Target: exARN, TargetKind: kindExecution,
				Summary: summary,
				Before:  raw(map[string]any{"status": ex.Status}),
				After:   raw(map[string]any{"status": sfntypes.ExecutionStatusAborted, "stop_date": formatTime(out.StopDate)}),
			}, nil
		},
	}, nil
}

var redrivable = []sfntypes.ExecutionStatus{sfntypes.ExecutionStatusFailed, sfntypes.ExecutionStatusTimedOut, sfntypes.ExecutionStatusAborted}

func planRedrive(ctx context.Context, c *clients, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	exARN := req.StringParam("execution_arn")
	ex, err := describeAllowedExecution(ctx, c, config, exARN)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(redrivable, ex.Status) {
		return nil, refuse("execution %s is %s; only failed, timed out or aborted executions can be redriven", exARN, ex.Status)
	}
	if ex.RedriveStatus != sfntypes.ExecutionRedriveStatusRedrivable {
		reason := aws.ToString(ex.RedriveStatusReason)
		if reason == "" {
			reason = string(ex.RedriveStatus)
		}
		return nil, refuse("AWS says execution %s cannot be redriven: %s", exARN, reason)
	}
	count := aws.ToInt32(ex.RedriveCount)
	// The client token makes a retried redrive of the same attempt one redrive.
	tokenSum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%d", req.Origin, exARN, count))
	token := hex.EncodeToString(tokenSum[:16])
	summary := fmt.Sprintf("Redrive execution %s of %s from the step that did not succeed", aws.ToString(ex.Name), aws.ToString(ex.StateMachineArn))
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: exARN, TargetKind: kindExecution,
			Summary:      summary,
			Before:       raw(map[string]any{"status": ex.Status, "redrive_count": count}),
			After:        raw(map[string]any{"status": sfntypes.ExecutionStatusRunning, "redrive_count": count + 1}),
			Precondition: precondition(map[string]any{"status": ex.Status, "redrive_count": count, "redrive_status": ex.RedriveStatus, "stop_date": formatTime(ex.StopDate)}),
			Warnings:     []string{"the steps that did not succeed run again, with their side effects"},
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			out, err := c.sfn.RedriveExecution(ctx, &sfn.RedriveExecutionInput{ExecutionArn: aws.String(exARN), ClientToken: aws.String(token)})
			if err != nil {
				return nil, fmt.Errorf("redriving execution %s: %w", exARN, err)
			}
			return &pluginsdk.ToolResult{
				Target: exARN, TargetKind: kindExecution,
				Summary: summary,
				Before:  raw(map[string]any{"status": ex.Status, "redrive_count": count}),
				After:   raw(map[string]any{"status": sfntypes.ExecutionStatusRunning, "redrive_date": formatTime(out.RedriveDate)}),
			}, nil
		},
	}, nil
}

// startsWorkflow reports whether a target ARN is a state machine or Lambda function, the targets this plugin catalogues rules and schedules for.
func startsWorkflow(targetARN string) bool {
	a, err := arn.Parse(targetARN)
	if err != nil {
		return false
	}
	return (a.Service == "states" && strings.HasPrefix(a.Resource, "stateMachine:")) || (a.Service == "lambda" && strings.HasPrefix(a.Resource, "function:"))
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func planRule(ctx context.Context, c *clients, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	bus, name := orDefault(req.StringParam("event_bus"), defaultBus), req.StringParam("rule_name")
	if !allowsIn(config.Tools.Rules, bus, defaultBus, name) {
		return nil, fmt.Errorf("rule %s on event bus %s is %w: add %s/%s to tools.rules", name, bus, errOutOfScope, bus, name)
	}
	enable := req.Tool == toolEnableRule
	rule, err := c.events.DescribeRule(ctx, &eventbridge.DescribeRuleInput{Name: aws.String(name), EventBusName: aws.String(bus)})
	if err != nil {
		return nil, fmt.Errorf("describing rule %s on event bus %s: %w", name, bus, err)
	}
	label := fmt.Sprintf("rule %s on event bus %s", name, bus)
	if by := aws.ToString(rule.ManagedBy); by != "" {
		return nil, refuse("%s is managed by %s and can only be changed there", label, by)
	}
	disabled := rule.State == evtypes.RuleStateDisabled
	if enable == !disabled {
		return nil, refuse("%s is already %s", label, rule.State)
	}
	targets, err := c.events.ListTargetsByRule(ctx, &eventbridge.ListTargetsByRuleInput{Rule: aws.String(name), EventBusName: aws.String(bus)})
	if err != nil {
		return nil, fmt.Errorf("listing the targets of %s: %w", label, err)
	}
	var targetARNs []string
	for _, t := range targets.Targets {
		targetARNs = append(targetARNs, aws.ToString(t.Arn))
	}
	if !slices.ContainsFunc(targetARNs, startsWorkflow) {
		return nil, refuse("%s starts no state machine or Lambda function", label)
	}
	slices.Sort(targetARNs)
	want, undo, verb := evtypes.RuleStateDisabled, toolEnableRule, "Disable"
	if enable {
		want, undo, verb = evtypes.RuleStateEnabled, toolDisableRule, "Enable"
	}
	summary := fmt.Sprintf("%s %s, which starts %s", verb, label, strings.Join(targetARNs, ", "))
	state := map[string]any{"state": rule.State, "schedule": aws.ToString(rule.ScheduleExpression), "pattern": aws.ToString(rule.EventPattern), "targets": targetARNs}
	target := "rule/" + bus + "/" + name
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindRule,
			Summary:      summary,
			Before:       raw(map[string]any{"state": rule.State}),
			After:        raw(map[string]any{"state": want}),
			Diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", rule.State, want),
			Precondition: precondition(state),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			var err error
			if enable {
				_, err = c.events.EnableRule(ctx, &eventbridge.EnableRuleInput{Name: aws.String(name), EventBusName: aws.String(bus)})
			} else {
				_, err = c.events.DisableRule(ctx, &eventbridge.DisableRuleInput{Name: aws.String(name), EventBusName: aws.String(bus)})
			}
			if err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindRule,
				Summary: summary,
				Before:  raw(map[string]any{"state": rule.State}),
				After:   raw(map[string]any{"state": want}),
				Undo:    &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"event_bus": bus, "rule_name": name}},
			}, nil
		},
	}, nil
}

func planSchedule(ctx context.Context, c *clients, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	group, name := orDefault(req.StringParam("group"), defaultGroup), req.StringParam("schedule_name")
	if !allowsIn(config.Tools.Schedules, group, defaultGroup, name) {
		return nil, fmt.Errorf("schedule %s in group %s is %w: add %s/%s to tools.schedules", name, group, errOutOfScope, group, name)
	}
	enable := req.Tool == toolEnableSchedule
	sc, err := c.scheduler.GetSchedule(ctx, &scheduler.GetScheduleInput{Name: aws.String(name), GroupName: aws.String(group)})
	if err != nil {
		return nil, fmt.Errorf("reading schedule %s in group %s: %w", name, group, err)
	}
	label := fmt.Sprintf("schedule %s in group %s", name, group)
	if sc.Target == nil || !startsWorkflow(aws.ToString(sc.Target.Arn)) {
		return nil, refuse("%s starts no state machine or Lambda function", label)
	}
	disabled := sc.State == schtypes.ScheduleStateDisabled
	if enable == !disabled {
		return nil, refuse("%s is already %s", label, sc.State)
	}
	want, undo, verb := schtypes.ScheduleStateDisabled, toolEnableSchedule, "Disable"
	if enable {
		want, undo, verb = schtypes.ScheduleStateEnabled, toolDisableSchedule, "Enable"
	}
	targetARN := aws.ToString(sc.Target.Arn)
	summary := fmt.Sprintf("%s %s, which starts %s", verb, label, targetARN)
	var warnings []string
	if enable && sc.EndDate != nil && sc.EndDate.Before(time.Now()) {
		warnings = append(warnings, "the schedule's end date has passed, so it will not run even when enabled")
	}
	state := map[string]any{"state": sc.State, "last_modified": formatTime(sc.LastModificationDate), "expression": aws.ToString(sc.ScheduleExpression), "target": targetARN}
	target := "schedule/" + group + "/" + name
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindSchedule,
			Summary:      summary,
			Before:       raw(map[string]any{"state": sc.State}),
			After:        raw(map[string]any{"state": want}),
			Diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", sc.State, want),
			Precondition: precondition(state),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if _, err := c.scheduler.UpdateSchedule(ctx, scheduleUpdate(sc, want)); err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindSchedule,
				Summary:  summary,
				Before:   raw(map[string]any{"state": sc.State}),
				After:    raw(map[string]any{"state": want}),
				Undo:     &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"group": group, "schedule_name": name}},
				Warnings: warnings,
			}, nil
		},
	}, nil
}

// scheduleUpdate is the schedule as it is with only its state changed. UpdateSchedule replaces the whole schedule, so every field is sent back; a field left out would be reset. A start date already past is left out, since AWS refuses one and it no longer limits anything.
func scheduleUpdate(sc *scheduler.GetScheduleOutput, state schtypes.ScheduleState) *scheduler.UpdateScheduleInput {
	in := &scheduler.UpdateScheduleInput{
		Name:                       sc.Name,
		GroupName:                  sc.GroupName,
		ScheduleExpression:         sc.ScheduleExpression,
		ScheduleExpressionTimezone: sc.ScheduleExpressionTimezone,
		FlexibleTimeWindow:         sc.FlexibleTimeWindow,
		Target:                     sc.Target,
		Description:                sc.Description,
		EndDate:                    sc.EndDate,
		KmsKeyArn:                  sc.KmsKeyArn,
		ActionAfterCompletion:      sc.ActionAfterCompletion,
		State:                      state,
	}
	if sc.StartDate != nil && sc.StartDate.After(time.Now()) {
		in.StartDate = sc.StartDate
	}
	return in
}

// capText cuts text from the watched system to n bytes on a rune boundary.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func jsonOutput(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encoding the tool output: %w", err)
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func readExecution(ctx context.Context, c *clients, exARN string) (*pluginsdk.ToolResult, error) {
	ex, err := describeExecution(ctx, c, exARN)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"execution_arn":     exARN,
		"state_machine_arn": aws.ToString(ex.StateMachineArn),
		"name":              aws.ToString(ex.Name),
		"status":            ex.Status,
		"start_date":        formatTime(ex.StartDate),
		"stop_date":         formatTime(ex.StopDate),
		"error":             aws.ToString(ex.Error),
		"cause":             capText(aws.ToString(ex.Cause), maxCauseBytes),
		"redrive_count":     aws.ToInt32(ex.RedriveCount),
		"redrive_status":    ex.RedriveStatus,
		"input_bytes":       len(aws.ToString(ex.Input)),
		"output_bytes":      len(aws.ToString(ex.Output)),
	}
	if r := aws.ToString(ex.RedriveStatusReason); r != "" {
		out["redrive_status_reason"] = r
	}
	data, err := jsonOutput(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: exARN, TargetKind: kindExecution,
		Summary: fmt.Sprintf("Execution %s is %s", aws.ToString(ex.Name), ex.Status),
		Output:  data,
		// The error and cause carry text from the tasks the execution ran.
		Untrusted: true,
	}, nil
}

func readExecutions(ctx context.Context, c *clients, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	smARN := req.StringParam("state_machine_arn")
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultExecutionLimit
	}
	in := &sfn.ListExecutionsInput{StateMachineArn: aws.String(smARN), MaxResults: int32(limit)}
	if st := req.StringParam("status"); st != "" {
		in.StatusFilter = sfntypes.ExecutionStatus(st)
	}
	out, err := c.sfn.ListExecutions(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("listing the executions of %s: %w", smARN, err)
	}
	items := out.Executions
	if len(items) > int(limit) {
		items = items[:limit]
	}
	list := make([]map[string]any, 0, len(items))
	for _, e := range items {
		list = append(list, map[string]any{
			"execution_arn": aws.ToString(e.ExecutionArn),
			"name":          aws.ToString(e.Name),
			"status":        e.Status,
			"start_date":    formatTime(e.StartDate),
			"stop_date":     formatTime(e.StopDate),
			"redrive_count": aws.ToInt32(e.RedriveCount),
		})
	}
	data, err := jsonOutput(map[string]any{"state_machine_arn": smARN, "executions": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: smARN, TargetKind: kindStateMachine,
		Summary: fmt.Sprintf("Last %d executions of %s", len(list), smARN),
		Output:  data,
		// Execution names are chosen by whoever started them.
		Untrusted: true,
	}, nil
}

// failure returns the error and cause an event carries, if it is a failure.
func failure(e sfntypes.HistoryEvent) (string, string) {
	switch {
	case e.ExecutionFailedEventDetails != nil:
		return aws.ToString(e.ExecutionFailedEventDetails.Error), aws.ToString(e.ExecutionFailedEventDetails.Cause)
	case e.ExecutionTimedOutEventDetails != nil:
		return aws.ToString(e.ExecutionTimedOutEventDetails.Error), aws.ToString(e.ExecutionTimedOutEventDetails.Cause)
	case e.ExecutionAbortedEventDetails != nil:
		return aws.ToString(e.ExecutionAbortedEventDetails.Error), aws.ToString(e.ExecutionAbortedEventDetails.Cause)
	case e.TaskFailedEventDetails != nil:
		return aws.ToString(e.TaskFailedEventDetails.Error), aws.ToString(e.TaskFailedEventDetails.Cause)
	case e.TaskTimedOutEventDetails != nil:
		return aws.ToString(e.TaskTimedOutEventDetails.Error), aws.ToString(e.TaskTimedOutEventDetails.Cause)
	case e.TaskStartFailedEventDetails != nil:
		return aws.ToString(e.TaskStartFailedEventDetails.Error), aws.ToString(e.TaskStartFailedEventDetails.Cause)
	case e.TaskSubmitFailedEventDetails != nil:
		return aws.ToString(e.TaskSubmitFailedEventDetails.Error), aws.ToString(e.TaskSubmitFailedEventDetails.Cause)
	case e.LambdaFunctionFailedEventDetails != nil:
		return aws.ToString(e.LambdaFunctionFailedEventDetails.Error), aws.ToString(e.LambdaFunctionFailedEventDetails.Cause)
	case e.LambdaFunctionTimedOutEventDetails != nil:
		return aws.ToString(e.LambdaFunctionTimedOutEventDetails.Error), aws.ToString(e.LambdaFunctionTimedOutEventDetails.Cause)
	case e.ActivityFailedEventDetails != nil:
		return aws.ToString(e.ActivityFailedEventDetails.Error), aws.ToString(e.ActivityFailedEventDetails.Cause)
	case e.ActivityTimedOutEventDetails != nil:
		return aws.ToString(e.ActivityTimedOutEventDetails.Error), aws.ToString(e.ActivityTimedOutEventDetails.Cause)
	case e.MapRunFailedEventDetails != nil:
		return aws.ToString(e.MapRunFailedEventDetails.Error), aws.ToString(e.MapRunFailedEventDetails.Cause)
	case e.EvaluationFailedEventDetails != nil:
		return aws.ToString(e.EvaluationFailedEventDetails.Error), aws.ToString(e.EvaluationFailedEventDetails.Cause)
	}
	return "", ""
}

func readHistory(ctx context.Context, c *clients, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	exARN := req.StringParam("execution_arn")
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultHistoryLimit
	}
	out, err := c.sfn.GetExecutionHistory(ctx, &sfn.GetExecutionHistoryInput{
		ExecutionArn: aws.String(exARN), MaxResults: int32(limit), ReverseOrder: true, IncludeExecutionData: aws.Bool(false),
	})
	if err != nil {
		return nil, fmt.Errorf("reading the history of %s: %w", exARN, err)
	}
	events := out.Events
	if len(events) > int(limit) {
		events = events[:limit]
	}
	list := make([]map[string]any, 0, len(events))
	for _, e := range events {
		item := map[string]any{"id": e.Id, "type": e.Type, "timestamp": formatTime(e.Timestamp)}
		switch {
		case e.StateEnteredEventDetails != nil:
			item["state"] = aws.ToString(e.StateEnteredEventDetails.Name)
		case e.StateExitedEventDetails != nil:
			item["state"] = aws.ToString(e.StateExitedEventDetails.Name)
		case e.TaskScheduledEventDetails != nil:
			item["resource"] = aws.ToString(e.TaskScheduledEventDetails.ResourceType) + ":" + aws.ToString(e.TaskScheduledEventDetails.Resource)
		}
		if errName, cause := failure(e); errName != "" || cause != "" {
			item["error"] = errName
			item["cause"] = capText(cause, 512)
		}
		list = append(list, item)
	}
	data, err := jsonOutput(map[string]any{"execution_arn": exARN, "events": list, "more": out.NextToken != nil})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: exARN, TargetKind: kindExecution,
		Summary:   fmt.Sprintf("Last %d history events of %s", len(list), exARN),
		Output:    data,
		Untrusted: true,
	}, nil
}
