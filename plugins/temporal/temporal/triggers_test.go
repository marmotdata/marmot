package temporal

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestFailureWatch(t *testing.T) {
	f, now := seeded()
	raw := f.start(t)
	config, err := loadConfig(raw)
	require.NoError(t, err)
	c, err := dial(context.Background(), config, "test")
	require.NoError(t, err)
	defer func() { _ = c.Close() }()

	clock := now
	spec := TriggerSpecs()[0]
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		ev.Trigger = spec.Name
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		if err != nil {
			return err
		}
		events = append(events, checked)
		return nil
	}
	params := pluginsdk.NormalizeTriggerParams(spec, map[string]any{"namespace": "orders", "workflow_types": []any{"OrdersETL", "Invoice's Sync"}})
	w, err := newFailureWatch(params, emit, func() time.Time { return clock })
	require.NoError(t, err)
	w.c = c

	// Executions that closed before the watch started are not reported.
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, events)
	assert.Contains(t, f.queries, "WorkflowType IN ('OrdersETL', 'Invoice\\'s Sync') AND ExecutionStatus IN ('Failed', 'TimedOut') AND CloseTime >= '2026-12-20T12:00:00Z'")

	// Two executions close after it started: one fails and one times out. A completed one and a terminated one, not asked for, are not reported.
	f.mu.Lock()
	f.execs["orders"] = append(f.execs["orders"],
		fakeExec{id: "etl-3", run: "r5", wfType: "OrdersETL", queue: "etl", status: enumspb.WORKFLOW_EXECUTION_STATUS_FAILED, start: now, close: now.Add(30 * time.Second)},
		fakeExec{id: "inv 2", run: "r6", wfType: "Invoice's Sync", queue: "billing", status: enumspb.WORKFLOW_EXECUTION_STATUS_TIMED_OUT, start: now, close: now.Add(40 * time.Second)},
		fakeExec{id: "etl-4", run: "r7", wfType: "OrdersETL", queue: "etl", status: enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, start: now, close: now.Add(40 * time.Second)},
		fakeExec{id: "etl-5", run: "r8", wfType: "OrdersETL", queue: "etl", status: enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED, start: now, close: now.Add(40 * time.Second)},
	)
	f.mu.Unlock()
	clock = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 2)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindWorkflow, Namespace: "orders", Name: "etl-3"}, events[0].Target)
	assert.Equal(t, map[string]any{
		"condition": "failed", "namespace": "orders", "workflow_type": "OrdersETL", "workflow_id": "etl-3", "run_id": "r5", "task_queue": "etl", "history_length": int64(0),
	}, events[0].Facts)
	assert.Equal(t, now.Add(30*time.Second), events[0].ObservedAt)
	// A workflow ID with a space cannot name a target, so the run ID does.
	assert.Equal(t, "r6", events[1].Target.Name)
	assert.Equal(t, "timed_out", events[1].Facts["condition"])

	// The next poll overlaps the last to catch late visibility records, and reports nothing twice.
	clock = now.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, events, 2)
}

func TestFailureWatchParams(t *testing.T) {
	emit := func(pluginsdk.TriggerEvent) error { return nil }
	_, err := newFailureWatch(map[string]any{"workflow_types": []string{"A"}}, emit, time.Now)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = newFailureWatch(map[string]any{"namespace": "orders"}, emit, time.Now)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	w, err := newFailureWatch(map[string]any{"namespace": "orders", "workflow_types": []string{"A"}, "conditions": []string{"terminated"}, "poll_seconds": int64(30)}, emit, time.Now)
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, w.poll)
	assert.Contains(t, w.query(time.Unix(0, 0)), "ExecutionStatus IN ('Terminated')")

	err = (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"host_port": "t:7233"}, "nope", nil, emit)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	err = (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"host_port": "t:7233", "namespaces": []any{"orders"}}, triggerWorkflowFailed,
		map[string]any{"namespace": "billing", "workflow_types": []string{"A"}}, emit)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "a watch reads only a catalogued namespace")
}
