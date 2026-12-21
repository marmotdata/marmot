package prefect

import (
	"context"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	failedRunID   = "2597689d-c1cf-4073-9d1d-08a1b2d7dd9a"
	crashedRunID  = "2597689d-c1cf-4073-9d1d-08a1b2d7dd9b"
	timedOutRunID = "2597689d-c1cf-4073-9d1d-08a1b2d7dd9c"
	oldFailedRun  = "2597689d-c1cf-4073-9d1d-08a1b2d7dd9d"
	otherDepRun   = "2597689d-c1cf-4073-9d1d-08a1b2d7dd9e"
)

// collect polls once and returns what was emitted, each event checked against the manifest the way Serve checks it.
func collect(t *testing.T, w *watch, now time.Time) []pluginsdk.TriggerEvent {
	t.Helper()
	var events []pluginsdk.TriggerEvent
	require.NoError(t, w.poll(context.Background(), now, func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}))
	return events
}

func watchOn(t *testing.T, fake *fakeToolsPrefect, start time.Time, deployments ...string) *watch {
	t.Helper()
	params := map[string]any{}
	if len(deployments) > 0 {
		params["deployments"] = deployments
	}
	return newWatch(NewClient(ClientConfig{BaseURL: fake.start(t)}), params, start)
}

func TestFlowRunFailed_FiresOncePerFailedRunOfAWatchedDeployment(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	fake := newFakeToolsPrefect()
	w := watchOn(t, fake, start, "broken/on-demand")

	ended := start.Add(10 * time.Second)
	before := start.Add(-time.Hour)
	fake.addRun(oldFailedRun, "old-failure", onDemandFlowID, brokenDeployment, "FAILED", "Failed", "old", &before)
	fake.addRun(failedRunID, "illegal-galago", onDemandFlowID, brokenDeployment, "FAILED", "Failed", "Flow run encountered an exception: RuntimeError: the load step failed", &ended)
	fake.addRun(crashedRunID, "lost-worker", onDemandFlowID, brokenDeployment, "CRASHED", "Crashed", "", &ended)
	fake.addRun(timedOutRunID, "slow-sloth", onDemandFlowID, brokenDeployment, "FAILED", "TimedOut", "Flow run exceeded timeout of 60.0 second(s)", &ended)
	fake.addRun(otherDepRun, "elsewhere", ordersFlowID, nightlyDeployment, "FAILED", "Failed", "", &ended)

	events := collect(t, w, time.Now())
	require.Len(t, events, 3)
	byRun := map[string]pluginsdk.TriggerEvent{}
	for _, ev := range events {
		byRun[ev.Target.Name] = ev
	}

	ev := byRun[failedRunID]
	assert.Equal(t, triggerFlowRunFailed, ev.Trigger)
	assert.Equal(t, kindFlowRun, ev.Target.Kind)
	assert.Equal(t, "broken/on-demand", ev.Target.Namespace)
	assert.Equal(t, map[string]any{
		"condition": "failed", "flow_run_id": failedRunID, "flow_run_name": "illegal-galago", "flow": "broken",
		"deployment": "broken/on-demand", "state": "FAILED", "state_name": "Failed", "end_time": ended.UTC().Format(time.RFC3339Nano),
	}, ev.Facts)
	assert.Equal(t, "Flow run encountered an exception: RuntimeError: the load step failed", ev.Detail)
	assert.Equal(t, "crashed", byRun[crashedRunID].Facts["condition"])
	assert.Equal(t, "timed_out", byRun[timedOutRunID].Facts["condition"])

	// The next poll reports nothing new.
	assert.Empty(t, collect(t, w, time.Now()))

	// A retried run that fails again is a new state, so it fires again.
	run := fake.runs[failedRunID]
	run["state"].(map[string]any)["id"] = "state-retry"
	later := time.Now().UTC().Format(time.RFC3339Nano)
	run["end_time"] = later
	again := collect(t, w, time.Now())
	require.Len(t, again, 1)
	assert.Equal(t, failedRunID, again[0].Target.Name)
}

func TestFlowRunFailed_AsksPrefectForFailedAndCrashedRunsOfTheDeployments(t *testing.T) {
	start := time.Now()
	fake := newFakeToolsPrefect()
	w := watchOn(t, fake, start, "broken/on-demand", "orders-etl/nightly")
	collect(t, w, start)

	require.Len(t, fake.filters, 1)
	body := fake.filters[0]
	fr := body["flow_runs"].(map[string]any)
	assert.Equal(t, []string{"FAILED", "CRASHED"}, stringsAt(fr, "state", "type", "any_"))
	assert.ElementsMatch(t, []string{brokenDeployment, nightlyDeployment}, stringsAt(fr, "deployment_id", "any_"))
	assert.NotEmpty(t, stringAt(fr, "end_time", "after_"))
	assert.Equal(t, "END_TIME_DESC", body["sort"])
}

func TestFlowRunFailed_WithoutDeploymentsWatchesEveryDeploymentRun(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	fake := newFakeToolsPrefect()
	ended := start.Add(time.Second)
	fake.addRun(otherDepRun, "elsewhere", ordersFlowID, nightlyDeployment, "FAILED", "Failed", "", &ended)
	w := watchOn(t, fake, start)

	events := collect(t, w, time.Now())
	require.Len(t, events, 1)
	assert.Equal(t, "orders-etl/nightly", events[0].Facts["deployment"])
	assert.Equal(t, map[string]any{"is_null_": false}, fake.filters[0]["flow_runs"].(map[string]any)["deployment_id"])
}

func TestFlowRunFailed_AMissingDeploymentIsSkipped(t *testing.T) {
	fake := newFakeToolsPrefect()
	w := watchOn(t, fake, time.Now(), "gone/away")
	assert.Empty(t, collect(t, w, time.Now()))
	assert.Empty(t, fake.filters, "no deployment left to watch, so no runs are read")
}

func TestFlowRunFailed_AFailedPollIsRetriedFromTheLastGoodOne(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	fake := newFakeToolsPrefect()
	w := watchOn(t, fake, start, "broken/on-demand")
	fake.failFilter = true
	err := w.poll(context.Background(), time.Now(), func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.True(t, w.last.IsZero())

	fake.failFilter = false
	ended := start.Add(time.Second)
	fake.addRun(failedRunID, "illegal-galago", onDemandFlowID, brokenDeployment, "FAILED", "Failed", "", &ended)
	assert.Len(t, collect(t, w, time.Now()), 1)
}

func TestFlowRunFailed_KeepsUntrustedTextOutOfTheFacts(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	fake := newFakeToolsPrefect()
	fake.flows[onDemandFlowID] = "Broken flow\twith a tab " + strings.Repeat("é", 300)
	ended := start.Add(time.Second)
	fake.addRun(failedRunID, "illegal-galago", onDemandFlowID, brokenDeployment, "FAILED", "Failed", strings.Repeat("secret detail ", 100), &ended)
	w := watchOn(t, fake, start)

	events := collect(t, w, time.Now())
	require.Len(t, events, 1)
	ev := events[0]
	assert.LessOrEqual(t, len(ev.Facts["flow"].(string)), maxFact)
	assert.NotContains(t, ev.Facts["flow"], "\t")
	assert.Empty(t, ev.Target.Namespace, "a name with spaces cannot name the target")
	assert.LessOrEqual(t, len(ev.Detail), pluginsdk.MaxTriggerDetail)
	for _, v := range ev.Facts {
		assert.NotContains(t, v, "secret detail")
	}
}
