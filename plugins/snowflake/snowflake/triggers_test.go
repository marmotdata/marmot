package snowflake

import (
	"strconv"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func epochText(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) + ".000000000" }

const taskHistoryColumns = "DATABASE_NAME,SCHEMA_NAME,NAME,STATE,ERROR_CODE,ERROR_MESSAGE,SCHEDULED_TIME:timestamp_ltz,COMPLETED_TIME:timestamp_ltz,QUERY_ID"

// task_failed reports each failed or auto-suspended run once, and passes over runs that completed before the watch began and states it does not report.
func TestTaskFailedWatch(t *testing.T) {
	started := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	later := started.Add(5 * time.Minute)
	f := newFake(t)
	f.results["task_failures"] = tbl(taskHistoryColumns,
		r("ANALYTICS", "ETL", "LOAD_ORDERS", "FAILED", "100038", "Numeric value 'abc' is not recognized", epochText(later.Add(-2*time.Minute)), epochText(later), "01b-q1"),
		r("ANALYTICS", "ETL", "LOAD_ORDERS", "FAILED", "100038", "old failure", epochText(started.Add(-10*time.Minute)), epochText(started.Add(-9*time.Minute)), "01b-q0"),
		r("ANALYTICS", "ETL", "BUILD_TOTALS", "FAILED_AND_AUTO_SUSPENDED", "090064", "suspended after 10 failures", epochText(later.Add(-time.Minute)), epochText(later), null),
		r("ANALYTICS", "ETL", "BUILD_TOTALS", "CANCELLED", null, null, epochText(later.Add(-time.Minute)), epochText(later), "01b-q2"),
	)
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c, err := testSource().newClient(t.Context(), config)
	require.NoError(t, err)

	spec := TriggerSpecs()[0]
	var events []pluginsdk.TriggerEvent
	w := &taskWatch{
		account: "myorg-test", databases: []string{"ANALYTICS"}, client: c, seen: map[string]time.Time{},
		now: func() time.Time { return later }, started: started,
		emit: func(ev pluginsdk.TriggerEvent) error {
			ev.Trigger = triggerTaskFailed
			_, err := pluginsdk.CheckTriggerEvent(spec, ev)
			require.NoError(t, err)
			events = append(events, ev)
			return nil
		},
	}
	require.NoError(t, w.poll(t.Context()))
	require.NoError(t, w.poll(t.Context()))

	require.Len(t, events, 2, "a failure and an auto-suspension after the start, each reported once")
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: targetTask, Namespace: "myorg-test", Name: "ANALYTICS.ETL.LOAD_ORDERS"}, events[0].Target)
	assert.Equal(t, map[string]any{
		"condition": "failed", "database": "ANALYTICS", "schema": "ETL", "task": "LOAD_ORDERS",
		"error_code": "100038", "query_id": "01b-q1", "scheduled_time": "2026-12-21T12:03:00Z",
	}, events[0].Facts)
	assert.Equal(t, "Numeric value 'abc' is not recognized", events[0].Detail)
	assert.Equal(t, later, events[0].ObservedAt)
	assert.Equal(t, "auto_suspended", events[1].Facts["condition"])
	assert.NotContains(t, events[1].Facts, "query_id")
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)

	// Each poll reads the database's TASK_HISTORY once, bound to the database and limited to failures.
	var polls []fakeRequest
	for _, req := range f.requests() {
		if req.Marker == "task_failures" {
			polls = append(polls, req)
		}
	}
	require.Len(t, polls, 2)
	assert.Contains(t, polls[0].SQL, `TABLE("ANALYTICS".INFORMATION_SCHEMA.TASK_HISTORY(`)
	assert.Contains(t, polls[0].SQL, "ERROR_ONLY => TRUE")
	assert.Equal(t, map[string]binding{"1": text("ANALYTICS")}, polls[0].Body.Bindings)
}

// A failed first poll fails the watch before any event, and a parameter outside the manifest or the pipeline's scope is refused.
func TestTaskFailedWatchRefusals(t *testing.T) {
	f := newFake(t)
	src := testSource()
	emit := func(pluginsdk.TriggerEvent) error { return nil }

	err := src.Watch(t.Context(), f.config(nil), "task_succeeded", map[string]any{"databases": []string{"ANALYTICS"}}, emit)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	err = src.Watch(t.Context(), f.config(nil), triggerTaskFailed, map[string]any{}, emit)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	err = src.Watch(t.Context(), f.config(map[string]any{"databases": []string{"ANALYTICS"}}), triggerTaskFailed, map[string]any{"databases": []string{"FINANCE"}}, emit)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.True(t, strings.Contains(err.Error(), "FINANCE"))

	f.errors["task_failures"] = 403
	err = src.Watch(t.Context(), f.config(nil), triggerTaskFailed, map[string]any{"databases": []string{"ANALYTICS"}}, emit)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading the task history of ANALYTICS")
}

// The manifest passes the checks Serve makes before the plugin starts.
func TestTriggerManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}
