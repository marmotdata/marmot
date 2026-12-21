package grafana

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// fakeAlerting is a Grafana holding two alert rules, one in Sales and one in
// Ops, a dashboard in each folder, and the silences and annotations the
// tools make. The shapes follow what Grafana 13.4.0 returned to the e2e
// test.
type fakeAlerting struct {
	*httptest.Server
	mu          sync.Mutex
	silences    map[string]map[string]any
	annotations map[int64]map[string]any
	nextID      int64
	writes      int
}

func newFakeAlerting(t *testing.T) *fakeAlerting {
	t.Helper()
	f := &fakeAlerting{silences: map[string]map[string]any{}, annotations: map[int64]map[string]any{}, nextID: 1}
	rule := func(uid, title, folderUID string) map[string]any {
		return map[string]any{"for": "0s", "grafana_alert": map[string]any{"uid": uid, "title": title, "namespace_uid": folderUID, "rule_group": "g"}}
	}
	rules := map[string]any{
		"Sales": []map[string]any{{"name": "g", "rules": []map[string]any{rule("r-sales", "Orders present", "f-sales")}}},
		"Ops":   []map[string]any{{"name": "g", "rules": []map[string]any{rule("r-ops", "Disk full", "f-ops")}}},
	}
	states := map[string]any{"status": "success", "data": map[string]any{"groups": []map[string]any{
		{"name": "g", "file": "Sales", "rules": []map[string]any{{
			"uid": "r-sales", "name": "Orders present", "state": "firing", "health": "ok", "lastEvaluation": "2026-12-03T11:59:50Z",
			"query":  "SELECT secret FROM t",
			"alerts": []map[string]any{{"labels": map[string]string{"alertname": "Orders present", "team": "sales"}, "annotations": map[string]string{"summary": "token=glsa_abcdefabcdefabcdefabcdefabcdefab_12345678"}, "state": "Alerting", "activeAt": "2026-12-03T11:00:00Z", "value": "3"}},
		}}},
	}}}
	dash := func(uid, title, folderUID, folderTitle string) map[string]any {
		return map[string]any{
			"meta":      map[string]any{"url": "/d/" + uid, "folderUid": folderUID, "folderTitle": folderTitle},
			"dashboard": map[string]any{"uid": uid, "title": title, "version": 3, "panels": []map[string]any{{"id": 1, "type": "stat", "title": "Orders"}}},
		}
	}
	dashboards := map[string]any{"sales-dash": dash("sales-dash", "Sales board", "f-sales", "Sales"), "ops-dash": dash("ops-dash", "Ops board", "f-ops", "Ops")}

	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := r.URL.Path
		if r.Method != http.MethodGet {
			f.writes++
		}
		switch {
		case p == rulerPath:
			writeJSON(w, 200, rules)
		case p == "/api/prometheus/grafana/api/v1/rules":
			writeJSON(w, 200, states)
		case p == silencesPath && r.Method == http.MethodGet:
			list := []map[string]any{}
			for _, s := range f.silences {
				list = append(list, s)
			}
			writeJSON(w, 200, list)
		case p == silencesPath && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := fmt.Sprintf("sil-%d", f.nextID)
			f.nextID++
			body["id"], body["updatedAt"], body["status"] = id, "2026-12-03T12:00:00Z", map[string]any{"state": "active"}
			f.silences[id] = body
			writeJSON(w, 202, map[string]any{"silenceID": id})
		case strings.HasPrefix(p, "/api/alertmanager/grafana/api/v2/silence/"):
			id := strings.TrimPrefix(p, "/api/alertmanager/grafana/api/v2/silence/")
			s, ok := f.silences[id]
			if !ok {
				writeJSON(w, 404, map[string]any{"message": "silence not found"})
				return
			}
			if r.Method == http.MethodDelete {
				s["status"] = map[string]any{"state": "expired"}
				writeJSON(w, 200, map[string]any{})
				return
			}
			writeJSON(w, 200, s)
		case strings.HasPrefix(p, "/api/dashboards/uid/"):
			d, ok := dashboards[strings.TrimPrefix(p, "/api/dashboards/uid/")]
			if !ok {
				writeJSON(w, 404, map[string]any{"message": "Dashboard not found"})
				return
			}
			writeJSON(w, 200, d)
		case p == "/api/annotations" && r.Method == http.MethodPost:
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			id := f.nextID
			f.nextID++
			body["id"], body["dashboardUID"], body["updated"] = id, body["dashboardUID"], int64(1)
			f.annotations[id] = body
			writeJSON(w, 200, map[string]any{"id": id, "message": "Annotation added"})
		case p == "/api/annotations":
			list := []map[string]any{}
			for _, a := range f.annotations {
				if a["dashboardUID"] == r.URL.Query().Get("dashboardUID") {
					list = append(list, a)
				}
			}
			writeJSON(w, 200, list)
		case strings.HasPrefix(p, "/api/annotations/") && r.Method == http.MethodDelete:
			id, _ := strconv.ParseInt(strings.TrimPrefix(p, "/api/annotations/"), 10, 64)
			delete(f.annotations, id)
			writeJSON(w, 200, map[string]any{"message": "Annotation deleted"})
		default:
			writeJSON(w, 404, map[string]any{"message": "Not found"})
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func alertingConfig(f *fakeAlerting, folders ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"host": f.URL, "api_key": "glsa_secret", "tools": map[string]any{"folders": folders}}
}

func toolReq(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:test", Origin: "task_run:42", Precondition: precondition}
}

// plan plans a write, then executes it against the plan's precondition.
func planAndRun(t *testing.T, cfg pluginsdk.RawConfig, tool string, params map[string]any) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	s := &Source{now: func() time.Time { return fixedNow }}
	plan, err := s.PlanTool(context.Background(), cfg, toolReq(tool, params, ""))
	require.NoError(t, err)
	result, err := s.ExecuteTool(context.Background(), cfg, toolReq(tool, params, plan.Precondition))
	require.NoError(t, err)
	return plan, result
}

