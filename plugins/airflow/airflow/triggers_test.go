package airflow

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWatchDAGRunFailed(t *testing.T) {
	bothAPIs(t, func(t *testing.T, f *fakeAirflow) {
		f.dag("orders_etl", false, `{}`)
		f.dag("cleanup", false, `{}`)
		cfg, err := parseConfig(f.config(nil))
		require.NoError(t, err)
		start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		w := newWatch(clientFor(cfg), map[string]any{"dags": []string{"orders_etl"}}, start)

		f.run("orders_etl", "old", "failed", "2026-12-20T09:00:00+00:00")
		f.run("orders_etl", "ok", "success", "2026-12-20T10:01:00+00:00")
		f.run("orders_etl", "new", "failed", "2026-12-20T10:02:00+00:00")
		f.run("cleanup", "elsewhere", "failed", "2026-12-20T10:02:00+00:00")

		var events []pluginsdk.TriggerEvent
		emit := func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil }
		require.NoError(t, w.poll(context.Background(), start.Add(5*time.Minute), emit))
		require.Len(t, events, 1, "only runs of watched DAGs that failed after the watch started")
		ev := events[0]
		assert.Equal(t, "new", ev.Target.Name)
		assert.Equal(t, "orders_etl", ev.Target.Namespace)
		assert.Equal(t, kindDAGRun, ev.Target.Kind)
		assert.Equal(t, "failed", ev.Facts["condition"])
		_, err = pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
		require.NoError(t, err)

		calls := f.callsTo(http.MethodGet, "/api/"+f.version+"/dags/orders_etl/dagRuns")
		require.Len(t, calls, 1)
		assert.Equal(t, "failed", calls[0].Query.Get("state"))
		assert.Equal(t, "-end_date", calls[0].Query.Get("order_by"))
		assert.Equal(t, "2026-12-20T10:00:00Z", calls[0].Query.Get("end_date_gte"))

		// The next poll reaches back past the last one, never before the watch started, and reports nothing twice.
		require.NoError(t, w.poll(context.Background(), start.Add(30*time.Minute), emit))
		assert.Len(t, events, 1)
		calls = f.callsTo(http.MethodGet, "/api/"+f.version+"/dags/orders_etl/dagRuns")
		assert.Equal(t, "2026-12-20T10:00:00Z", calls[1].Query.Get("end_date_gte"))

		// A run cleared and failed again is a new event.
		f.mu.Lock()
		f.dags["orders_etl"].runs[0]["end_date"] = "2026-12-20T10:31:00+00:00"
		f.mu.Unlock()
		require.NoError(t, w.poll(context.Background(), start.Add(35*time.Minute), emit))
		require.Len(t, events, 2)
		assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
		calls = f.callsTo(http.MethodGet, "/api/"+f.version+"/dags/orders_etl/dagRuns")
		assert.Equal(t, start.Add(30*time.Minute-pollOverlap).Format(time.RFC3339), calls[2].Query.Get("end_date_gte"))
	})
}

func TestWatchEveryDAGAndRetriesAfterAFailedPoll(t *testing.T) {
	f := newFakeAirflow(t, apiV1)
	f.dag("orders_etl", false, `{}`)
	f.dag("cleanup", false, `{}`)
	cfg, err := parseConfig(f.config(nil))
	require.NoError(t, err)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	w := newWatch(clientFor(cfg), nil, start)

	f.fail["/api/v1/dags/~/dagRuns"] = http.StatusServiceUnavailable
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil }
	assert.Error(t, w.poll(context.Background(), start.Add(5*time.Minute), emit))

	// The failed poll did not move the window, so a failure during the outage is still seen.
	delete(f.fail, "/api/v1/dags/~/dagRuns")
	f.run("cleanup", "c1", "failed", "2026-12-20T10:03:00+00:00")
	require.NoError(t, w.poll(context.Background(), start.Add(40*time.Minute), emit))
	require.Len(t, events, 1)
	assert.Equal(t, "cleanup", events[0].Target.Namespace)
	assert.Equal(t, "2026-12-20T10:00:00Z", f.callsTo(http.MethodGet, "/api/v1/dags/~/dagRuns")[1].Query.Get("end_date_gte"))
}
