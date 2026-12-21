package prefect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeToolsPrefect is a stateful stand-in for the Prefect calls the tools and the trigger make. Its shapes follow what prefecthq/prefect:3.9.8 answered for the same calls: GET /deployments/name/{flow}/{deployment}, POST /deployments/{id}/pause_deployment, POST /deployments/{id}/create_flow_run, POST /flow_runs/{id}/set_state and POST /flow_runs/filter.
type fakeToolsPrefect struct {
	mu          sync.Mutex
	flows       map[string]string // id -> name
	deployments map[string]map[string]any
	runs        map[string]map[string]any
	// order is the run ids in creation order.
	order []string
	// rejectState makes set_state answer REJECT with this reason.
	rejectState string
	// failFilter makes /flow_runs/filter fail with a 500.
	failFilter bool
	created    []map[string]any
	filters    []map[string]any
	nextID     int
}

const (
	ordersFlowID      = "e5cbf9da-0267-486b-baf6-5f5fae8c4769"
	nightlyDeployment = "ba451168-3f2b-436a-8098-c83aa79e9857"
	onDemandFlowID    = "1f3c6a8e-1111-4c4a-9000-000000000001"
	brokenDeployment  = "0ef2d9dc-04d7-404e-84ec-d1861eb27f89"
	scheduledRunID    = "165da972-eb7e-4572-bf21-9ef572e6a89f"
	runningRunID      = "165da972-eb7e-4572-bf21-9ef572e6a8a0"
	completedRunID    = "165da972-eb7e-4572-bf21-9ef572e6a8a1"
	adhocRunID        = "165da972-eb7e-4572-bf21-9ef572e6a8a2"
)

func newFakeToolsPrefect() *fakeToolsPrefect {
	f := &fakeToolsPrefect{
		flows: map[string]string{ordersFlowID: "orders-etl", onDemandFlowID: "broken"},
		deployments: map[string]map[string]any{
			nightlyDeployment: {
				"id": nightlyDeployment, "name": "nightly", "flow_id": ordersFlowID, "paused": false, "updated": "2026-12-21T12:16:58.112000Z",
				"parameter_openapi_schema": map[string]any{"type": "object", "properties": map[string]any{}},
				"parameters":               map[string]any{"api_token": "s3cr3t-default"},
			},
			brokenDeployment: {
				"id": brokenDeployment, "name": "on-demand", "flow_id": onDemandFlowID, "paused": false, "updated": "2026-12-21T12:17:23.100000Z",
				"parameter_openapi_schema": map[string]any{"title": "Parameters", "type": "object", "properties": map[string]any{"rows": map[string]any{"default": 3, "position": 0, "title": "rows", "type": "integer"}}, "required": []any{}, "definitions": map[string]any{}},
			},
		},
		runs: map[string]map[string]any{},
	}
	f.addRun(scheduledRunID, "fearless-barnacle", ordersFlowID, nightlyDeployment, "SCHEDULED", "Scheduled", "", nil)
	f.addRun(runningRunID, "swift-otter", ordersFlowID, nightlyDeployment, "RUNNING", "Running", "", nil)
	f.addRun(completedRunID, "calm-heron", ordersFlowID, nightlyDeployment, "COMPLETED", "Completed", "", nil)
	f.addRun(adhocRunID, "upbeat-oriole", ordersFlowID, "", "RUNNING", "Running", "", nil)
	return f
}