func TestSilenceAlert_SilencesOneRuleAndExpireUndoesIt(t *testing.T) {
	f := newFakeAlerting(t)
	cfg := alertingConfig(f, "Sales")

	plan, result := planAndRun(t, cfg, toolSilenceAlert, map[string]any{"rule_uid": "r-sales", "duration_minutes": 30, "comment": "deploying"})
	assert.Equal(t, kindSilence, plan.TargetKind)
	require.Len(t, f.silences, 1)
	s := f.silences["sil-1"]
	assert.Equal(t, []any{map[string]any{"name": ruleUIDLabel, "value": "r-sales", "isRegex": false, "isEqual": true}}, s["matchers"])
	assert.Equal(t, "2026-12-03T12:30:00Z", s["endsAt"])
	assert.Contains(t, s["comment"], "deploying")
	assert.Contains(t, s["comment"], "42")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolExpireSilence, result.Undo.Tool)

	_, undone := planAndRun(t, cfg, result.Undo.Tool, result.Undo.Params)
	assert.Equal(t, map[string]any{"state": "expired"}, f.silences["sil-1"]["status"])
	require.NotNil(t, undone.Undo, "expiring can be undone by silencing again")
	assert.Equal(t, toolSilenceAlert, undone.Undo.Tool)
	assert.Equal(t, "r-sales", undone.Undo.Params["rule_uid"])
	assert.EqualValues(t, 30, undone.Undo.Params["duration_minutes"])
}

func TestAlertingTools_ActOnlyInAllowedFolders(t *testing.T) {
	f := newFakeAlerting(t)
	s := &Source{now: func() time.Time { return fixedNow }}

	_, err := s.PlanTool(context.Background(), alertingConfig(f), toolReq(toolSilenceAlert, map[string]any{"rule_uid": "r-sales", "duration_minutes": 5}, ""))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "an empty tools.folders allows nothing")

	_, err = s.PlanTool(context.Background(), alertingConfig(f, "Sales"), toolReq(toolSilenceAlert, map[string]any{"rule_uid": "r-ops", "duration_minutes": 5}, ""))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	_, err = s.PlanTool(context.Background(), alertingConfig(f, "f-sales"), toolReq(toolAnnotateDashboard, map[string]any{"dashboard_uid": "ops-dash", "text": "x"}, ""))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	_, err = s.ExecuteTool(context.Background(), alertingConfig(f), toolReq(toolGetAlertState, map[string]any{"rule_uid": "r-sales"}, ""))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Zero(t, f.writes)
}

func TestExecute_RefusesAStalePlan(t *testing.T) {
	f := newFakeAlerting(t)
	cfg := alertingConfig(f, "Sales")
	s := &Source{now: func() time.Time { return fixedNow }}
	params := map[string]any{"rule_uid": "r-sales", "duration_minutes": 5}
	plan, err := s.PlanTool(context.Background(), cfg, toolReq(toolSilenceAlert, params, ""))
	require.NoError(t, err)
	// Someone silences the rule between the plan and the execution.
	planAndRun(t, cfg, toolSilenceAlert, params)
	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolSilenceAlert, params, plan.Precondition))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Len(t, f.silences, 1)
}

