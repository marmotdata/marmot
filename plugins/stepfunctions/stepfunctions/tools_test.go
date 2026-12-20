package stepfunctions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	evtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	schtypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	for _, read := range []string{toolDescribeExecution, toolListExecutions, toolExecutionHistory} {
		assert.True(t, byName[read].ReadOnly(), read)
	}
	assert.Equal(t, pluginsdk.RiskBounded, byName[toolStartExecution].Risk)
	assert.Equal(t, pluginsdk.ReversibilitySelfHealing, byName[toolStartExecution].Reversibility)
	for _, irreversible := range []string{toolStopExecution, toolRedriveExecution} {
		assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[irreversible].Reversibility, irreversible)
		assert.Equal(t, pluginsdk.RiskCostly, byName[irreversible].Risk, irreversible)
	}
	assert.Equal(t, toolDisableRule, byName[toolEnableRule].Inverse)
	assert.Equal(t, toolEnableRule, byName[toolDisableRule].Inverse)
	assert.Equal(t, toolDisableSchedule, byName[toolEnableSchedule].Inverse)
	assert.Equal(t, toolEnableSchedule, byName[toolDisableSchedule].Inverse)

	// The ARN parameters accept only the Step Functions shape.
	for _, bad := range []string{"arn:aws:lambda:us-east-1:123456789012:function:f", smARN("x") + "/../y", smARN("x") + " ; rm"} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolListExecutions, map[string]any{"state_machine_arn": bad}), true)
		assert.Error(t, err, bad)
	}
	// Input is capped before the plugin sees it.
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolStartExecution, map[string]any{"state_machine_arn": smARN("x"), "input": `{"a":"` + strings.Repeat("x", maxInputBytes) + `"}`}), false)
	assert.Error(t, err)
}

func TestExecutionInput(t *testing.T) {
	for _, ok := range []string{"", "{}", `{"a": [1, 2]}`, "{\n\t\"a\": 1\n}"} {
		_, err := executionInput(ok)
		assert.NoError(t, err, ok)
	}
	for _, bad := range []string{"[]", "null", "3", `"s"`, `{"a":1} {"b":2}`, `{"a":`} {
		_, err := executionInput(bad)
		assert.ErrorIs(t, err, errRefused, bad)
	}
}

func TestExecutionName(t *testing.T) {
	n := executionName(origin, "{}")
	assert.Regexp(t, `^marmot-5e1f0000-0000-4000-8000-000000000001-[0-9a-f]{8}$`, n)
	assert.Equal(t, n, executionName(origin, "{}"))
	assert.NotEqual(t, n, executionName(origin, `{"a":1}`))
	long := executionName(pluginsdk.TaskRunOrigin+strings.Repeat("a", 200), "{}")
	assert.LessOrEqual(t, len(long), 80)
}

