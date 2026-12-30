package dagster

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func logEvent(typename, message string, failure map[string]any) map[string]any {
	ev := map[string]any{"__typename": typename, "message": message, "timestamp": "1797790019500", "level": "ERROR", "eventType": nil}
	if failure != nil {
		ev["error"] = failure
	}
	return ev
}

func raisedIn(op, message string) map[string]any {
	return map[string]any{
		"message": "dagster._core.errors.DagsterExecutionStepExecutionError: Error occurred while executing op \"" + op + "\":\n", "className": "DagsterExecutionStepExecutionError",
		"cause": map[string]any{"message": message, "className": "Exception"},
	}
}

func toolsSource(f *fakeTools) *Source {
	return &Source{client: NewClient(ClientConfig{Host: f.srv.URL})}
}

func TestRunFailure(t *testing.T) {
	noise := make([]map[string]any, logPageSize+5)
	for i := range noise {
		noise[i] = logEvent("LogMessageEvent", "working", nil)
	}
	for name, in := range map[string]struct {
		events []map[string]any
		want   string
	}{
		"the exception the op raised, past the first page": {append(noise,
			logEvent("ExecutionStepFailureEvent", `Execution of step "load" failed.`, raisedIn("load", "ValueError: no rate for EUR\n")),
			logEvent("ExecutionStepFailureEvent", `Execution of step "other" failed.`, raisedIn("other", "KeyError: 'x'\n")),
			logEvent("RunFailureEvent", `Execution of run for "etl_job" failed.`, nil)), "ValueError: no rate for EUR\n"},
		"a step that failed by itself": {[]map[string]any{
			logEvent("ExecutionStepFailureEvent", `Execution of step "load" failed.`, map[string]any{"message": "dagster_shell.ShellError: exit code 2\n", "className": "ShellError", "cause": nil})}, "dagster_shell.ShellError: exit code 2\n"},
		"a run that failed before its steps": {[]map[string]any{
			logEvent("RunFailureEvent", "Run timed out while starting", nil)}, "Run timed out while starting"},
		"a log without a failure": {[]map[string]any{logEvent("LogMessageEvent", "working", nil)}, ""},
		"an empty log":            {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeTools(t)
			f.events["r1"] = in.events
			got, err := toolsSource(f).client.runFailure(t.Context(), "r1")
			require.NoError(t, err)
			assert.Equal(t, in.want, got)
		})
	}
}

func TestReadRunErrorsAsksOnlyForTheNewestFailedRuns(t *testing.T) {
	f := newFakeTools(t)
	var runs []Run
	for i := range 8 {
		id := fmt.Sprintf("r%d", i)
		run := Run{RunID: id, Status: "FAILURE"}
		switch i {
		case 0:
			run.Status = "SUCCESS"
		case 2:
			run.Status = "CANCELED"
		}
		runs = append(runs, run)
		f.events[id] = []map[string]any{logEvent("ExecutionStepFailureEvent", "", raisedIn("load", "ValueError: "+id+"\n"))}
	}
	toolsSource(f).readRunErrors(t.Context(), "etl_job", runs)

	var asked []any
	for _, c := range f.callsTo("MarmotRunLogs") {
		asked = append(asked, c.Vars["runId"])
	}
	assert.Equal(t, []any{"r1", "r3", "r4"}, asked)
	assert.Empty(t, runs[0].Error)
	assert.Equal(t, "ValueError: r1\n", runs[1].Error)
	assert.Empty(t, runs[5].Error)
}

func TestReadRunErrorsGoesOnWithoutTheLog(t *testing.T) {
	f := newFakeTools(t)
	f.fail["MarmotRunLogs"] = http.StatusForbidden
	runs := []Run{{RunID: "r1", Status: "FAILURE"}}
	toolsSource(f).readRunErrors(t.Context(), "etl_job", runs)
	assert.Empty(t, runs[0].Error)
}

func TestRunHistoryHasTheErrorOnTheEventThatEndsTheRun(t *testing.T) {
	start, end := 1797790001.25, 1797790020.0
	history := runHistoryFor("mrn://asset/pipeline/dagster/etl_job", "etl_job", []Run{
		{RunID: "r1", Status: "FAILURE", StartTime: &start, EndTime: &end, Error: "ValueError: no rate for EUR\n"},
		{RunID: "r2", Status: "FAILURE", StartTime: &start, EndTime: &end},
	})
	require.Len(t, history.Runs, 4)
	assert.NotContains(t, history.Runs[0].RunFacets, "errorMessage")
	assert.Equal(t, map[string]any{"message": "ValueError: no rate for EUR"}, history.Runs[1].RunFacets["errorMessage"])
	assert.NotContains(t, history.Runs[3].RunFacets, "errorMessage")
}
