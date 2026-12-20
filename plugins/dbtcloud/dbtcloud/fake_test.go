package dbtcloud

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	fakeAccount = 1001
	fakeToken   = "dbtc_test_token"
)

// fakeCloud is a dbt Cloud Administrative API serving the documented v2 and v3 calls the plugin makes, from in-memory objects, shaped as the published OpenAPI documents describe them.
type fakeCloud struct {
	t  *testing.T
	mu sync.Mutex

	projects  []map[string]any
	envs      map[int64][]map[string]any
	jobs      []map[string]any
	runs      []map[string]any
	artifacts map[string][]byte
	// failArtifact answers 500 for one "runID/name".
	failArtifact string
	posts        []fakePost
	nextRunID    int64
	srv          *httptest.Server
}

type fakePost struct {
	Path string
	Body map[string]any
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// newShopCloud is one project, shop, with a production and a development environment. Production has a nightly docs job (4001, the project's docs job), an hourly job (4002) whose latest successful run is newer, and a CI job (4003). Each job's latest successful run serves the testdata/shop artifacts.
func newShopCloud(t *testing.T) *fakeCloud {
	f := &fakeCloud{
		t: t,
		projects: []map[string]any{{
			"id": 2001, "account_id": fakeAccount, "name": "shop", "description": "Analytics for the shop",
			"dbt_project_subdirectory": "transform", "docs_job_id": 4001, "freshness_job_id": nil, "state": 1, "type": 0,
		}},
		envs: map[int64][]map[string]any{2001: {
			{"id": 3001, "account_id": fakeAccount, "project_id": 2001, "name": "Production", "dbt_version": "1.9.0-latest",
				"type": "deployment", "deployment_type": "production", "use_custom_branch": false, "custom_branch": nil, "state": 1},
			{"id": 3002, "account_id": fakeAccount, "project_id": 2001, "name": "Development", "dbt_version": "1.9.0-latest",
				"type": "development", "deployment_type": nil, "use_custom_branch": false, "state": 1},
		}},
		jobs: []map[string]any{
			fakeJob(4001, "Nightly build", "scheduled", []string{"dbt build", "dbt docs generate"}, true, "0 2 * * *"),
			fakeJob(4002, "Hourly orders", "scheduled", []string{"dbt build --select stg_orders"}, false, "0 * * * *"),
			fakeJob(4003, "CI check", "ci", []string{"dbt build --select state:modified+"}, false, ""),
		},
		runs: []map[string]any{
			fakeRun(5001, 4001, runSuccess, true),
			fakeRun(5002, 4002, runSuccess, false),
			fakeRun(5003, 4003, runSuccess, false),
		},
		artifacts: map[string][]byte{
			"5001/manifest.json":    readTestdata(t, "shop/manifest.json"),
			"5001/catalog.json":     readTestdata(t, "shop/catalog.json"),
			"5001/run_results.json": readTestdata(t, "shop/run_results.json"),
			"5002/manifest.json":    readTestdata(t, "shop/manifest.json"),
			"5002/run_results.json": readTestdata(t, "shop/run_results_hourly.json"),
		},
		nextRunID: 6000,
	}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func fakeJob(id int64, name, jobType string, steps []string, docs bool, cron string) map[string]any {
	return map[string]any{
		"id": id, "account_id": fakeAccount, "project_id": 2001, "environment_id": 3001, "name": name, "description": "",
		"dbt_version": nil, "execute_steps": steps, "generate_docs": docs, "run_generate_sources": false, "job_type": jobType,
		"state": 1, "updated_at": "2026-11-30T09:00:00.000000Z",
		"settings": map[string]any{"target_name": "prod", "threads": 4},
		"triggers": map[string]any{"schedule": cron != "", "github_webhook": false},
		"schedule": map[string]any{"cron": cron, "timezone": "UTC"},
	}
}

func fakeRun(id, jobID int64, status int, docs bool) map[string]any {
	return map[string]any{
		"id": id, "account_id": fakeAccount, "project_id": 2001, "environment_id": 3001, "job_definition_id": jobID,
		"status": status, "status_message": nil, "has_docs_generated": docs, "git_branch": "main", "git_sha": "3f2a1c9",
		"created_at": "2026-12-01 10:00:00.000000+00:00", "updated_at": "2026-12-01 10:05:00.000000+00:00",
		"finished_at": "2026-12-01T10:05:00Z", "in_progress": false, "can_retry": false,
		"trigger": map[string]any{"cause": "Kicked off from schedule", "job_definition_id": jobID},
		"job":     map[string]any{"name": fmt.Sprintf("job %d", jobID)},
		"run_steps": []map[string]any{
			{"index": 1, "name": "Clone git repository", "status": runSuccess, "logs": "Cloned\n", "run_id": id, "account_id": fakeAccount},
			{"index": 2, "name": "Invoke dbt with `dbt build`", "status": runSuccess, "logs": "Running with dbt=1.9.4\nDone.\n", "run_id": id, "account_id": fakeAccount},
		},
	}
}

func (f *fakeCloud) config(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"access_url": f.srv.URL, "account_id": fakeAccount, "api_token": fakeToken}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func (f *fakeCloud) run(id int64) map[string]any {
	for _, r := range f.runs {
		if toInt64(r["id"]) == id {
			return r
		}
	}
	return nil
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

var (
	reEnvs      = regexp.MustCompile(`^/api/v3/accounts/1001/projects/(\d+)/environments/$`)
	reJob       = regexp.MustCompile(`^/api/v2/accounts/1001/jobs/(\d+)/$`)
	reTrigger   = regexp.MustCompile(`^/api/v2/accounts/1001/jobs/(\d+)/run/$`)
	reRun       = regexp.MustCompile(`^/api/v2/accounts/1001/runs/(\d+)/$`)
	reCancel    = regexp.MustCompile(`^/api/v2/accounts/1001/runs/(\d+)/cancel/$`)
	reRetry     = regexp.MustCompile(`^/api/v2/accounts/1001/runs/(\d+)/retry/$`)
	reArtifact  = regexp.MustCompile(`^/api/v2/accounts/1001/runs/(\d+)/artifacts/(.+)$`)
	reNotNumber = regexp.MustCompile(`\D`)
)

func writeEnvelope(w http.ResponseWriter, data any, total int) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": map[string]any{"code": 200, "is_success": true, "user_message": "Success!", "developer_message": ""},
		"data":   data,
		"extra":  map[string]any{"filters": map[string]any{}, "order_by": "id", "pagination": map[string]any{"count": total, "total_count": total}},
	})
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"code": code, "is_success": false, "user_message": msg, "developer_message": ""}, "data": nil})
}

