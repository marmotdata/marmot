package marquez

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func failedJobs(runID string) map[string]any {
	return map[string]any{"jobs": []any{
		map[string]any{"name": "orders_stream", "simpleName": "orders_stream", "namespace": "shop-etl", "type": "STREAM",
			"latestRun": map[string]any{"id": runID, "state": "FAILED", "endedAt": "2026-12-01T11:00:00Z",
				"facets": map[string]any{"errorMessage": map[string]any{"message": "Kafka broker unreachable"}}}},
		map[string]any{"name": "orders_dag.build_order_summary", "simpleName": "orders_dag.build_order_summary", "namespace": "shop-etl",
			"latestRun": map[string]any{"id": "r-ok", "state": "COMPLETED"}},
	}}
}

func TestWatchReportsEachFailedRunOnce(t *testing.T) {
	f := newFake(t)
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w := newWatch(newClientFor(context.Background(), cfg), cfg.PageSize, map[string]any{"namespaces": []string{"shop-etl"}})
	spec := TriggerSpecs()[0]
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		if err != nil {
			return err
		}
		events = append(events, checked)
		return nil
	}
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

	// The fixture's orders_stream run failed.
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 1)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindJob, Namespace: "shop-etl", Name: "orders_stream"}, events[0].Target)
	assert.Equal(t, "Kafka broker unreachable", events[0].Detail)
	assert.Equal(t, "0193a1b2-0000-7000-8000-000000000002", events[0].Facts["run_id"])

	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 1, "a failed run still the latest is not reported again")

	f.set("/namespaces/shop-etl/jobs", failedJobs("r-2"))
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 2, "a later failed run is a new event")
	assert.Equal(t, "r-2", events[1].Facts["run_id"])
}

func TestWatchFiltersJobs(t *testing.T) {
	f := newFake(t)
	f.set("/namespaces/shop-etl/jobs", failedJobs("r-1"))
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c := newClientFor(context.Background(), cfg)
	var got []string
	emit := func(ev pluginsdk.TriggerEvent) error { got = append(got, ev.Target.Name); return nil }

	require.NoError(t, newWatch(c, cfg.PageSize, map[string]any{"jobs": []string{"orders_dag.build_order_summary"}}).poll(context.Background(), time.Now(), emit))
	assert.Empty(t, got)
	require.NoError(t, newWatch(c, cfg.PageSize, nil).poll(context.Background(), time.Now(), emit))
	assert.Equal(t, []string{"orders_stream"}, got, "every namespace is watched by default")
}

func TestTargetPart(t *testing.T) {
	assert.Equal(t, "daily_revenue_rollup", targetPart("daily revenue rollup"))
	assert.Equal(t, "caf__orders", targetPart("café orders"))
}
