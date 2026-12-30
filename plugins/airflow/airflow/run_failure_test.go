package airflow

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// textLog is the end of a log of Airflow 2.11.2: a task that raised one exception while it handled another, and what Airflow logs after it.
const textLog = `[2026-12-20T09:00:02.000+0000] {local_task_job_runner.py:123} INFO - ::group::Pre task execution logs
[2026-12-20T09:00:04.000+0000] {logging_mixin.py:190} ERROR - could not reach the cache
[2026-12-20T09:00:05.000+0000] {taskinstance.py:3336} ERROR - Task failed with exception
Traceback (most recent call last):
  File "/opt/airflow/dags/orders.py", line 7, in load
    rate = rates["EUR"]
           ~~~~~^^^^^^^
KeyError: 'EUR'

The above exception was the direct cause of the following exception:

Traceback (most recent call last):
  File "/opt/airflow/dags/orders.py", line 9, in load
    raise ValueError("no rate for EUR") from e
ValueError: no rate for EUR
[2026-12-20T09:00:05.100+0000] {taskinstance.py:1226} INFO - Marking task as FAILED. dag_id=orders, task_id=load
[2026-12-20T09:00:05.200+0000] {taskinstance.py:1599} ERROR - Failed when executing execute callback
Traceback (most recent call last):
  File "/opt/airflow/dags/orders.py", line 20, in notify
    chat.post()
ConnectionError: chat is down
[2026-12-20T09:00:05.300+0000] {local_task_job_runner.py:266} INFO - Task exited with return code 1
`

// structuredLog is the end of the same task's log as Airflow 3.4.1 sends it.
const structuredLog = `[
{"event": "::group::Log message source details"},
{"timestamp": "2026-12-20T09:00:04Z", "event": "could not reach the cache", "level": "error"},
{"timestamp": "2026-12-20T09:00:05Z", "event": "Task failed with exception", "level": "error", "error_detail": [
  {"exc_type": "ValueError", "exc_value": "no rate for EUR", "exc_notes": [], "syntax_error": null, "is_cause": false, "frames": [], "is_group": false, "exceptions": []},
  {"exc_type": "KeyError", "exc_value": "'EUR'", "exc_notes": [], "syntax_error": null, "is_cause": true, "frames": [], "is_group": false, "exceptions": []}]},
{"timestamp": "2026-12-20T09:00:06Z", "event": "Failed to run callback", "level": "error", "error_detail": [{"exc_type": "ConnectionError", "exc_value": "chat is down"}]}
]`

var failedLog = map[string]string{apiV1: textLog, apiV2: strings.Replace(structuredLog, "[\n", "[", 1)}

func failedEvents(t *testing.T, f *fakeAirflow) map[string]any {
	t.Helper()
	s := &Source{client: NewClient(ClientConfig{BaseURL: f.srv.URL, Username: "admin", Password: "admin"})}
	runs, err := s.client.ListDAGRuns(t.Context(), "orders", 0)
	require.NoError(t, err)
	s.readRunErrors(t.Context(), "orders", runs)
	out := map[string]any{}
	for _, e := range s.convertDAGRunsToRunHistory("mrn://asset/pipeline/airflow/orders", "orders", runs).Runs {
		if e.EventType == "START" {
			assert.NotContains(t, e.RunFacets, "errorMessage")
			continue
		}
		out[e.RunID] = e.RunFacets["errorMessage"]
	}
	return out
}

func TestRunErrorIsWhatTheFailedTaskRaised(t *testing.T) {
	for version, log := range failedLog {
		t.Run(version, func(t *testing.T) {
			f := newFakeAirflow(t, version)
			d := f.dag("orders", false, "{}")
			f.run("orders", "good", "success", "2026-12-20T09:10:00+00:00")
			f.run("orders", "bad", "failed", "2026-12-20T09:20:00+00:00")
			f.ti("orders", "bad", "extract", "success", 1)
			f.ti("orders", "bad", "load", "failed", 3)
			f.ti("orders", "bad", "report", "upstream_failed", 0)
			d.logs["bad/load/3"] = log

			assert.Equal(t, map[string]any{"good": nil, "bad": map[string]any{"message": "ValueError: no rate for EUR"}}, failedEvents(t, f))
			assert.Empty(t, f.callsTo(http.MethodGet, "/api/"+version+"/dags/orders/dagRuns/good/taskInstances"))
			asked := f.callsTo(http.MethodGet, "/api/"+version+"/dags/orders/dagRuns/bad/taskInstances")
			require.Len(t, asked, 1)
			assert.Equal(t, "failed", asked[0].Query.Get("state"))
		})
	}
}

func TestRunErrorsAreAskedOnlyForTheNewestFailedRuns(t *testing.T) {
	f := newFakeAirflow(t, apiV1)
	d := f.dag("orders", false, "{}")
	for i := range 6 {
		id := fmt.Sprintf("r%d", i)
		f.run("orders", id, "failed", "2026-12-20T09:20:00+00:00")
		f.ti("orders", id, "load", "failed", 1)
		d.logs[id+"/load/1"] = "[2026-12-20T09:00:05.000+0000] {x.py:1} ERROR - " + id
	}
	got := failedEvents(t, f)
	for id, want := range map[string]any{"r5": map[string]any{"message": "r5"}, "r3": map[string]any{"message": "r3"}, "r2": nil} {
		assert.Equal(t, want, got[id], id)
	}
}

func TestRunErrorsAreNotAskedForAgainWhenRefused(t *testing.T) {
	f := newFakeAirflow(t, apiV2)
	f.dag("orders", false, "{}")
	for _, id := range []string{"a", "b"} {
		f.run("orders", id, "failed", "2026-12-20T09:20:00+00:00")
		f.ti("orders", id, "load", "failed", 1)
	}
	refused := "/api/v2/dags/orders/dagRuns/b/taskInstances/load/logs/1"
	f.fail[refused] = http.StatusForbidden
	assert.Equal(t, map[string]any{"a": nil, "b": nil}, failedEvents(t, f))
	assert.Len(t, f.callsTo(http.MethodGet, refused), 1)
	assert.Empty(t, f.callsTo(http.MethodGet, "/api/v2/dags/orders/dagRuns/a/taskInstances"))
}

func TestTextFailure(t *testing.T) {
	for want, log := range map[string]string{
		"":                     "[2026-12-20T09:00:05.000+0000] {x.py:1} INFO - all is well",
		"exit code 9 from sh":  "[2026-12-20T09:00:05.000+0000] {x.py:1} ERROR - first\n[2026-12-20T09:00:05.000+0000] {x.py:1} ERROR - exit code 9 from sh\n[2026-12-20T09:00:06.000+0000] {x.py:1} INFO - done",
		"ValueError: from ops": "host1\nTraceback (most recent call last):\n  File \"x\", line 1\nValueError: from ops",
	} {
		assert.Equal(t, want, runError(textFailure(log)))
	}
	assert.Equal(t, "plain text", runError(structuredFailure([]byte(`["[2026-12-20T09:00:05.000+0000] {x.py:1} ERROR - plain text"]`))))
	assert.Empty(t, structuredFailure([]byte(`null`)))
}