func (f *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Token "+fakeToken {
		writeError(w, http.StatusUnauthorized, "Invalid token.")
		return
	}
	q := r.URL.Query()
	path := r.URL.Path
	id := func(re *regexp.Regexp) int64 {
		n, _ := strconv.ParseInt(re.FindStringSubmatch(path)[1], 10, 64)
		return n
	}
	switch {
	case r.Method == http.MethodGet && path == "/api/v3/accounts/1001/projects/":
		writeEnvelope(w, f.projects, len(f.projects))
	case r.Method == http.MethodGet && reEnvs.MatchString(path):
		envs := f.envs[id(reEnvs)]
		writeEnvelope(w, envs, len(envs))
	case r.Method == http.MethodGet && path == "/api/v2/accounts/1001/jobs/":
		var out []map[string]any
		for _, j := range f.jobs {
			if strconv.FormatInt(toInt64(j["project_id"]), 10) == q.Get("project_id") {
				out = append(out, j)
			}
		}
		writeEnvelope(w, out, len(out))
	case r.Method == http.MethodGet && reJob.MatchString(path):
		for _, j := range f.jobs {
			if toInt64(j["id"]) == id(reJob) {
				writeEnvelope(w, j, 1)
				return
			}
		}
		writeError(w, http.StatusNotFound, "Job not found")
	case r.Method == http.MethodGet && path == "/api/v2/accounts/1001/runs/":
		if q.Get("order_by") != "-id" || reNotNumber.MatchString(q.Get("limit")) {
			writeError(w, http.StatusBadRequest, "unexpected query "+r.URL.RawQuery)
			return
		}
		var out []map[string]any
		for _, run := range f.runs {
			if j := q.Get("job_definition_id"); j != "" && strconv.FormatInt(toInt64(run["job_definition_id"]), 10) != j {
				continue
			}
			if s := q.Get("status"); s != "" && strconv.FormatInt(toInt64(run["status"]), 10) != s {
				continue
			}
			out = append(out, run)
		}
		slices.SortFunc(out, func(a, b map[string]any) int { return compareID(toInt64(b["id"]), toInt64(a["id"])) })
		limit, _ := strconv.Atoi(q.Get("limit"))
		if len(out) > limit {
			out = out[:limit]
		}
		writeEnvelope(w, out, len(out))
	case r.Method == http.MethodGet && reArtifact.MatchString(path):
		m := reArtifact.FindStringSubmatch(path)
		key := m[1] + "/" + m[2]
		if key == f.failArtifact {
			writeError(w, http.StatusInternalServerError, "Internal error")
			return
		}
		data, ok := f.artifacts[key]
		if !ok {
			writeError(w, http.StatusNotFound, "The requested artifact was not found.")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	case r.Method == http.MethodGet && reRun.MatchString(path):
		if run := f.run(id(reRun)); run != nil {
			writeEnvelope(w, run, 1)
			return
		}
		writeError(w, http.StatusNotFound, "Run not found")
	case r.Method == http.MethodPost && (reTrigger.MatchString(path) || reCancel.MatchString(path) || reRetry.MatchString(path)):
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		f.posts = append(f.posts, fakePost{Path: path, Body: body})
		switch {
		case reTrigger.MatchString(path):
			f.nextRunID++
			run := fakeRun(f.nextRunID, id(reTrigger), runQueued, false)
			f.runs = append(f.runs, run)
			writeEnvelope(w, run, 1)
		case reCancel.MatchString(path):
			run := f.run(id(reCancel))
			run["status"] = runCancelled
			writeEnvelope(w, run, 1)
		default:
			old := f.run(id(reRetry))
			f.nextRunID++
			run := fakeRun(f.nextRunID, toInt64(old["job_definition_id"]), runQueued, false)
			f.runs = append(f.runs, run)
			writeEnvelope(w, run, 1)
		}
	default:
		f.t.Errorf("fake dbt Cloud: unexpected %s %s", r.Method, r.URL)
		writeError(w, http.StatusNotFound, "unexpected request "+strings.ReplaceAll(path, "\n", ""))
	}
}
