package sqs

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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
	assert.True(t, byName[toolQueueDepth].ReadOnly())
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolRedriveDLQ].Risk)
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolRedriveDLQ].Reversibility)
	assert.Equal(t, pluginsdk.RiskDestructive, byName[toolPurgeQueue].Risk)
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolPurgeQueue].Reversibility)

	for _, bad := range []string{"../orders", "orders dlq", "orders;rm", "https://sqs.us-east-1.amazonaws.com/1/orders"} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolQueueDepth, map[string]any{"queue": bad}, ""), true)
		assert.Error(t, err, bad)
	}
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolQueueDepth, map[string]any{"queue": "ledger.fifo"}, ""), true)
	assert.NoError(t, err)
}

func code(err error) codes.Code { return status.Code(err) }

func TestQueueDepth(t *testing.T) {
	f := newFake()
	f.add("orders", 4, "orders-dlq")
	f.add("orders-dlq", 2, "")
	s := f.source()

	res, err := s.ExecuteTool(context.Background(), toolConfig([]any{"orders*"}, false), toolReq(toolQueueDepth, map[string]any{"queue": "orders"}, ""))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, map[string]any{
		"queue": "orders", "queue_arn": queueArn("orders"),
		"messages_visible": 4.0, "messages_in_flight": 1.0, "messages_delayed": 0.0,
		"dead_letter_queue": "orders-dlq", "max_receive_count": 3.0,
	}, out)
}

// Every tool, reads included, needs its queue listed, and an empty list allows none.
func TestToolsNeedTheQueueListed(t *testing.T) {
	f := newFake()
	f.add("orders", 4, "orders-dlq")
	f.add("orders-dlq", 2, "")
	s := f.source()
	ctx := context.Background()

	_, err := s.ExecuteTool(ctx, toolConfig(nil, true), toolReq(toolQueueDepth, map[string]any{"queue": "orders"}, ""))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.PlanTool(ctx, toolConfig(nil, true), toolReq(toolPurgeQueue, map[string]any{"queue": "orders"}, ""))
	assert.Equal(t, codes.PermissionDenied, code(err))
	// A redrive needs the destination listed as well as the dead letter queue.
	_, err = s.PlanTool(ctx, toolConfig([]any{"orders-dlq"}, false), toolReq(toolRedriveDLQ, map[string]any{"queue": "orders-dlq", "destination": "orders"}, ""))
	assert.Equal(t, codes.PermissionDenied, code(err))
	// Purging needs allow_purge too.
	_, err = s.PlanTool(ctx, toolConfig([]any{"orders"}, false), toolReq(toolPurgeQueue, map[string]any{"queue": "orders"}, ""))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.purged)
}

func TestRedrive(t *testing.T) {
	f := newFake()
	f.add("orders", 4, "orders-dlq")
	f.add("orders-dlq", 2, "")
	s := f.source()
	ctx := context.Background()
	cfg := toolConfig([]any{"orders", "orders-dlq"}, false)
	params := map[string]any{"queue": "orders-dlq", "destination": "orders", "max_messages_per_second": int64(10)}

	plan, err := s.PlanTool(ctx, cfg, toolReq(toolRedriveDLQ, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "queue/orders-dlq", plan.Target)
	assert.JSONEq(t, `{"dead_letter_queue_messages":2,"destination_messages":4}`, string(plan.Before))
	assert.Empty(t, f.moves, "a plan changes nothing")

	res, err := s.ExecuteTool(ctx, cfg, toolReq(toolRedriveDLQ, params, plan.Precondition))
	require.NoError(t, err)
	require.Len(t, f.moves, 1)
	assert.Equal(t, queueArn("orders-dlq"), aws.ToString(f.moves[0].SourceArn))
	assert.Equal(t, queueArn("orders"), aws.ToString(f.moves[0].DestinationArn))
	assert.Equal(t, int32(10), aws.ToInt32(f.moves[0].MaxNumberOfMessagesPerSecond))
	assert.Nil(t, res.Undo)
	assert.Contains(t, string(res.After), `"task_handle":"handle-1"`)
}

func TestRedriveRefusals(t *testing.T) {
	f := newFake()
	f.add("orders", 4, "orders-dlq")
	f.add("orders-dlq", 2, "")
	f.add("payments", 0, "")
	f.add("empty-dlq", 0, "")
	f.add("drains", 0, "empty-dlq")
	s := f.source()
	ctx := context.Background()
	cfg := toolConfig([]any{"*"}, false)

	for name, params := range map[string]map[string]any{
		"destination does not use the dlq": {"queue": "orders-dlq", "destination": "payments"},
		"dlq is empty":                     {"queue": "empty-dlq", "destination": "drains"},
		"destination is the dlq":           {"queue": "orders-dlq", "destination": "orders-dlq"},
	} {
		_, err := s.PlanTool(ctx, cfg, toolReq(toolRedriveDLQ, params, ""))
		assert.Equal(t, codes.FailedPrecondition, code(err), name)
	}
	_, err := s.PlanTool(ctx, cfg, toolReq(toolRedriveDLQ, map[string]any{"queue": "missing", "destination": "orders"}, ""))
	assert.Equal(t, codes.NotFound, code(err))
	assert.Empty(t, f.moves)
}

// A queue deleted and created again, or a redrive policy pointed elsewhere, after the plan is a different target.
func TestRedriveRefusesAStalePlan(t *testing.T) {
	f := newFake()
	f.add("orders", 4, "orders-dlq")
	f.add("orders-dlq", 2, "")
	s := f.source()
	ctx := context.Background()
	cfg := toolConfig([]any{"orders", "orders-dlq"}, false)
	params := map[string]any{"queue": "orders-dlq", "destination": "orders"}

	plan, err := s.PlanTool(ctx, cfg, toolReq(toolRedriveDLQ, params, ""))
	require.NoError(t, err)
	f.queues["orders-dlq"]["CreatedTimestamp"] = "1800000000"
	_, err = s.ExecuteTool(ctx, cfg, toolReq(toolRedriveDLQ, params, plan.Precondition))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.moves)

	// A change in the message count alone does not make the plan stale.
	f.queues["orders-dlq"]["CreatedTimestamp"] = "1700000000"
	f.queues["orders-dlq"]["ApproximateNumberOfMessages"] = "7"
	_, err = s.ExecuteTool(ctx, cfg, toolReq(toolRedriveDLQ, params, plan.Precondition))
	require.NoError(t, err)
	assert.Len(t, f.moves, 1)
}