func TestStartExecution(t *testing.T) {
	f := newFake()
	f.addMachine(t, "orders", orderDefinition())
	src := f.source()
	ctx := context.Background()
	req := toolReq(toolStartExecution, map[string]any{"state_machine_arn": smARN("orders"), "input": `{"order": 42}`})

	p, err := src.PlanTool(ctx, allowed(), req)
	require.NoError(t, err)
	assert.Empty(t, f.started, "a plan starts nothing")
	assert.Equal(t, kindStateMachine, p.TargetKind)
	name := executionName(origin, `{"order": 42}`)
	assert.Contains(t, p.Summary, name)

	req.Precondition = p.Precondition
	res, err := src.ExecuteTool(ctx, allowed(), req)
	require.NoError(t, err)
	require.Len(t, f.started, 1)
	assert.Equal(t, `{"order": 42}`, aws.ToString(f.started[0].Input))
	assert.Equal(t, name, aws.ToString(f.started[0].Name))
	assert.Contains(t, string(res.After), executionARN(smARN("orders"), name))

	// A state machine redefined since the plan is stale.
	f.machines[0].Definition = aws.String(`{"StartAt":"X","States":{"X":{"Type":"Pass","End":true}}}`)
	_, err = src.ExecuteTool(ctx, allowed(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Len(t, f.started, 1)

	// An execution of that name already existing is refused.
	f.executions[executionARN(smARN("orders"), "taken")] = &sfn.DescribeExecutionOutput{Status: sfntypes.ExecutionStatusSucceeded}
	_, err = src.PlanTool(ctx, allowed(), toolReq(toolStartExecution, map[string]any{"state_machine_arn": smARN("orders"), "name": "taken"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// An input that is not an object is refused before AWS is called.
	f.calls = nil
	_, err = src.PlanTool(ctx, allowed(), toolReq(toolStartExecution, map[string]any{"state_machine_arn": smARN("orders"), "input": "[1]"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.calls)

	_, err = src.PlanTool(ctx, allowed(), toolReq(toolStartExecution, map[string]any{"state_machine_arn": smARN("missing")}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func runningExecution(f *fake, name string) string {
	exARN := executionARN(smARN("orders"), name)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	f.executions[exARN] = &sfn.DescribeExecutionOutput{ExecutionArn: aws.String(exARN), StateMachineArn: aws.String(smARN("orders")), Name: aws.String(name), Status: sfntypes.ExecutionStatusRunning, StartDate: &start, Input: aws.String(`{"secret":"x"}`)}
	return exARN
}

func TestStopExecution(t *testing.T) {
	f := newFake()
	exARN := runningExecution(f, "e1")
	src := f.source()
	ctx := context.Background()
	req := toolReq(toolStopExecution, map[string]any{"execution_arn": exARN, "reason": "stuck"})
	p, err := src.PlanTool(ctx, allowed(), req)
	require.NoError(t, err)
	assert.Empty(t, f.stopped)
	req.Precondition = p.Precondition
	_, err = src.ExecuteTool(ctx, allowed(), req)
	require.NoError(t, err)
	require.Len(t, f.stopped, 1)
	assert.Equal(t, "Stopped by user:ada@example.com from "+origin+": stuck", aws.ToString(f.stopped[0].Cause))

	f.executions[exARN].Status = sfntypes.ExecutionStatusAborted
	_, err = src.ExecuteTool(ctx, allowed(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = src.PlanTool(ctx, allowed(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestRedriveExecution(t *testing.T) {
	f := newFake()
	exARN := runningExecution(f, "e1")
	ex := f.executions[exARN]
	ex.Status = sfntypes.ExecutionStatusFailed
	ex.RedriveStatus = sfntypes.ExecutionRedriveStatusNotRedrivable
	ex.RedriveStatusReason = aws.String("Execution is beyond the redrive period")
	src := f.source()
	ctx := context.Background()
	req := toolReq(toolRedriveExecution, map[string]any{"execution_arn": exARN})

	_, err := src.PlanTool(ctx, allowed(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "beyond the redrive period")

	ex.RedriveStatus = sfntypes.ExecutionRedriveStatusRedrivable
	p, err := src.PlanTool(ctx, allowed(), req)
	require.NoError(t, err)
	req.Precondition = p.Precondition
	_, err = src.ExecuteTool(ctx, allowed(), req)
	require.NoError(t, err)
	require.Len(t, f.redriven, 1)
	assert.Len(t, aws.ToString(f.redriven[0].ClientToken), 32)

	// A redrive that happened meanwhile makes the plan stale.
	ex.RedriveCount = aws.Int32(1)
	_, err = src.ExecuteTool(ctx, allowed(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	ex.Status = sfntypes.ExecutionStatusSucceeded
	_, err = src.PlanTool(ctx, allowed(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestRuleTools(t *testing.T) {
	f := newFake()
	f.addRule("default", "hourly", evtypes.RuleStateEnabled, smARN("orders"))
	f.addRule("default", "to-queue", evtypes.RuleStateEnabled, "arn:aws:sqs:us-east-1:123456789012:q")
	f.addRule("default", "managed", evtypes.RuleStateEnabled, smARN("orders"))
	f.rules["default"][2].ManagedBy = aws.String("states.amazonaws.com")
	src := f.source()
	ctx := context.Background()

	req := toolReq(toolDisableRule, map[string]any{"rule_name": "hourly"})
	p, err := src.PlanTool(ctx, allowed(), req)
	require.NoError(t, err)
	assert.Equal(t, "rule/default/hourly", p.Target)
	assert.Equal(t, evtypes.RuleStateEnabled, f.rules["default"][0].State, "a plan changes nothing")
	req.Precondition = p.Precondition
	res, err := src.ExecuteTool(ctx, allowed(), req)
	require.NoError(t, err)
	assert.Equal(t, evtypes.RuleStateDisabled, f.rules["default"][0].State)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolEnableRule, res.Undo.Tool)
	assert.Equal(t, map[string]any{"event_bus": "default", "rule_name": "hourly"}, res.Undo.Params)

	// The undo plans and runs.
	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	p, err = src.PlanTool(ctx, allowed(), undo)
	require.NoError(t, err)
	undo.Precondition = p.Precondition
	_, err = src.ExecuteTool(ctx, allowed(), undo)
	require.NoError(t, err)
	assert.Equal(t, evtypes.RuleStateEnabled, f.rules["default"][0].State)

	for _, name := range []string{"hourly", "to-queue", "managed"} {
		tool := toolDisableRule
		if name == "hourly" {
			tool = toolEnableRule // already enabled
		}
		_, err := src.PlanTool(ctx, allowed(), toolReq(tool, map[string]any{"rule_name": name}))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
	}
	_, err = src.PlanTool(ctx, allowed(), toolReq(toolDisableRule, map[string]any{"rule_name": "missing"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestScheduleTools(t *testing.T) {
	f := newFake()
	f.addSchedule("etl", "nightly", smARN("orders"), schtypes.ScheduleStateEnabled)
	past := time.Now().Add(-time.Hour)
	f.schedules["etl/nightly"].StartDate = &past
	f.schedules["etl/nightly"].KmsKeyArn = aws.String("arn:aws:kms:us-east-1:123456789012:key/k")
	src := f.source()
	ctx := context.Background()

	req := toolReq(toolDisableSchedule, map[string]any{"group": "etl", "schedule_name": "nightly"})
	p, err := src.PlanTool(ctx, allowed(), req)
	require.NoError(t, err)
	req.Precondition = p.Precondition
	res, err := src.ExecuteTool(ctx, allowed(), req)
	require.NoError(t, err)
	require.Len(t, f.updated, 1)
	up := f.updated[0]
	// Every field goes back unchanged but the state; a past start date is dropped.
	assert.Equal(t, schtypes.ScheduleStateDisabled, up.State)
	assert.Equal(t, "Europe/London", aws.ToString(up.ScheduleExpressionTimezone))
	assert.Equal(t, "cron(0 2 * * ? *)", aws.ToString(up.ScheduleExpression))
	assert.Equal(t, "Nightly run", aws.ToString(up.Description))
	assert.Equal(t, "{}", aws.ToString(up.Target.Input))
	assert.Equal(t, "arn:aws:kms:us-east-1:123456789012:key/k", aws.ToString(up.KmsKeyArn))
	assert.Nil(t, up.StartDate)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolEnableSchedule, res.Undo.Tool)

	// The schedule changed since the plan (its modification time moved), so running the same plan again is stale.
	_, err = src.ExecuteTool(ctx, allowed(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	f.addSchedule("default", "to-queue", "arn:aws:sqs:us-east-1:123456789012:q", schtypes.ScheduleStateEnabled)
	_, err = src.PlanTool(ctx, allowed(), toolReq(toolDisableSchedule, map[string]any{"schedule_name": "to-queue"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestReadTools(t *testing.T) {
	f := newFake()
	exARN := runningExecution(f, "e1")
	ex := f.executions[exARN]
	ex.Status = sfntypes.ExecutionStatusFailed
	ex.Error = aws.String("States.TaskFailed")
	ex.Cause = aws.String(strings.Repeat("c", 5000))
	stop := time.Date(2026, 12, 1, 0, 5, 0, 0, time.UTC)
	ex.StopDate = &stop
	f.history[exARN] = []sfntypes.HistoryEvent{
		{Id: 3, Type: sfntypes.HistoryEventTypeTaskFailed, TaskFailedEventDetails: &sfntypes.TaskFailedEventDetails{Error: aws.String("Boom"), Cause: aws.String("bad")}},
		{Id: 2, Type: sfntypes.HistoryEventTypeTaskStateEntered, StateEnteredEventDetails: &sfntypes.StateEnteredEventDetails{Name: aws.String("Enrich"), Input: aws.String(`{"secret":"x"}`)}},
		{Id: 1, Type: sfntypes.HistoryEventTypeExecutionStarted},
	}
	src := f.source()
	ctx := context.Background()

	res, err := src.ExecuteTool(ctx, allowed(), toolReq(toolDescribeExecution, map[string]any{"execution_arn": exARN}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "FAILED", out["status"])
	assert.Equal(t, "States.TaskFailed", out["error"])
	assert.LessOrEqual(t, len(out["cause"].(string)), maxCauseBytes+4)
	assert.EqualValues(t, len(`{"secret":"x"}`), out["input_bytes"])
	assert.NotContains(t, string(res.Output), "secret", "input is never returned")

	res, err = src.ExecuteTool(ctx, allowed(), toolReq(toolListExecutions, map[string]any{"state_machine_arn": smARN("orders"), "status": "FAILED"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Len(t, out["executions"], 1)

	res, err = src.ExecuteTool(ctx, allowed(), toolReq(toolExecutionHistory, map[string]any{"execution_arn": exARN, "limit": 2}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	events := out["events"].([]any)
	require.Len(t, events, 2)
	assert.Equal(t, "Boom", events[0].(map[string]any)["error"])
	assert.Equal(t, "Enrich", events[1].(map[string]any)["state"])
	assert.Equal(t, true, out["more"])
	assert.NotContains(t, string(res.Output), "secret")
	assert.True(t, called(f, "GetExecutionHistory"))

	_, err = src.ExecuteTool(ctx, allowed(), toolReq(toolDescribeExecution, map[string]any{"execution_arn": executionARN(smARN("orders"), "nope")}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// allowed is a config whose tools config names everything the tool tests change.
func allowed() pluginsdk.RawConfig {
	return baseConfig(map[string]any{"tools": map[string]any{
		"state_machines": []any{"orders", smARN("missing")},
		"rules":          []any{"hourly", "default/to-queue", "managed", "missing"},
		"schedules":      []any{"etl/nightly", "to-queue"},
	}})
}

// Without an entry in the tools config no write plans, and nothing reaches AWS; reads need no entry.
func TestToolsScope(t *testing.T) {
	f := newFake()
	f.addMachine(t, "orders", orderDefinition())
	exARN := runningExecution(f, "e1")
	f.addRule("orders", "on-order", evtypes.RuleStateEnabled, smARN("orders"))
	f.addSchedule("etl", "nightly", smARN("orders"), schtypes.ScheduleStateEnabled)
	src := f.source()
	ctx := context.Background()

	denied := []pluginsdk.ToolRequest{
		toolReq(toolStartExecution, map[string]any{"state_machine_arn": smARN("orders")}),
		toolReq(toolDisableRule, map[string]any{"event_bus": "orders", "rule_name": "on-order"}),
		toolReq(toolDisableSchedule, map[string]any{"group": "etl", "schedule_name": "nightly"}),
	}
	for _, req := range denied {
		f.calls = nil
		_, err := src.PlanTool(ctx, baseConfig(nil), req)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), req.Tool)
		assert.Empty(t, f.calls, req.Tool)
	}
	for _, tool := range []string{toolStopExecution, toolRedriveExecution} {
		_, err := src.PlanTool(ctx, baseConfig(nil), toolReq(tool, map[string]any{"execution_arn": exARN}))
		assert.Equal(t, codes.PermissionDenied, status.Code(err), tool)
	}
	// A rule on another bus is not covered by a bare name, which means the default bus.
	_, err := src.PlanTool(ctx, baseConfig(map[string]any{"tools": map[string]any{"rules": []any{"on-order"}}}), denied[1])
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = src.PlanTool(ctx, baseConfig(map[string]any{"tools": map[string]any{"rules": []any{"orders/on-order"}}}), denied[1])
	assert.NoError(t, err)
	// An ARN entry allows the state machine as a name does.
	_, err = src.PlanTool(ctx, baseConfig(map[string]any{"tools": map[string]any{"state_machines": []any{smARN("orders")}}}), denied[0])
	assert.NoError(t, err)

	_, err = src.ExecuteTool(ctx, baseConfig(nil), toolReq(toolDescribeExecution, map[string]any{"execution_arn": exARN}))
	assert.NoError(t, err)
}
