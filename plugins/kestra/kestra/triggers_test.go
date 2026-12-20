package kestra

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func endedExecution(id, ns, flowID, state, end string, restarts int) map[string]any {
	h := []any{map[string]any{"state": "CREATED"}, map[string]any{"state": "RUNNING"}}
	for i := 0; i < restarts; i++ {
		h = append(h, map[string]any{"state": "FAILED"}, map[string]any{"state": "RESTARTED"})
	}
	h = append(h, map[string]any{"state": state})
	return map[string]any{"id": id, "namespace": ns, "flowId": flowID, "flowRevision": 2,
		"state": map[string]any{"current": state, "histories": h, "startDate": "2026-12-20T09:59:00Z", "endDate": end, "duration": "PT1M"}}
}

func TestWatchExecutionFailed(t *testing.T) {
	f := newFake(t)
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	w := newWatch((&Source{}).client(context.Background(), cfg), map[string]any{"namespaces": []string{"marmot"}, "conditions": []string{"failed", "killed"}}, start)

	f.set("GET /api/v1/main/executions/search", map[string]any{"results": []any{
		endedExecution("old", "marmot.ops", "flaky", "FAILED", "2026-12-20T09:00:00Z", 0),
		endedExecution("new", "marmot.ops", "flaky", "FAILED", "2026-12-20T10:01:00Z", 0),
		endedExecution("killed", "marmot.sales", "load", "KILLED", "2026-12-20T10:02:00Z", 0),
		endedExecution("warned", "marmot.ops", "flaky", "WARNING", "2026-12-20T10:02:00Z", 0),
		endedExecution("outside", "other", "x", "FAILED", "2026-12-20T10:02:00Z", 0),
	}, "total": 5})

	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil }
	require.NoError(t, w.poll(context.Background(), start.Add(5*time.Minute), emit))
	require.Len(t, events, 2, "only executions that ended after the watch started, in watched namespaces and states")
	assert.Equal(t, "new", events[0].Target.Name)
	assert.Equal(t, kindExecution, events[0].Target.Kind)
	assert.Equal(t, "marmot.ops", events[0].Target.Namespace)
	assert.Equal(t, "failed", events[0].Facts["condition"])
	assert.Equal(t, "flaky", events[0].Facts["flow_id"])
	assert.Equal(t, "killed", events[1].Facts["condition"])

	q := f.calls("GET /api/v1/main/executions/search")[0].Query
	assert.Equal(t, "FAILED,KILLED", q.Get("filters[state][IN]"))
	assert.Equal(t, "marmot", q.Get("filters[namespace][PREFIX]"))

	// The same endings are not reported again.
	require.NoError(t, w.poll(context.Background(), start.Add(10*time.Minute), emit))
	assert.Len(t, events, 2)

	// A restarted execution that fails again is a new event.
	f.set("GET /api/v1/main/executions/search", map[string]any{"results": []any{
		endedExecution("new", "marmot.ops", "flaky", "FAILED", "2026-12-20T10:12:00Z", 1),
	}, "total": 1})
	require.NoError(t, w.poll(context.Background(), start.Add(15*time.Minute), emit))
	require.Len(t, events, 3)
	assert.Equal(t, int64(1), events[2].Facts["restarts"])
	assert.NotEqual(t, events[0].Fingerprint, events[2].Fingerprint)
}

func TestWatchFlowsFilter(t *testing.T) {
	f := newFake(t)
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	w := newWatch((&Source{}).client(context.Background(), cfg), map[string]any{"flows": []string{"marmot.sales/load"}}, start)
	f.set("GET /api/v1/main/executions/search", map[string]any{"results": []any{
		endedExecution("a", "marmot.ops", "flaky", "FAILED", "2026-12-20T10:01:00Z", 0),
		endedExecution("b", "marmot.sales", "load", "FAILED", "2026-12-20T10:01:00Z", 0),
	}, "total": 2})
	var events []pluginsdk.TriggerEvent
	require.NoError(t, w.poll(context.Background(), start.Add(time.Minute), func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil }))
	require.Len(t, events, 1)
	assert.Equal(t, "b", events[0].Target.Name)
	assert.Equal(t, "FAILED", f.calls("GET /api/v1/main/executions/search")[0].Query.Get("filters[state][IN]"))
}
