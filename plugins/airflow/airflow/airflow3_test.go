package airflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// airflow3Server replays responses recorded from Airflow 3.1.0 (testdata/airflow3): only /api/v2 exists, it takes a JWT from /auth/token and refuses basic auth, as Airflow 3's simple auth manager does. With authEverywhere it also refuses /api/v2/version without a valid token, as a proxy in front of Airflow that checks every path does. It honours the query parameters the plugin sends for DAG runs (order_by=-run_after, run_after_gte) and serves the recorded recent run as due an hour ago so the recorded file does not age out. It records every request line.
func airflow3Server(t *testing.T, authEverywhere bool) (*httptest.Server, func() []string) {
	t.Helper()
	const jwt = "airflow3-test-jwt"
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		authorised := r.Header.Get("Authorization") == "Bearer "+jwt
		switch {
		case r.URL.Path == "/api/v2/version":
			if authEverywhere && !authorised {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"Not authenticated"}`))
				return
			}
			_, _ = w.Write([]byte(`{"version":"3.1.0","git_version":null}`))
			return
		case r.URL.Path == "/auth/token" && r.Method == http.MethodPost:
			var creds struct{ Username, Password string }
			_ = json.NewDecoder(r.Body).Decode(&creds)
			if creds.Username != "admin" || creds.Password != "admin" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"Invalid credentials"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"access_token":"` + jwt + `"}`))
			return
		case !strings.HasPrefix(r.URL.Path, "/api/v2/"):
			if authEverywhere && !authorised {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"Not authenticated"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":"Not Found"}`))
			return
		}
		if !authorised {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"Not authenticated"}`))
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/api/v2/")
		file := ""
		switch {
		case p == "dags":
			file = "dags.json"
		case p == "assets":
			file = "assets.json"
		case strings.HasSuffix(p, "/tasks"):
			file = "tasks-" + strings.TrimSuffix(strings.TrimPrefix(p, "dags/"), "/tasks") + ".json"
		case strings.HasSuffix(p, "/dagRuns"):
			file = "dagruns-" + strings.TrimSuffix(strings.TrimPrefix(p, "dags/"), "/dagRuns") + ".json"
		}
		body, err := os.ReadFile("testdata/airflow3/" + file)
		if file == "" || err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasSuffix(p, "/dagRuns") {
			body = filterRuns(t, body, r.URL.Query())
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// filterRuns applies run_after_gte and order_by=-run_after to recorded DAG runs, after moving the recorded run that is due recently (logical_date null) to an hour ago.
func filterRuns(t *testing.T, body []byte, q url.Values) []byte {
	t.Helper()
	var page struct {
		DagRuns    []map[string]any `json:"dag_runs"`
		TotalCount int              `json:"total_entries"`
	}
	require.NoError(t, json.Unmarshal(body, &page))
	recent := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	var kept []map[string]any
	for _, run := range page.DagRuns {
		if run["logical_date"] == nil {
			run["run_after"] = recent
		}
		if gte := q.Get("run_after_gte"); gte != "" {
			from, err := time.Parse(time.RFC3339, gte)
			require.NoError(t, err)
			at, err := time.Parse(time.RFC3339, run["run_after"].(string))
			require.NoError(t, err)
			if at.Before(from) {
				continue
			}
		}
		kept = append(kept, run)
	}
	if q.Get("order_by") == "-run_after" {
		sort.SliceStable(kept, func(i, j int) bool { return kept[i]["run_after"].(string) > kept[j]["run_after"].(string) })
	}
	out, err := json.Marshal(map[string]any{"dag_runs": kept, "total_entries": len(kept)})
	require.NoError(t, err)
	return out
}

// TestDiscoverAirflow3 checks the plugin finds Airflow 3's /api/v2 by itself and signs in for a JWT with the username and password. It must catalogue the same DAGs, tasks, assets and lineage as on Airflow 2, with Airflow 3's assets read as datasets, and only the DAG runs due within run_history_days.
func TestDiscoverAirflow3(t *testing.T) {
	srv, seen := airflow3Server(t, false)
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{
		"host": srv.URL, "username": "admin", "password": "admin",
	})
	require.NoError(t, err)

	byMRN := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		byMRN[*a.MRN] = a
	}
	for _, m := range []string{
		"mrn://asset/pipeline/airflow/orders_etl", "mrn://asset/pipeline/airflow/orders_report", "mrn://asset/pipeline/airflow/cleanup",
		"mrn://asset/task/airflow/orders_etl.extract", "mrn://asset/task/airflow/orders_etl.transform", "mrn://asset/task/airflow/orders_etl.load",
		"mrn://asset/task/airflow/orders_report.report", "mrn://asset/task/airflow/cleanup.purge",
	} {
		assert.Contains(t, byMRN, m)
	}
	etl := byMRN["mrn://asset/pipeline/airflow/orders_etl"]
	assert.Equal(t, true, etl.Metadata["is_active"], "a DAG that is not stale is active")
	assert.Equal(t, "0 0 * * *", etl.Metadata["schedule_interval"], "Airflow 3's timetable summary")
	assert.Equal(t, "Asset", byMRN["mrn://asset/pipeline/airflow/orders_report"].Metadata["schedule_interval"])
	assert.EqualValues(t, 2, byMRN["mrn://asset/task/airflow/orders_etl.transform"].Metadata["retries"])
	assert.Len(t, result.Assets, 11, "3 DAGs, 5 tasks and 3 assets")

	edges := map[string]bool{}
	for _, e := range result.Lineage {
		edges[e.Source+" -"+e.Type+"-> "+e.Target] = true
	}
	assert.True(t, edges["mrn://asset/task/airflow/orders_etl.load -PRODUCES-> mrn://asset/table/postgresql@host=warehouse:5432/e2e.public.orders"], "producing task to asset")
	assert.True(t, edges["mrn://asset/table/postgresql@host=warehouse:5432/e2e.public.orders -FEEDS-> mrn://asset/pipeline/airflow/orders_report"], "asset to the DAG it schedules")
	assert.True(t, edges["mrn://asset/task/airflow/orders_etl.extract -DEPENDS_ON-> mrn://asset/task/airflow/orders_etl.transform"])

	var tokenCalls int
	for _, line := range seen() {
		if strings.HasPrefix(line, "POST /auth/token") {
			tokenCalls++
		}
		assert.False(t, strings.Contains(line, "/api/v1/"), "no /api/v1 call on Airflow 3: %s", line)
	}
	assert.Equal(t, 1, tokenCalls, "one sign-in per run")

	// Runs: only the recent run is within run_history_days; the old one (logical date January 2026) is left out by run_after_gte.
	assert.Equal(t, 1, etl.Metadata["run_count"])
	assert.Equal(t, "e2e-run-2", etl.Metadata["last_run_id"])
	assert.Equal(t, "failed", etl.Metadata["last_run_state"])
	assert.NotEmpty(t, etl.Metadata["last_run_date"], "an asset-free manual run has no logical date, so its run_after is the run date")
	var runsQuery string
	for _, line := range seen() {
		if strings.HasPrefix(line, "GET /api/v2/dags/orders_etl/dagRuns?") {
			runsQuery = line
		}
	}
	assert.Contains(t, runsQuery, "order_by=-run_after")
	assert.Contains(t, runsQuery, "run_after_gte=")
	var events []pluginsdk.RunHistoryEvent
	for _, h := range result.RunHistory {
		if h.AssetMRN == "mrn://asset/pipeline/airflow/orders_etl" {
			events = append(events, h.Runs...)
		}
	}
	require.Len(t, events, 1)
	assert.Equal(t, "e2e-run-2", events[0].RunID)
	assert.Equal(t, "FAIL", events[0].EventType)
}

// TestDiscoverAirflow3BehindAuthenticatingProxy checks the version probe carries the credentials, so an Airflow 3 behind a proxy that refuses every unauthenticated path is still found.
func TestDiscoverAirflow3BehindAuthenticatingProxy(t *testing.T) {
	srv, _ := airflow3Server(t, true)
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"host": srv.URL, "api_token": "airflow3-test-jwt"})
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)
}

// TestDiscoverFailsWhenNeitherAPIAnswers checks a server that answers neither version path fails the run with both paths and their statuses, rather than a misleading error from one API.
func TestDiscoverFailsWhenNeitherAPIAnswers(t *testing.T) {
	srv, _ := airflow3Server(t, true)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"host": srv.URL, "api_token": "wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "/api/v2/version")
	assert.Contains(t, err.Error(), "/api/v1/version")
	assert.Contains(t, err.Error(), "401")
}

// TestDiscoverAirflow3WithAPIToken checks a configured API token is sent as the bearer token without signing in.
func TestDiscoverAirflow3WithAPIToken(t *testing.T) {
	srv, seen := airflow3Server(t, false)
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"host": srv.URL, "api_token": "airflow3-test-jwt"})
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)
	for _, line := range seen() {
		assert.False(t, strings.HasPrefix(line, "POST /auth/token"), "no sign-in with an API token")
	}
}

// TestDiscoverAirflow3BadCredentials checks a refused sign-in fails the run with Airflow's reason.
func TestDiscoverAirflow3BadCredentials(t *testing.T) {
	srv, _ := airflow3Server(t, false)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"host": srv.URL, "username": "admin", "password": "wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Invalid credentials")
}
