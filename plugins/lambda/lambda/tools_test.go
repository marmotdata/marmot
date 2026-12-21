package lambda

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	assert.True(t, specs[0].ReadOnly())
	assert.Equal(t, pluginsdk.ReversibilityReversible, specs[1].Reversibility)
	assert.Equal(t, toolReservedConc, specs[1].Inverse)
	for _, bad := range []string{"arn:aws:lambda:us-east-1:1:function:f", "f:live", "../f", "f g"} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolFunctionErrors, map[string]any{"function": bad}, ""), true)
		assert.Error(t, err, bad)
	}
}

func TestToolsNeedTheFunctionListed(t *testing.T) {
	f := newFake()
	f.addFunction("orders")
	s := f.source()
	_, err := s.ExecuteTool(context.Background(), toolConfig(), toolReq(toolFunctionErrors, map[string]any{"function": "orders"}, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = s.PlanTool(context.Background(), toolConfig("payments-*"), toolReq(toolReservedConc, map[string]any{"function": "orders", "reserved": int64(0)}, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestFunctionErrors(t *testing.T) {
	f := newFake()
	f.addFunction("orders", func(fn *types.FunctionConfiguration) {
		fn.State = types.StateFailed
		fn.StateReason = aws.String("The role is not valid")
		fn.StateReasonCode = types.StateReasonCodeInvalidConfiguration
		fn.DeadLetterConfig = &types.DeadLetterConfig{TargetArn: aws.String("arn:aws:sqs:us-east-1:123456789012:orders-dlq")}
	})
	f.reserved["orders"] = 5
	f.mappings = []types.EventSourceMappingConfiguration{{FunctionArn: aws.String(acct + "orders"), EventSourceArn: aws.String("arn:aws:sqs:us-east-1:123456789012:orders"), State: aws.String("Enabled"), LastProcessingResult: aws.String("PROBLEM: Function call failed")}}
	res, err := f.source().ExecuteTool(context.Background(), toolConfig("orders"), toolReq(toolFunctionErrors, map[string]any{"function": "orders"}, ""))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Failed", out["state"])
	assert.Equal(t, "The role is not valid", out["state_reason"])
	assert.Equal(t, "InvalidConfiguration", out["state_reason_code"])
	assert.Equal(t, "Successful", out["last_update_status"])
	assert.Equal(t, 5.0, out["reserved_concurrency"])
	assert.Equal(t, "arn:aws:sqs:us-east-1:123456789012:orders-dlq", out["dead_letter_target_arn"])
	assert.Equal(t, []any{map[string]any{"event_source_arn": "arn:aws:sqs:us-east-1:123456789012:orders", "state": "Enabled", "last_processing_result": "PROBLEM: Function call failed"}}, out["event_source_mappings"])

	_, err = f.source().ExecuteTool(context.Background(), toolConfig("*"), toolReq(toolFunctionErrors, map[string]any{"function": "missing"}, ""))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// 0 is the kill switch, its undo puts back the value the function had, and the undo of that removes the reservation again.
func TestReservedConcurrencyKillSwitchAndUndo(t *testing.T) {
	f := newFake()
	f.addFunction("orders")
	s := f.source()
	ctx := context.Background()
	cfg := toolConfig("orders")
	specs := ToolSpecs()

	kill := map[string]any{"function": "orders", "reserved": int64(0)}
	plan, err := s.PlanTool(ctx, cfg, toolReq(toolReservedConc, kill, ""))
	require.NoError(t, err)
	assert.JSONEq(t, `{"reserved":null,"unreserved":true}`, string(plan.Before))
	assert.JSONEq(t, `{"reserved":0,"unreserved":false}`, string(plan.After))
	assert.NotEmpty(t, plan.Warnings)
	assert.Empty(t, f.puts, "a plan changes nothing")

	res, err := s.ExecuteTool(ctx, cfg, toolReq(toolReservedConc, kill, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, []int32{0}, f.puts)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolReservedConc, res.Undo.Tool)
	assert.Equal(t, map[string]any{"function": "orders", "unreserved": true}, res.Undo.Params)
	require.NoError(t, pluginsdk.ValidateParams(specs[1], res.Undo.Params))

	undoPlan, err := s.PlanTool(ctx, cfg, toolReq(res.Undo.Tool, res.Undo.Params, ""))
	require.NoError(t, err)
	undone, err := s.ExecuteTool(ctx, cfg, toolReq(res.Undo.Tool, res.Undo.Params, undoPlan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, 1, f.deletes)
	_, still := f.reserved["orders"]
	assert.False(t, still)
	assert.Equal(t, map[string]any{"function": "orders", "reserved": int64(0)}, undone.Undo.Params)
}

func TestReservedConcurrencyRefusals(t *testing.T) {
	f := newFake()
	f.addFunction("orders")
	f.reserved["orders"] = 10
	s := f.source()
	ctx := context.Background()
	cfg := toolConfig("orders")

	for name, params := range map[string]map[string]any{
		"no change":    {"function": "orders", "reserved": int64(10)},
		"both given":   {"function": "orders", "reserved": int64(1), "unreserved": true},
		"neither":      {"function": "orders"},
		"unreserved 0": {"function": "orders", "unreserved": false},
	} {
		_, err := s.PlanTool(ctx, cfg, toolReq(toolReservedConc, params, ""))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
	}

	// The reservation changed after the plan: the execution is refused.
	params := map[string]any{"function": "orders", "reserved": int64(2)}
	plan, err := s.PlanTool(ctx, cfg, toolReq(toolReservedConc, params, ""))
	require.NoError(t, err)
	f.reserved["orders"] = 20
	_, err = s.ExecuteTool(ctx, cfg, toolReq(toolReservedConc, params, plan.Precondition))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.puts)
}

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestFunctionStateFailed(t *testing.T) {
	f := newFake()
	f.addFunction("orders")
	f.addFunction("broken", func(fn *types.FunctionConfiguration) {
		fn.State = types.StateFailed
		fn.StateReasonCode = types.StateReasonCodeInvalidRuntime
		fn.StateReason = aws.String("runtime is deprecated")
	})
	w := newWatch(f, map[string]any{"functions": []string{"orders", "broken"}})
	spec := TriggerSpecs()[0]
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)

	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 1, "a function already failed when the watch starts fires")
	assert.Equal(t, "broken", events[0].Target.Name)
	assert.Equal(t, conditionState, events[0].Facts["condition"])
	assert.Equal(t, "InvalidRuntime", events[0].Facts["reason_code"])
	assert.Equal(t, "runtime is deprecated", events[0].Detail)

	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 1, "a condition that still holds does not fire again")

	fn, _ := f.find("orders")
	fn.LastUpdateStatus = types.LastUpdateStatusFailed
	fn.LastUpdateStatusReasonCode = types.LastUpdateStatusReasonCodeEniLimitExceeded
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 2)
	assert.Equal(t, "orders", events[1].Target.Name)
	assert.Equal(t, conditionLastUpdate, events[1].Facts["condition"])
	assert.Equal(t, "Failed", events[1].Facts["last_update_status"])

	// A failed read neither fires nor clears.
	f.failOn["GetFunctionConfiguration"] = apiErr("TooManyRequestsException")
	assert.Error(t, w.poll(ctx, now, emit))
	delete(f.failOn, "GetFunctionConfiguration")

	// Fixed, then failed again: fires again.
	fn.LastUpdateStatus = types.LastUpdateStatusSuccessful
	require.NoError(t, w.poll(ctx, now, emit))
	fn.LastUpdateStatus = types.LastUpdateStatusFailed
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 3)
	assert.Equal(t, events[1].Fingerprint, events[2].Fingerprint)
}
