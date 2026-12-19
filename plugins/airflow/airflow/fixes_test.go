package airflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// airflow2Server answers the endpoints discovery reads with bodies shaped like Airflow 2.10's, which sends retries, pool_slots and priority_weight as decimals such as 2.0, class_ref as an object and execution_timeout as a TimeDelta object. A paused DAG is listed only when only_active is not asked for, and every path requested is recorded.
func airflow2Server(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/dags":
			if r.URL.Query().Get("only_active") == "true" {
				_, _ = w.Write([]byte(`{"dags":[{"dag_id":"orders_etl","is_paused":false,"is_active":true,"owners":["data"],"tags":[]}],"total_entries":1}`))
				return
			}
			_, _ = w.Write([]byte(`{"dags":[{"dag_id":"orders_etl","is_paused":false,"is_active":true,"owners":["data"],"tags":[]},{"dag_id":"old_dag","is_paused":true,"is_active":true,"owners":["data"],"tags":[]}],"total_entries":2}`))
		case "/api/v1/dags/orders_etl/tasks":
			_, _ = w.Write([]byte(`{"tasks":[` +
				`{"task_id":"load","class_ref":{"class_name":"PythonOperator","module_path":"airflow.operators.python"},"operator_name":"PythonOperator","trigger_rule":"all_success","retries":2.0,"pool":"default_pool","pool_slots":1.0,"priority_weight":1.0,"execution_timeout":null,"downstream_task_ids":[]},` +
				`{"task_id":"slow","class_ref":{"class_name":"BashOperator","module_path":"airflow.operators.bash"},"operator_name":"BashOperator","trigger_rule":"all_success","retries":0.0,"pool":"default_pool","pool_slots":1.0,"priority_weight":1.0,"execution_timeout":{"__type":"TimeDelta","days":0,"seconds":1800,"microseconds":0},"downstream_task_ids":[]}` +
				`],"total_entries":2}`))
		case "/api/v1/dags/old_dag/tasks":
			_, _ = w.Write([]byte(`{"tasks":[],"total_entries":0}`))
		case "/api/v1/dags/orders_etl/dagRuns", "/api/v1/dags/old_dag/dagRuns":
			_, _ = w.Write([]byte(`{"dag_runs":[],"total_entries":0}`))
		case "/api/v1/datasets":
			_, _ = w.Write([]byte(`{"datasets":[{"id":1,"uri":"s3://bucket/orders","created_at":"2026-01-01T00:00:00+00:00","updated_at":"2026-01-01T00:00:00+00:00","consuming_dags":[],"producing_tasks":[{"dag_id":"orders_etl","task_id":"load"}]}],"total_entries":1}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &paths
}

func assetsByType(result *pluginsdk.DiscoveryResult) map[string][]pluginsdk.Asset {
	out := map[string][]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[a.Type] = append(out[a.Type], a)
	}
	return out
}

// TestTaskCollectionDecodesAirflow210 checks a tasks response recorded from Airflow 2.10.5 decodes with every task and its retries.
func TestTaskCollectionDecodesAirflow210(t *testing.T) {
	body, err := os.ReadFile("testdata/airflow-2.10-tasks.json")
	require.NoError(t, err)
	var tasks TaskCollection
	require.NoError(t, json.Unmarshal(body, &tasks))
	require.Len(t, tasks.Tasks, 3)
	assert.Equal(t, "EmptyOperator", tasks.Tasks[0].ClassRef.ClassName)
}

// TestTaskCollectionDecodesAirflow34 checks a tasks response recorded from Airflow 3.4.1, which sends retry_exponential_backoff as a number (0.0) where earlier releases sent a bool, decodes with every task.
func TestTaskCollectionDecodesAirflow34(t *testing.T) {
	body, err := os.ReadFile("testdata/airflow-3.4-tasks.json")
	require.NoError(t, err)
	var tasks TaskCollection
	require.NoError(t, json.Unmarshal(body, &tasks))
	require.Len(t, tasks.Tasks, 3)
	assert.Equal(t, "extract", tasks.Tasks[0].TaskID)
	assert.Equal(t, []string{"transform"}, tasks.Tasks[0].DownstreamTaskIDs)
}

// TestDiscoverDecimalRetries checks a task whose retries arrives as a decimal, as Airflow 2 sends it, is still discovered with its retry count.
func TestDiscoverDecimalRetries(t *testing.T) {
	srv, _ := airflow2Server(t)
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{
		"host": srv.URL, "username": "admin", "password": "admin",
		"discover_dags": true, "discover_tasks": true, "discover_datasets": true, "include_run_history": true, "only_active": true,
	})
	require.NoError(t, err)
	tasks := map[string]pluginsdk.Asset{}
	for _, a := range assetsByType(result)["Task"] {
		tasks[*a.Name] = a
	}
	require.Contains(t, tasks, "load", "the task should be discovered")
	require.Contains(t, tasks, "slow", "a task with an execution_timeout should be discovered")
	assert.EqualValues(t, 2, tasks["load"].Metadata["retries"])
}

// TestDiscoverAppliesDocumentedDefaults checks a config with only the host and credentials discovers DAGs, tasks and datasets, as the documented defaults promise.
func TestDiscoverAppliesDocumentedDefaults(t *testing.T) {
	srv, paths := airflow2Server(t)
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{
		"host": srv.URL, "username": "admin", "password": "admin",
	})
	require.NoError(t, err)
	byType := assetsByType(result)
	require.Len(t, byType["Pipeline"], 1, "discover_dags should default to true and only_active should leave out the paused DAG")
	assert.Equal(t, "orders_etl", *byType["Pipeline"][0].Name)
	assert.Len(t, byType["Task"], 2, "discover_tasks should default to true")
	assert.Contains(t, *paths, "/api/v1/dags/orders_etl/dagRuns", "include_run_history should default to true")
	assert.NotEmpty(t, result.Assets, "a minimal config should discover something")
	var datasets int
	for _, a := range result.Assets {
		if a.Type != "Pipeline" && a.Type != "Task" {
			datasets++
		}
	}
	assert.Equal(t, 1, datasets, "discover_datasets should default to true")
}
