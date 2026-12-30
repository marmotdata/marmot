package airflow

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeAirflow is a small stateful Airflow REST API for the tools and the trigger, speaking /api/v1 like Airflow 2 or /api/v2 like Airflow 3. Its response shapes follow the stable REST API reference of each line: Airflow 2 sends execution_date beside logical_date and plain-text logs, Airflow 3 sends run_after, may leave logical_date null, signs in through /auth/token and sends logs as JSON lines.
type fakeAirflow struct {
	t       *testing.T
	version string
	srv     *httptest.Server

	mu    sync.Mutex
	dags  map[string]*fakeDAG
	calls []fakeCall
	// fail answers every request for a path with this status.
	fail map[string]int
}

type fakeDAG struct {
	paused bool
	params string
	runs   []map[string]any
	// tis holds each run's task instances by run ID.
	tis map[string][]map[string]any
	// logs holds each task's log text by run ID and task ID.
	logs map[string]string
}

type fakeCall struct {
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
	Accept string
}

func newFakeAirflow(t *testing.T, version string) *fakeAirflow {
	f := &fakeAirflow{t: t, version: version, dags: map[string]*fakeDAG{}, fail: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAirflow) dag(id string, paused bool, params string) *fakeDAG {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := &fakeDAG{paused: paused, params: params, tis: map[string][]map[string]any{}, logs: map[string]string{}}
	f.dags[id] = d
	return d
}

// run adds a run, newest first, in this API's shape.
func (f *fakeAirflow) run(dagID, runID, state, end string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := map[string]any{"dag_id": dagID, "dag_run_id": runID, "state": state, "run_type": "manual", "start_date": "2026-12-20T09:00:00+00:00", "conf": map[string]any{"secret": "s3cr3t"}, "note": nil}
	if end != "" {
		r["end_date"] = end
	} else {
		r["end_date"] = nil
	}
	if f.version == apiV1 {
		r["logical_date"], r["execution_date"] = "2026-12-20T09:00:00+00:00", "2026-12-20T09:00:00+00:00"
	} else {
		r["logical_date"], r["run_after"] = nil, "2026-12-20T09:00:00Z"
	}
	f.dags[dagID].runs = append([]map[string]any{r}, f.dags[dagID].runs...)
}

func (f *fakeAirflow) ti(dagID, runID, taskID, state string, try int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dags[dagID].tis[runID] = append(f.dags[dagID].tis[runID], map[string]any{
		"task_id": taskID, "dag_run_id": runID, "map_index": -1, "state": state, "try_number": try,
		"start_date": "2026-12-20T09:00:01+00:00", "end_date": "2026-12-20T09:00:05+00:00", "duration": 4.0, "operator": "BashOperator",
	})
}

func (f *fakeAirflow) config(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"host": f.srv.URL, "username": "admin", "password": "admin", "zone": "prod"}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func (f *fakeAirflow) callsTo(method, path string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.Method == method && c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeAirflow) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeAirflow) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		_ = json.Unmarshal(data, &body)
	}
	f.calls = append(f.calls, fakeCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body, Accept: r.Header.Get("Accept")})

	switch {
	case r.URL.Path == "/api/"+f.version+"/version":
		f.writeJSON(w, 200, map[string]any{"version": map[string]string{apiV1: "2.11.2", apiV2: "3.4.1"}[f.version]})
		return
	case f.version == apiV2 && r.URL.Path == "/auth/token":
		f.writeJSON(w, 201, map[string]any{"access_token": "jwt"})
		return
	case !strings.HasPrefix(r.URL.Path, "/api/"+f.version+"/"):
		f.writeJSON(w, 404, map[string]any{"detail": "Not Found"})
		return
	}
	if f.version == apiV2 && r.Header.Get("Authorization") != "Bearer jwt" {
		f.writeJSON(w, 401, map[string]any{"detail": "Not authenticated"})
		return
	}
	if status, ok := f.fail[r.URL.Path]; ok {
		f.writeJSON(w, status, map[string]any{"detail": "failing on purpose"})
		return
	}

	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/"+f.version+"/"), "/")
	if len(parts) < 2 || parts[0] != "dags" {
		f.writeJSON(w, 404, map[string]any{"detail": "Not Found"})
		return
	}
	dagID := parts[1]
	rest := parts[2:]
	d := f.dags[dagID]
	if d == nil && dagID != "~" {
		f.writeJSON(w, 404, map[string]any{"detail": fmt.Sprintf("DAG %s not found", dagID)})
		return
	}

	switch {
	case len(rest) == 0 && r.Method == http.MethodGet:
		f.writeJSON(w, 200, map[string]any{"dag_id": dagID, "is_paused": d.paused, "is_active": true})
	case len(rest) == 0 && r.Method == http.MethodPatch:
		if r.URL.Query().Get("update_mask") != "is_paused" {
			f.writeJSON(w, 400, map[string]any{"detail": "update_mask must be is_paused"})
			return
		}
		d.paused = body["is_paused"].(bool)
		f.writeJSON(w, 200, map[string]any{"dag_id": dagID, "is_paused": d.paused})
	case len(rest) == 1 && rest[0] == "details":
		f.writeJSON(w, 200, map[string]any{"dag_id": dagID, "is_paused": d.paused, "params": json.RawMessage(d.params)})
	case len(rest) == 1 && rest[0] == "dagRuns" && r.Method == http.MethodGet:
		f.listRuns(w, r, dagID)
	case len(rest) == 1 && rest[0] == "dagRuns" && r.Method == http.MethodPost:
		if f.version == apiV2 {
			if _, ok := body["logical_date"]; !ok {
				f.writeJSON(w, 422, map[string]any{"detail": []any{map[string]any{"msg": "Field required", "loc": []any{"body", "logical_date"}}}})
				return
			}
		}
		id := fmt.Sprintf("manual__%d", len(d.runs)+1)
		d.runs = append([]map[string]any{{"dag_id": dagID, "dag_run_id": id, "state": "queued", "run_type": "manual", "conf": body["conf"], "note": body["note"]}}, d.runs...)
		f.writeJSON(w, 200, d.runs[0])
	case len(rest) == 2 && rest[0] == "dagRuns":
		for _, run := range d.runs {
			if run["dag_run_id"] == rest[1] {
				f.writeJSON(w, 200, run)
				return
			}
		}
		f.writeJSON(w, 404, map[string]any{"detail": "DAGRun not found"})
	case len(rest) == 3 && rest[0] == "dagRuns" && rest[2] == "taskInstances":
		tis := d.tis[rest[1]]
		f.writeJSON(w, 200, map[string]any{"task_instances": tis, "total_entries": len(tis)})
	case len(rest) == 4 && rest[0] == "dagRuns" && rest[2] == "taskInstances":
		for _, ti := range d.tis[rest[1]] {
			if ti["task_id"] == rest[3] {
				f.writeJSON(w, 200, ti)
				return
			}
		}
		f.writeJSON(w, 404, map[string]any{"detail": "Task instance not found"})
	case len(rest) == 6 && rest[0] == "dagRuns" && rest[4] == "logs":
		text, ok := d.logs[rest[1]+"/"+rest[3]+"/"+rest[5]]
		if !ok {
			f.writeJSON(w, 404, map[string]any{"detail": "Log not found"})
			return
		}
		if f.version == apiV1 {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, text)
			return
		}
		var lines []any
		if strings.HasPrefix(text, "[{") {
			// A log given in the shape Airflow 3 sends.
			_ = json.Unmarshal([]byte(text), &lines)
			text = ""
		}
		for _, l := range strings.Split(text, "\n") {
			lines = append(lines, map[string]any{"timestamp": "2026-12-20T09:00:02Z", "level": "info", "event": l})
		}
		f.writeJSON(w, 200, map[string]any{"content": lines, "continuation_token": nil})
	case len(rest) == 1 && rest[0] == "clearTaskInstances" && r.Method == http.MethodPost:
		f.clear(w, d, dagID, body)
	default:
		f.writeJSON(w, 404, map[string]any{"detail": "Not Found"})
	}
}

