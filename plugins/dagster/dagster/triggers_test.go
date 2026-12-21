package dagster

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWatchRunFailed(t *testing.T) {
	f := newFakeTools(t)
	cfg, err := parseConfig(f.config(nil))
	require.NoError(t, err)
	// 1797790000 is 2026-12-20T18:06:40Z.
	start := time.Unix(1797790000, 0)
	w := newWatch(clientFor(cfg), nil, map[string]any{"jobs": []string{"etl_job"}}, start)

	f.run("etl_job", "aaaaaaaa-0000-4000-8000-00000000000a", "FAILURE", 1797789000, nil)
	f.run("etl_job", okRun, "SUCCESS", 1797790060, nil)
	f.run("etl_job", failedRun, "FAILURE", 1797790120, map[string]any{
		"stepStats": []any{map[string]any{"stepKey": "load", "status": "FAILURE"}},
		"tags":      []any{map[string]any{"key": "dagster/failure_reason", "value": "STEP_FAILURE"}},
	})
	f.run("orders_job", runningRun, "FAILURE", 1797790120, nil)

	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil }
	require.NoError(t, w.poll(context.Background(), start.Add(5*time.Minute), emit))
	require.Len(t, events, 1, "only runs of watched jobs that failed after the watch started")
	ev := events[0]
	assert.Equal(t, failedRun, ev.Target.Name)
	assert.Equal(t, "etl_job", ev.Target.Namespace)
	assert.Equal(t, kindRun, ev.Target.Kind)
	assert.Equal(t, "failure", ev.Facts["condition"])
	assert.Equal(t, "load", ev.Facts["failed_steps"])
	assert.Equal(t, "STEP_FAILURE", ev.Facts["failure_reason"])
	assert.Equal(t, "defs.py", ev.Facts["code_location"])
	_, err = pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
	require.NoError(t, err)

	calls := f.callsTo("MarmotToolRuns")
	require.Len(t, calls, 1)
	assert.Equal(t, map[string]any{"pipelineName": "etl_job", "statuses": []any{"FAILURE"}, "updatedAfter": float64(1797790000)}, calls[0].Vars["filter"])

	// The next poll reaches back past the last one, never before the watch started, and reports nothing twice.
	require.NoError(t, w.poll(context.Background(), start.Add(30*time.Minute), emit))
	assert.Len(t, events, 1)
	assert.Equal(t, float64(1797790000), f.callsTo("MarmotToolRuns")[1].Vars["filter"].(map[string]any)["updatedAfter"])

	// A re-execution that fails is its own run and its own event.
	f.run("etl_job", "aaaaaaaa-0000-4000-8000-00000000000b", "FAILURE", 1797791900, map[string]any{"parentRunId": failedRun})
	require.NoError(t, w.poll(context.Background(), start.Add(35*time.Minute), emit))
	require.Len(t, events, 2)
	assert.Equal(t, failedRun, events[1].Facts["parent_run_id"])
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
	assert.Equal(t, float64(start.Add(30*time.Minute-pollOverlap).Unix()), f.callsTo("MarmotToolRuns")[2].Vars["filter"].(map[string]any)["updatedAfter"])
}

func TestWatchEveryJobAndRetriesAfterAFailedPoll(t *testing.T) {
	f := newFakeTools(t)
	cfg, err := parseConfig(f.config(map[string]any{"code_locations": []any{"defs.py"}}))
	require.NoError(t, err)
	start := time.Unix(1797790000, 0)
	w := newWatch(clientFor(cfg), cfg.CodeLocations, nil, start)

	f.fail["MarmotToolRuns"] = http.StatusServiceUnavailable
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil }
	assert.Error(t, w.poll(context.Background(), start.Add(5*time.Minute), emit))

	// The failed poll did not move the window, so a failure during the outage is still seen; a run from a code location the plugin does not read is not.
	delete(f.fail, "MarmotToolRuns")
	f.run("orders_job", failedRun, "FAILURE", 1797790180, nil)
	f.run("other_job", runningRun, "FAILURE", 1797790180, map[string]any{"repositoryOrigin": map[string]any{"repositoryLocationName": "other", "repositoryName": "r"}})
	require.NoError(t, w.poll(context.Background(), start.Add(40*time.Minute), emit))
	require.Len(t, events, 1)
	assert.Equal(t, "orders_job", events[0].Target.Namespace)
	filter := f.callsTo("MarmotToolRuns")[1].Vars["filter"].(map[string]any)
	assert.Equal(t, float64(1797790000), filter["updatedAfter"])
	assert.NotContains(t, filter, "pipelineName")
}