func TestPurge(t *testing.T) {
	f := newFake()
	f.add("orders", 4, "")
	s := f.source()
	ctx := context.Background()
	cfg := toolConfig([]any{"orders"}, true)
	params := map[string]any{"queue": "orders"}

	plan, err := s.PlanTool(ctx, cfg, toolReq(toolPurgeQueue, params, ""))
	require.NoError(t, err)
	assert.Empty(t, f.purged)
	assert.NotEmpty(t, plan.Warnings)

	_, err = s.ExecuteTool(ctx, cfg, toolReq(toolPurgeQueue, params, "v1:stale"))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.purged)

	res, err := s.ExecuteTool(ctx, cfg, toolReq(toolPurgeQueue, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, []string{"orders"}, f.purged)
	assert.Nil(t, res.Undo)

	f.failOn["PurgeQueue"] = apiErr("AWS.SimpleQueueService.PurgeQueueInProgress")
	_, err = s.ExecuteTool(ctx, cfg, toolReq(toolPurgeQueue, params, plan.Precondition))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

// The trigger fires once per transition from empty to holding messages, and a queue it cannot read keeps its state.
func TestDLQNotEmpty(t *testing.T) {
	f := newFake()
	f.add("orders-dlq", 0, "")
	f.add("full-dlq", 3, "")
	w := newWatch(f, map[string]any{"queues": []string{"orders-dlq", "full-dlq"}})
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
	require.Len(t, events, 1, "a queue holding messages when the watch starts fires")
	assert.Equal(t, "full-dlq", events[0].Target.Name)
	assert.Equal(t, int64(3), events[0].Facts["messages"])

	f.queues["orders-dlq"]["ApproximateNumberOfMessages"] = "2"
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 2)
	assert.Equal(t, "orders-dlq", events[1].Target.Name)
	assert.Equal(t, conditionNotEmpty, events[1].Facts["condition"])
	assert.Equal(t, queueArn("orders-dlq"), events[1].Facts["queue_arn"])

	// Still holding messages: nothing new.
	f.queues["orders-dlq"]["ApproximateNumberOfMessages"] = "5"
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 2)

	// A failed read neither fires nor clears.
	f.failOn["GetQueueAttributes"] = apiErr("ThrottlingException")
	assert.Error(t, w.poll(ctx, now, emit))
	delete(f.failOn, "GetQueueAttributes")
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 2)

	// Drained, then holding messages again: fires again.
	f.queues["orders-dlq"]["ApproximateNumberOfMessages"] = "0"
	require.NoError(t, w.poll(ctx, now, emit))
	f.queues["orders-dlq"]["ApproximateNumberOfMessages"] = "1"
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 3)
	assert.Equal(t, events[1].Fingerprint, events[2].Fingerprint)
}