func (f *fakeAirflow) listRuns(w http.ResponseWriter, r *http.Request, dagID string) {
	q := r.URL.Query()
	var all []map[string]any
	if dagID == "~" {
		for _, d := range f.dags {
			all = append(all, d.runs...)
		}
	} else {
		all = f.dags[dagID].runs
	}
	var out []map[string]any
	for _, run := range all {
		if s := q.Get("state"); s != "" && run["state"] != s {
			continue
		}
		if gte := q.Get("end_date_gte"); gte != "" {
			end, _ := run["end_date"].(string)
			if end == "" || normTime(end) < normTime(gte) {
				continue
			}
		}
		out = append(out, run)
	}
	limit := len(out)
	if n, err := fmt.Sscan(q.Get("limit"), &limit); n == 0 || err != nil {
		limit = len(out)
	}
	if limit < len(out) {
		out = out[:limit]
	}
	f.writeJSON(w, 200, map[string]any{"dag_runs": out, "total_entries": len(out)})
}

// normTime makes an RFC 3339 time with a +00:00 or Z suffix compare as text.
func normTime(s string) string {
	return strings.TrimSuffix(strings.TrimSuffix(s, "Z"), "+00:00")
}

func (f *fakeAirflow) clear(w http.ResponseWriter, d *fakeDAG, dagID string, body map[string]any) {
	runID, _ := body["dag_run_id"].(string)
	dry, ok := body["dry_run"].(bool)
	if !ok {
		// Airflow 2's dry_run defaults to true.
		dry = true
	}
	var only []string
	if ids, ok := body["task_ids"].([]any); ok {
		for _, id := range ids {
			only = append(only, id.(string))
		}
	}
	var out []map[string]any
	for _, ti := range d.tis[runID] {
		if ti["state"] != "failed" || (len(only) > 0 && ti["task_id"] != only[0]) {
			continue
		}
		ref := map[string]any{"dag_id": dagID, "dag_run_id": runID, "task_id": ti["task_id"]}
		if f.version == apiV2 {
			ref["map_index"], ref["state"] = -1, "failed"
		}
		out = append(out, ref)
		if !dry {
			ti["state"] = nil
		}
	}
	if !dry && len(out) > 0 {
		for _, run := range d.runs {
			if run["dag_run_id"] == runID {
				run["state"] = "queued"
			}
		}
	}
	f.writeJSON(w, 200, map[string]any{"task_instances": out, "total_entries": len(out)})
}
