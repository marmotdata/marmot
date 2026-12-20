package pagerduty

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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
	return pluginsdk.RawConfig{"token": testKey, "tools": map[string]any{"services": services, "from_email": testFrom}}
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

func newToolSource(f *fake) *Source {
	return &Source{baseURL: f.srv.URL, now: func() time.Time { return testNow }}
}

// planAndRun plans a write and executes it against the precondition its plan returned.
func planAndRun(t *testing.T, s *Source, config pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	return plan, result
}

func codeOf(err error) codes.Code {
	return status.Code(err)
}

func TestAcknowledge(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	plan, err := s.PlanTool(context.Background(), toolConfig("PSVC001"), toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"}))
	require.NoError(t, err)
	assert.Equal(t, "triggered@2026-12-20T09:00:00Z", plan.Precondition)
	assert.Empty(t, f.reqs(http.MethodPut, "/"), "only Execute writes")
	_, result := planAndRun(t, s, toolConfig("PSVC001"), toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"}))
	assert.JSONEq(t, `{"status":"acknowledged"}`, string(result.After))
	assert.Nil(t, result.Undo)

	puts := f.reqs(http.MethodPut, "/incidents/PINC001")
	require.Len(t, puts, 1)
	assert.Equal(t, testFrom, puts[0].From)
	assert.Contains(t, puts[0].Agent, origin, "the change is stamped with its task run")
	assert.Equal(t, map[string]any{"incident": map[string]any{"type": "incident_reference", "status": "acknowledged"}}, puts[0].Body)

	// Acknowledged now, so a second acknowledgement is refused.
	_, err = s.PlanTool(context.Background(), toolConfig("PSVC001"), toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
}

func TestResolveStale(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	req := toolReq(toolResolve, map[string]any{"incident_id": "PINC001"})
	plan, err := s.PlanTool(context.Background(), toolConfig("PSVC001"), req)
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings)

	// Someone acknowledges it between the plan and the execution.
	f.mu.Lock()
	f.incidents["PINC001"]["status"] = "acknowledged"
	f.incidents["PINC001"]["last_status_change_at"] = "2026-12-20T09:30:00Z"
	f.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig("PSVC001"), req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.ErrorContains(t, err, "plan it again")
	assert.Empty(t, f.reqs(http.MethodPut, "/"))
}

func TestWritesRefusedOutOfScope(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC002"}),
		toolReq(toolCreateIncident, map[string]any{"service_id": "PSVC002", "title": "x", "incident_key": "orders-daily-late"}),
		toolReq(toolStartMaintenance, map[string]any{"service_id": "PSVC002", "minutes": 30, "description": "deploy"}),
	} {
		_, err := s.PlanTool(context.Background(), toolConfig("PSVC001"), req)
		assert.Equal(t, codes.PermissionDenied, codeOf(err), req.Tool)
	}
	// No services configured: tools are read-only.
	_, err := s.PlanTool(context.Background(), pluginsdk.RawConfig{"token": testKey, "tools": map[string]any{"from_email": testFrom}}, toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	// No acting user: refused before anything is read.
	before := len(f.requests)
	_, err = s.PlanTool(context.Background(), pluginsdk.RawConfig{"token": testKey, "tools": map[string]any{"services": []string{"PSVC001"}}}, toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Len(t, f.requests, before)
	assert.Empty(t, f.reqs(http.MethodPut, "/"))
}

func TestNoteAndUndo(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	_, result := planAndRun(t, s, toolConfig("PSVC001"), toolReq(toolAddNote, map[string]any{"incident_id": "PINC001", "content": "Pool exhausted"}))
	posts := f.reqs(http.MethodPost, "/incidents/PINC001/notes")
	require.Len(t, posts, 1)
	content := posts[0].Body["note"].(map[string]any)["content"].(string)
	assert.Equal(t, "Pool exhausted\n\n[Posted by Marmot, task_run:run-7]", content)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteNote, result.Undo.Tool)
	noteID := result.Undo.Params["note_id"].(string)

	// The undo deletes the note and offers to add the same text back.
	undo := toolReq(result.Undo.Tool, result.Undo.Params)
	_, undone := planAndRun(t, s, toolConfig("PSVC001"), undo)
	assert.Len(t, f.reqs(http.MethodDelete, "/incidents/PINC001/notes/"+noteID), 1)
	require.NotNil(t, undone.Undo)
	assert.Equal(t, map[string]any{"incident_id": "PINC001", "content": "Pool exhausted"}, undone.Undo.Params)
}

func TestDeleteNoteRefusesOthers(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	_, err := s.PlanTool(context.Background(), toolConfig("PSVC001"), toolReq(toolDeleteNote, map[string]any{"incident_id": "PINC001", "note_id": "PNOTE01"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	// A note an earlier task run posted is the plugin's own.
	_, result := planAndRun(t, s, toolConfig("PSVC001"), toolReq(toolDeleteNote, map[string]any{"incident_id": "PINC001", "note_id": "PNOTE02"}))
	assert.Equal(t, "Restarted the pool", result.Undo.Params["content"])
}

func TestCreateIncident(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	params := map[string]any{"service_id": "PSVC001", "title": "orders_daily is late", "incident_key": "orders-daily-late", "urgency": "low", "details": "Loaded 0 rows"}
	plan, result := planAndRun(t, s, toolConfig("PSVC001"), toolReq(toolCreateIncident, params))
	assert.Equal(t, "open:none", plan.Precondition)
	posts := f.reqs(http.MethodPost, "/incidents")
	require.Len(t, posts, 1)
	body := posts[0].Body["incident"].(map[string]any)
	assert.Equal(t, "incident", body["type"])
	assert.Equal(t, "orders-daily-late", body["incident_key"])
	assert.Equal(t, "low", body["urgency"])
	assert.Equal(t, map[string]any{"id": "PSVC001", "type": "service_reference"}, body["service"])
	assert.Equal(t, map[string]any{"type": "incident_body", "details": "Loaded 0 rows\n\n[Posted by Marmot, task_run:run-7]"}, body["body"])
	assert.Contains(t, string(result.After), "triggered")

	// The same key while that incident is open changes nothing.
	plan, _ = planAndRun(t, s, toolConfig("PSVC001"), toolReq(toolCreateIncident, params))
	assert.True(t, strings.HasPrefix(plan.Precondition, "open:PNEW"))
	assert.Len(t, f.reqs(http.MethodPost, "/incidents"), 1, "one problem never pages twice")
}

func TestMaintenanceWindowAndUndo(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	_, result := planAndRun(t, s, toolConfig("PSVC001"), toolReq(toolStartMaintenance, map[string]any{"service_id": "PSVC001", "minutes": 30, "description": "Database upgrade"}))
	posts := f.reqs(http.MethodPost, "/maintenance_windows")
	require.Len(t, posts, 1)
	mw := posts[0].Body["maintenance_window"].(map[string]any)
	assert.Equal(t, "2026-12-20T10:00:00Z", mw["start_time"])
	assert.Equal(t, "2026-12-20T10:30:00Z", mw["end_time"])
	assert.Equal(t, "Database upgrade (Marmot task_run:run-7)", mw["description"])
	assert.Equal(t, []any{map[string]any{"id": "PSVC001", "type": "service_reference"}}, mw["services"])
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolEndMaintenance, result.Undo.Tool)

	// Ten minutes later the undo ends it, and its own undo restores the twenty minutes left.
	s.now = func() time.Time { return testNow.Add(10 * time.Minute) }
	_, ended := planAndRun(t, s, toolConfig("PSVC001"), toolReq(result.Undo.Tool, result.Undo.Params))
	assert.Len(t, f.reqs(http.MethodDelete, "/maintenance_windows/"), 1)
	require.NotNil(t, ended.Undo)
	assert.Equal(t, map[string]any{"service_id": "PSVC001", "minutes": int64(20), "description": "Database upgrade"}, ended.Undo.Params)
}

func TestEndMaintenanceRefusals(t *testing.T) {
	f := newFake(t)
	f.windows["PMWMULTI"] = map[string]any{"id": "PMWMULTI", "start_time": "2026-12-20T09:00:00Z", "end_time": "2026-12-20T11:00:00Z",
		"services": []any{pdRef("PSVC001", "service_reference", "Checkout API"), pdRef("PSVC002", "service_reference", "Payments DB")}}
	f.windows["PMWPAST"] = map[string]any{"id": "PMWPAST", "start_time": "2026-12-20T07:00:00Z", "end_time": "2026-12-20T08:00:00Z",
		"services": []any{pdRef("PSVC001", "service_reference", "Checkout API")}}
	s := newToolSource(f)
	for _, id := range []string{"PMWMULTI", "PMWPAST"} {
		_, err := s.PlanTool(context.Background(), toolConfig("PSVC001", "PSVC002"), toolReq(toolEndMaintenance, map[string]any{"window_id": id}))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err), id)
	}
}

func TestReads(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	// Reads need no service in scope and no acting user.
	config := pluginsdk.RawConfig{"token": testKey}
	result, err := s.ExecuteTool(context.Background(), config, toolReq(toolListOpenIncidents, map[string]any{"service_id": "PSVC001", "limit": 10}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var list struct {
		Incidents []incidentSummary `json:"incidents"`
		More      bool              `json:"more"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &list))
	require.Len(t, list.Incidents, 1)
	assert.Equal(t, 41, list.Incidents[0].Number)
	assert.Equal(t, []string{"Ada Lovelace"}, list.Incidents[0].Assignees)
	q := f.reqs(http.MethodGet, "/incidents")[0].Query
	assert.Contains(t, q, "statuses%5B%5D=triggered&statuses%5B%5D=acknowledged")
	assert.Contains(t, q, "limit=10")

	result, err = s.ExecuteTool(context.Background(), config, toolReq(toolGetIncident, map[string]any{"incident_id": "PINC001"}))
	require.NoError(t, err)
	var detail struct {
		Incident incidentSummary     `json:"incident"`
		Timeline []timelineEntry     `json:"timeline"`
		Notes    []map[string]string `json:"notes"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &detail))
	assert.Equal(t, "Checkout latency high", detail.Incident.Title)
	require.Len(t, detail.Timeline, 3)
	assert.Equal(t, []string{"trigger", "escalate", "annotate"}, []string{detail.Timeline[0].Type, detail.Timeline[1].Type, detail.Timeline[2].Type}, "oldest first across time zones")
	assert.Len(t, detail.Notes, 2)
	assert.Empty(t, f.reqs(http.MethodPut, "/"))
	assert.Empty(t, f.reqs(http.MethodPost, "/"))

	// A read is never planned.
	_, err = s.PlanTool(context.Background(), config, toolReq(toolGetIncident, map[string]any{"incident_id": "PINC001"}))
	assert.Error(t, err)
}

func TestToolsConnected(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	config := pluginsdk.RawConfig{"token": testOAuth, "connection": "conn_abc", "tools": map[string]any{"services": []string{"PSVC001"}, "from_email": testFrom}}
	planAndRun(t, s, config, toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"}))
	for _, r := range f.requests {
		assert.Equal(t, "Bearer "+testOAuth, r.Auth)
	}
}

func TestToolRequestsChecked(t *testing.T) {
	f := newFake(t)
	s := newToolSource(f)
	req := toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"})
	req.Origin = "cli"
	_, err := s.PlanTool(context.Background(), toolConfig("PSVC001"), req)
	assert.ErrorContains(t, err, "not a task run")
	req = toolReq(toolAcknowledge, map[string]any{"incident_id": "../services"})
	_, err = s.PlanTool(context.Background(), toolConfig("PSVC001"), req)
	assert.Error(t, err)
	req = toolReq(toolAcknowledge, map[string]any{"incident_id": "PINC001"})
	_, err = s.ExecuteTool(context.Background(), toolConfig("PSVC001"), req)
	assert.ErrorContains(t, err, "precondition")
	assert.Empty(t, f.requests)
}