// addRun adds a flow run; a deployment of "" is a run started without one, and a nil end leaves end_time null.
func (f *fakeToolsPrefect) addRun(id, name, flowID, deploymentID, stateType, stateName, message string, end *time.Time) {
	var dep any
	if deploymentID != "" {
		dep = deploymentID
	}
	var endTime any
	if end != nil {
		endTime = end.UTC().Format(time.RFC3339Nano)
	}
	f.runs[id] = map[string]any{
		"id": id, "name": name, "flow_id": flowID, "deployment_id": dep,
		"state_type": stateType, "state_name": stateName,
		"state":               map[string]any{"id": "state-" + id + "-" + stateType, "type": stateType, "name": stateName, "timestamp": "2026-12-21T12:17:05.138925Z", "message": nilIfEmpty(message)},
		"expected_start_time": "2026-12-21T12:17:05.138898Z", "start_time": nil, "end_time": endTime,
		"total_run_time": 0.0, "run_count": 0, "tags": []any{}, "work_queue_name": "default", "work_pool_name": "local-pool",
		"parameters": map[string]any{"api_token": "s3cr3t-run-value", "rows": 5},
	}
	f.order = append(f.order, id)
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (f *fakeToolsPrefect) start(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	return server.URL + "/api"
}

func (f *fakeToolsPrefect) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	path := strings.TrimPrefix(r.URL.Path, "/api")
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	notFound := func() { w.WriteHeader(http.StatusNotFound); _, _ = w.Write([]byte(`{"detail":"Not Found"}`)) }
	parts := strings.Split(strings.Trim(path, "/"), "/")

	switch {
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "deployments" && parts[1] == "name":
		for _, d := range f.deployments {
			if f.flows[d["flow_id"].(string)] == parts[2] && d["name"] == parts[3] {
				writeJSON(w, d)
				return
			}
		}
		notFound()
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "deployments":
		if d, ok := f.deployments[parts[1]]; ok {
			writeJSON(w, d)
			return
		}
		notFound()
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "deployments" && (parts[2] == "pause_deployment" || parts[2] == "resume_deployment"):
		d, ok := f.deployments[parts[1]]
		if !ok {
			notFound()
			return
		}
		d["paused"] = parts[2] == "pause_deployment"
		d["updated"] = time.Now().UTC().Format(time.RFC3339Nano)
		_, _ = w.Write([]byte("null"))
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "deployments" && parts[2] == "create_flow_run":
		d, ok := f.deployments[parts[1]]
		if !ok {
			notFound()
			return
		}
		f.created = append(f.created, body)
		f.nextID++
		id := fmt.Sprintf("34e9e64c-21c0-4c0a-93e9-45d38e08a%03d", f.nextID)
		f.addRun(id, "brave-falcon", d["flow_id"].(string), parts[1], "SCHEDULED", "Scheduled", "", nil)
		writeJSON(w, f.runs[id])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "flows":
		if name, ok := f.flows[parts[1]]; ok {
			writeJSON(w, map[string]any{"id": parts[1], "name": name})
			return
		}
		notFound()
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "flow_runs":
		if run, ok := f.runs[parts[1]]; ok {
			writeJSON(w, run)
			return
		}
		notFound()
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "flow_runs" && parts[2] == "set_state":
		run, ok := f.runs[parts[1]]
		if !ok {
			notFound()
			return
		}
		if f.rejectState != "" {
			writeJSON(w, map[string]any{"status": "REJECT", "details": map[string]any{"type": "reject_details", "reason": f.rejectState}, "state": run["state"]})
			return
		}
		state := body["state"].(map[string]any)
		typ := state["type"].(string)
		name := map[string]string{"CANCELLED": "Cancelled", "CANCELLING": "Cancelling"}[typ]
		run["state_type"], run["state_name"] = typ, name
		run["state"] = map[string]any{"id": "state-" + parts[1] + "-" + typ, "type": typ, "name": name, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "message": state["message"]}
		writeJSON(w, map[string]any{"status": "ACCEPT", "details": map[string]any{"type": "accept_details"}, "state": run["state"]})
	case r.Method == http.MethodPost && path == "/flow_runs/filter":
		f.filters = append(f.filters, body)
		if f.failFilter {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"exception_message":"Internal Server Error"}`))
			return
		}
		writeJSON(w, f.filterFailed(body))
	default:
		notFound()
	}
}

// filterFailed applies the parts of a flow run filter the trigger sends: state types, end_time.after_ and deployment_id.
func (f *fakeToolsPrefect) filterFailed(body map[string]any) []map[string]any {
	fr, _ := body["flow_runs"].(map[string]any)
	types := stringsAt(fr, "state", "type", "any_")
	after, _ := time.Parse(time.RFC3339Nano, stringAt(fr, "end_time", "after_"))
	deployments := stringsAt(fr, "deployment_id", "any_")
	out := []map[string]any{}
	for i := len(f.order) - 1; i >= 0; i-- {
		run := f.runs[f.order[i]]
		if len(types) > 0 && !contains(types, run["state_type"].(string)) {
			continue
		}
		end, _ := run["end_time"].(string)
		ended, err := time.Parse(time.RFC3339Nano, end)
		if err != nil || ended.Before(after) {
			continue
		}
		dep, _ := run["deployment_id"].(string)
		if dep == "" || (len(deployments) > 0 && !contains(deployments, dep)) {
			continue
		}
		out = append(out, run)
	}
	return out
}

func stringAt(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, _ := cur.(map[string]any)
		cur = mm[k]
	}
	s, _ := cur.(string)
	return s
}

func stringsAt(m map[string]any, keys ...string) []string {
	var cur any = m
	for _, k := range keys {
		mm, _ := cur.(map[string]any)
		cur = mm[k]
	}
	list, _ := cur.([]any)
	out := make([]string, 0, len(list))
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

func toolsConfig(host string, deployments ...string) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"host": host}
	if len(deployments) > 0 {
		list := make([]any, len(deployments))
		for i, d := range deployments {
			list[i] = d
		}
		cfg["tools"] = map[string]any{"deployments": list}
	}
	return cfg
}

func TestClient_RetriesWhenTheServerIsBusy(t *testing.T) {
	old := retryDelay
	retryDelay = time.Millisecond
	t.Cleanup(func() { retryDelay = old })

	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"exception_message":"Service Unavailable"}`))
			return
		}
		writeJSON(w, map[string]any{"id": "f", "name": "orders-etl"})
	}))
	t.Cleanup(server.Close)

	f, err := NewClient(ClientConfig{BaseURL: server.URL}).getFlow(context.Background(), "f")
	if err != nil || f.Name != "orders-etl" || calls != 3 {
		t.Fatalf("getFlow = %+v, %v after %d calls; want orders-etl after 3", f, err, calls)
	}

	calls = -10
	_, err = NewClient(ClientConfig{BaseURL: server.URL}).getFlow(context.Background(), "f")
	if err == nil || calls != -7 {
		t.Fatalf("a server busy for every try answered %v after %d calls; want an error after 3", err, calls+10)
	}
}
