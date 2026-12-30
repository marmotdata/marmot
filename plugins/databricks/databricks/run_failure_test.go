package databricks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	runGet    = "/api/2.2/jobs/runs/get"
	runOutput = "/api/2.2/jobs/runs/get-output"
)

func failedRunError(t *testing.T, f *fakeWorkspace) any {
	t.Helper()
	result, err := f.source().Discover(t.Context(), f.config(nil))
	require.NoError(t, err)
	require.Len(t, result.RunHistory, 1)
	runs := result.RunHistory[0].Runs
	return runs[len(runs)-1].RunFacets["errorMessage"]
}

func TestRunErrorFallsBackToTheStateMessage(t *testing.T) {
	for _, in := range []route{
		{Name: "run 5002", Path: runGet, Query: map[string]string{"run_id": "5002"}},
		{Name: "output of 50022", Path: runOutput, Query: map[string]string{"run_id": "50022"}},
	} {
		t.Run(in.Name, func(t *testing.T) {
			f := newFake(t)
			in.Method, in.Status, in.Response = http.MethodGet, http.StatusForbidden, json.RawMessage(`{"error_code":"PERMISSION_DENIED","message":"no"}`)
			f.override(in)
			assert.Equal(t, map[string]any{"message": "Task load failed with message: workload failed."}, failedRunError(t, f))
		})
	}
}

func TestRunErrorsAreAskedOnlyForTheNewestFailedRuns(t *testing.T) {
	f := newFake(t)
	var runs []string
	for i := range 10 {
		id, result := 5100-i, "FAILED"
		switch i {
		case 0, 2:
			result = "SUCCESS"
		case 1:
			result = "CANCELED"
		}
		runs = append(runs, fmt.Sprintf(`{"job_id":1001,"run_id":%d,"start_time":%d,"end_time":%d,"state":{"life_cycle_state":"TERMINATED","result_state":%q,"state_message":"m%d"}}`, id, 1766196000000-i, 1766196300000-i, result, id))
		f.override(route{Name: fmt.Sprint("run ", id), Method: http.MethodGet, Path: runGet, Query: map[string]string{"run_id": fmt.Sprint(id)}, Response: json.RawMessage(`{}`)})
	}
	f.override(route{Name: "runs of 1001", Method: http.MethodGet, Path: "/api/2.2/jobs/runs/list", Query: map[string]string{"job_id": "1001", "limit": "25"}, Response: json.RawMessage(`{"runs":[` + strings.Join(runs, ",") + `]}`)})

	result, err := f.source().Discover(t.Context(), f.config(nil))
	require.NoError(t, err)
	var asked []string
	for _, c := range f.calls(http.MethodGet, runGet) {
		asked = append(asked, c.Query.Get("run_id"))
	}
	assert.Equal(t, []string{"5097", "5096", "5095"}, asked)
	for _, e := range result.RunHistory[0].Runs {
		if e.EventType == "FAIL" {
			assert.Equal(t, map[string]any{"message": "m" + e.RunID}, e.RunFacets["errorMessage"])
		} else {
			assert.NotContains(t, e.RunFacets, "errorMessage", "%s %s", e.RunID, e.EventType)
		}
	}
}

func TestFirstFailed(t *testing.T) {
	task := func(id int64, key, result string, start, end int64) runTask {
		return runTask{RunID: id, TaskKey: key, State: runState{ResultState: result}, StartTime: start, EndTime: end}
	}
	for name, in := range map[string]struct {
		tasks []runTask
		want  int64
	}{
		"none":                      {nil, 0},
		"none failed":               {[]runTask{task(1, "a", "SUCCESS", 1, 2), task(2, "b", "CANCELED", 1, 2), task(3, "c", "", 1, 0)}, 0},
		"the first of two":          {[]runTask{task(1, "a", "FAILED", 1, 9), task(2, "b", "TIMEDOUT", 1, 5)}, 2},
		"one that waited for it":    {[]runTask{task(1, "after", "UPSTREAM_FAILED", 0, 0), task(2, "b", "FAILED", 1, 5)}, 2},
		"the last try":              {[]runTask{task(3, "a", "FAILED", 5, 9), task(1, "a", "FAILED", 1, 2)}, 3},
		"tried again and succeeded": {[]runTask{task(1, "a", "FAILED", 1, 2), task(2, "a", "SUCCESS", 3, 4), task(3, "b", "FAILED", 5, 6)}, 3},
	} {
		assert.Equal(t, in.want, firstFailed(in.tasks), name)
	}
}
