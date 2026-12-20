package datadog

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const origin = "task_run:run-7"

var testNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func toolConfig(services ...string) pluginsdk.RawConfig {
	return keyConfig(map[string]any{"tools": map[string]any{"services": services}})
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

func newToolSource(f *fake) *Source {
	return &Source{baseURL: f.srv.URL, now: func() time.Time { return testNow }}
}

func planAndRun(t *testing.T, s *Source, config pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	return plan, result
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestMuteAndUnmuteMonitor(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	config := toolConfig("checkout-api")
	req := toolReq(toolMuteMonitor, map[string]any{"monitor_id": 1001, "minutes": 60, "reason": "Deploying v42"})

	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	assert.Empty(t, f.reqs(http.MethodPost, "/"), "planning writes nothing")
	assert.Equal(t, "monitor/1001", plan.Target)
	assert.Equal(t, "monitor:2026-03-01T00:00:00.000000+00:00;downtimes:"+digest(nil), plan.Precondition)

	_, result := planAndRun(t, s, config, req)
	posts := f.reqs(http.MethodPost, "/api/v2/downtime")
	require.Len(t, posts, 1)
	attrs := posts[0].Body["data"].(map[string]any)["attributes"].(map[string]any)
	assert.Equal(t, "*", attrs["scope"])
	assert.Equal(t, map[string]any{"monitor_id": float64(1001)}, attrs["monitor_identifier"])
	assert.Equal(t, map[string]any{"end": "2026-12-20T11:00:00+00:00"}, attrs["schedule"])
	assert.Equal(t, "Deploying v42\n\n[Set by Marmot, task_run:run-7]", attrs["message"])
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolUnmuteMonitor, result.Undo.Tool)
	downtimeID := result.Undo.Params["downtime_id"].(string)

	// Unmute, thirty minutes later: the undo mutes for the thirty minutes left.
	s.now = func() time.Time { return testNow.Add(30 * time.Minute) }
	_, undone := planAndRun(t, s, config, toolReq(toolUnmuteMonitor, map[string]any{"downtime_id": downtimeID}))
	require.Len(t, f.reqs(http.MethodDelete, "/api/v2/downtime/"+downtimeID), 1)
	require.NotNil(t, undone.Undo)
	assert.Equal(t, toolMuteMonitor, undone.Undo.Tool)
	assert.Equal(t, map[string]any{"monitor_id": int64(1001), "minutes": int64(30), "reason": "Deploying v42"}, undone.Undo.Params)

	// Cancelled: unmuting again is refused.
	_, err = s.PlanTool(context.Background(), config, toolReq(toolUnmuteMonitor, map[string]any{"downtime_id": downtimeID}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestMuteRefusesOutOfScope(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	_, err := s.PlanTool(context.Background(), toolConfig("orders-db"), toolReq(toolMuteMonitor, map[string]any{"monitor_id": 1001, "minutes": 60, "reason": "x"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = s.PlanTool(context.Background(), toolConfig(), toolReq(toolScheduleDowntime, map[string]any{"service": "checkout-api", "minutes": 60, "reason": "x"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "no services allows no changes")
	assert.Empty(t, f.reqs(http.MethodPost, "/"))
}

func TestMuteRefusesMentionsAndLongMutes(t *testing.T) {
	s := newToolSource(newFake(t))
	config := toolConfig("checkout-api")
	_, err := s.PlanTool(context.Background(), config, toolReq(toolMuteMonitor, map[string]any{"monitor_id": 1001, "minutes": 60, "reason": "ping @oncall"}))
	assert.Error(t, err)
	_, err = s.PlanTool(context.Background(), config, toolReq(toolMuteMonitor, map[string]any{"monitor_id": 1001, "minutes": 721, "reason": "x"}))
	assert.Error(t, err)
}

func TestMuteIsStaleWhenADowntimeAppears(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	config := toolConfig("checkout-api")
	req := toolReq(toolMuteMonitor, map[string]any{"monitor_id": 1001, "minutes": 60, "reason": "x"})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	id := "someone-else"
	f.mu.Lock()
	f.matches["1001"] = []map[string]any{{"id": id, "type": "downtime_match"}}
	f.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.reqs(http.MethodPost, "/api/v2/downtime"))
}

func TestServiceDowntimeRoundTrip(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	config := toolConfig("checkout-api")
	_, result := planAndRun(t, s, config, toolReq(toolScheduleDowntime, map[string]any{"service": "checkout-api", "minutes": 120, "reason": "Database failover"}))
	attrs := f.reqs(http.MethodPost, "/api/v2/downtime")[0].Body["data"].(map[string]any)["attributes"].(map[string]any)
	assert.Equal(t, map[string]any{"monitor_tags": []any{"service:checkout-api"}}, attrs["monitor_identifier"])
	require.NotNil(t, result.Undo)
	id := result.Undo.Params["downtime_id"].(string)

	// A second plan sees the first downtime.
	plan, err := s.PlanTool(context.Background(), config, toolReq(toolScheduleDowntime, map[string]any{"service": "checkout-api", "minutes": 5, "reason": "again"}))
	require.NoError(t, err)
	assert.Equal(t, "service-downtimes:"+digest([]string{id}), plan.Precondition)

	// The service downtime cannot be cancelled as a monitor mute, and the other way round.
	_, err = s.PlanTool(context.Background(), config, toolReq(toolUnmuteMonitor, map[string]any{"downtime_id": id}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	_, undone := planAndRun(t, s, config, toolReq(toolCancelDowntime, map[string]any{"downtime_id": id}))
	assert.Equal(t, map[string]any{"service": "checkout-api", "minutes": int64(120), "reason": "Database failover"}, undone.Undo.Params)
}

func TestCancelRefusesForeignDowntime(t *testing.T) {
	f := newFake(t)
	f.downtimes["foreign"] = map[string]any{"id": "foreign", "type": "downtime", "attributes": map[string]any{
		"message": "Weekly maintenance", "status": "active", "monitor_identifier": map[string]any{"monitor_tags": []any{"service:checkout-api"}},
		"schedule": map[string]any{"start": "2026-12-20T09:00:00+00:00", "end": "2026-12-20T12:00:00+00:00"},
	}}
	_, err := newToolSource(f).PlanTool(context.Background(), toolConfig("checkout-api"), toolReq(toolCancelDowntime, map[string]any{"downtime_id": "foreign"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestPostServiceEvent(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	config := toolConfig("checkout-api")
	req := toolReq(toolPostServiceEvent, map[string]any{"service": "checkout-api", "title": "Backfill finished", "text": "Orders backfilled\nfor 2026-12-19"})
	plan, result := planAndRun(t, s, config, req)
	assert.Contains(t, plan.Warnings[0], "cannot delete")
	posts := f.reqs(http.MethodPost, "/api/v1/events")
	require.Len(t, posts, 1)
	assert.Equal(t, map[string]any{
		"title": "Backfill finished", "text": "Orders backfilled\nfor 2026-12-19\n\n[Set by Marmot, task_run:run-7]",
		"alert_type": "info", "tags": []any{"service:checkout-api"},
	}, posts[0].Body)
	assert.JSONEq(t, `{"event_id":"7","url":"https://app.datadoghq.com/event/event?id=7"}`, string(result.After))
	assert.Nil(t, result.Undo)

	// A different text is a different plan.
	req.Params["text"] = "changed"
	req.Precondition = plan.Precondition
	_, err := s.ExecuteTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	_, err = s.PlanTool(context.Background(), config, toolReq(toolPostServiceEvent, map[string]any{"service": "orders-db", "title": "x", "text": "y"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func readTool(t *testing.T, s *Source, req pluginsdk.ToolRequest) map[string]any {
	t.Helper()
	result, err := s.ExecuteTool(context.Background(), keyConfig(nil), req)
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(result.Output, &out))
	return out
}

func TestGetMonitor(t *testing.T) {
	f := newFake(t)
	out := readTool(t, newToolSource(f), toolReq(toolGetMonitor, map[string]any{"monitor_id": 1001}))
	assert.Equal(t, "Alert", out["overall_state"])
	assert.Equal(t, float64(2), out["groups_total"])
	groups := out["groups"].([]any)
	assert.Equal(t, "env:prod", groups[0].(map[string]any)["group"], "alerting groups first")
	assert.Equal(t, "group_states=all", f.reqs(http.MethodGet, "/api/v1/monitor/1001")[0].Query)
	assert.Equal(t, "Page @pagerduty-checkout", out["message"])
}

func TestListServiceEvents(t *testing.T) {
	f := newFake(t)
	out := readTool(t, newToolSource(f), toolReq(toolListServiceEvents, map[string]any{"service": "checkout-api", "hours": 2, "limit": 5}))
	r := f.reqs(http.MethodGet, "/api/v2/events")[0]
	assert.Equal(t, "filter%5Bfrom%5D=2026-12-20T08%3A00%3A00Z&filter%5Bquery%5D=service%3Acheckout-api&filter%5Bto%5D=2026-12-20T10%3A00%3A00Z&page%5Blimit%5D=5&sort=-timestamp", r.Query)
	events := out["events"].([]any)
	require.Len(t, events, 1)
	ev := events[0].(map[string]any)
	assert.Equal(t, "Deploy checkout-api", ev["title"])
	assert.Equal(t, "Deployed v42[0m", ev["message"], "control characters are dropped")
	assert.Equal(t, false, out["more"])
}

func TestGetSLOStatus(t *testing.T) {
	f := newFake(t)
	out := readTool(t, newToolSource(f), toolReq(toolGetSLOStatus, map[string]any{"slo_id": "abc123"}))
	assert.Equal(t, 99.95, out["sli_value"])
	assert.Equal(t, 50.0, out["error_budget_remaining"])
	assert.Equal(t, "30d", out["timeframe"])
	assert.Equal(t, "from_ts=1795168800&to_ts=1797760800", f.reqs(http.MethodGet, "/api/v1/slo/abc123/history")[0].Query)
}

func TestReadsAreNotPlanned(t *testing.T) {
	_, err := newToolSource(newFake(t)).PlanTool(context.Background(), keyConfig(nil), toolReq(toolGetMonitor, map[string]any{"monitor_id": 1001}))
	assert.Error(t, err)
}