func TestExpireSilence_RefusesASilenceOfMoreThanOneRule(t *testing.T) {
	f := newFakeAlerting(t)
	f.silences["wide"] = map[string]any{"id": "wide", "status": map[string]any{"state": "active"}, "matchers": []map[string]any{{"name": "team", "value": "sales", "isRegex": false}}}
	s := &Source{}
	_, err := s.PlanTool(context.Background(), alertingConfig(f, "Sales"), toolReq(toolExpireSilence, map[string]any{"silence_id": "wide"}, ""))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestAnnotateDashboard_AddsAndTheReceiptDeletes(t *testing.T) {
	f := newFakeAlerting(t)
	cfg := alertingConfig(f, "Sales")

	_, result := planAndRun(t, cfg, toolAnnotateDashboard, map[string]any{"dashboard_uid": "sales-dash", "text": "Orders dipped\nafter the deploy", "panel_id": 1})
	require.Len(t, f.annotations, 1)
	a := f.annotations[1]
	assert.Equal(t, "Orders dipped\nafter the deploy\n\nAdded by a Marmot task (run 42)", a["text"])
	assert.Equal(t, []any{"marmot"}, a["tags"])
	assert.EqualValues(t, 1, a["panelId"])
	assert.EqualValues(t, fixedNow.UnixMilli(), a["time"])
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteAnnotation, result.Undo.Tool)

	// A forged receipt is refused.
	bad := map[string]any{"dashboard_uid": "sales-dash", "annotation_id": int64(1), "receipt": strings.Repeat("0", 32)}
	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolDeleteAnnotation, bad, ""))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	_, deleted := planAndRun(t, cfg, toolDeleteAnnotation, result.Undo.Params)
	assert.Empty(t, f.annotations)
	require.NotNil(t, deleted.Undo)
	assert.Equal(t, toolAnnotateDashboard, deleted.Undo.Tool)
	assert.Equal(t, "Orders dipped\nafter the deploy", deleted.Undo.Params["text"])
	assert.EqualValues(t, 1, deleted.Undo.Params["panel_id"])
}

func TestAnnotationReceipt_IsBoundToTheKeyHostDashboardAndID(t *testing.T) {
	r := annotationReceipt("k", "https://g", "d", 1)
	assert.Len(t, r, receiptHexLen)
	assert.NotEqual(t, r, annotationReceipt("other", "https://g", "d", 1))
	assert.NotEqual(t, r, annotationReceipt("k", "https://h", "d", 1))
	assert.NotEqual(t, r, annotationReceipt("k", "https://g", "e", 1))
	assert.NotEqual(t, r, annotationReceipt("k", "https://g", "d", 2))
}

func TestAnnotateDashboard_NeedsAReceiptKeyWithoutAToken(t *testing.T) {
	f := newFakeAlerting(t)
	cfg := pluginsdk.RawConfig{"host": f.URL, "token_file": "/nonexistent", "tools": map[string]any{"folders": []string{"Sales"}}}
	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolAnnotateDashboard, map[string]any{"dashboard_uid": "sales-dash", "text": "x"}, ""))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Contains(t, err.Error(), "tools.receipt_key")
}

func TestGetAlertState_ReadsStateAlertsAndSilencesUntrusted(t *testing.T) {
	f := newFakeAlerting(t)
	cfg := alertingConfig(f, "Sales")
	planAndRun(t, cfg, toolSilenceAlert, map[string]any{"rule_uid": "r-sales", "duration_minutes": 5})

	result, err := run(t, cfg, toolGetAlertState, map[string]any{"rule_uid": "r-sales"})
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out alertStateResult
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Equal(t, "firing", out.State)
	assert.Equal(t, "Orders present", out.Rule.Title)
	require.Len(t, out.Alerts, 1)
	assert.Equal(t, "sales", out.Alerts[0].Labels["team"])
	assert.NotContains(t, out.Alerts[0].Annotations["summary"], "glsa_abcdef", "annotations are redacted")
	assert.True(t, out.Redacted)
	require.Len(t, out.Silences, 1)
	assert.Equal(t, "sil-1", out.Silences[0].ID)
	assert.NotContains(t, string(result.Output), "SELECT secret", "the rule's query is never returned")
}
