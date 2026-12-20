package dremio

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWatch(t *testing.T, f *fake, params map[string]any) *watch {
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c, err := testSource().newClient(context.Background(), cfg)
	require.NoError(t, err)
	w, err := newWatch(c, cfg, params, time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	return w
}

func TestWatchReflectionFailures(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	failures := 0
	f.route("GET", "/api/v3/dataset/enriched/reflection", func([]byte) (int, any) {
		return 200, json.RawMessage(`{"data":[{"id":"refl-1","type":"RAW","name":"orders_enriched_raw","datasetId":"enriched","enabled":true,
			"status":{"combinedStatus":"CAN_ACCELERATE_WITH_FAILURES","refresh":"SCHEDULED","failureCount":` + jsonNum(failures).String() + `,"lastFailureMessage":"source unavailable"}}]}`)
	})
	w := newTestWatch(t, f, map[string]any{"datasets": []string{"analytics"}, "conditions": []string{conditionReflectionFailed}})
	var events []pluginsdk.TriggerEvent
	emit := func(e pluginsdk.TriggerEvent) error { events = append(events, e); return nil }
	ctx := context.Background()
	now := time.Now()

	require.NoError(t, w.poll(ctx, now, emit))
	assert.Empty(t, events, "a healthy reflection raises nothing")

	failures = 1
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 1)
	assert.Equal(t, kindReflection, events[0].Target.Kind)
	assert.Equal(t, "refl-1", events[0].Target.Name)
	assert.Equal(t, "analytics.orders_enriched", events[0].Facts["dataset"])
	assert.Equal(t, int64(1), events[0].Facts["failure_count"])
	assert.Equal(t, "source unavailable", events[0].Detail)

	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 1, "the same failure is reported once")

	failures = 2
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 2, "a further failure is new")

	failures = 0
	require.NoError(t, w.poll(ctx, now, emit))
	failures = 1
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 3, "after a success, a failure fires again")
}

func TestWatchFailedJobs(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	rows := []map[string]any{
		{"job_id": "j1", "user_name": "ada", "query_type": "REST", "queried_datasets": "[shop_pg.sales.orders]", "error_msg": "boom", "submitted_ts": "2026-12-20 15:01:00.000"},
		{"job_id": "j2", "user_name": "ada", "query_type": "REST", "queried_datasets": "[other.thing]", "error_msg": "x", "submitted_ts": "2026-12-20 15:01:00.000"},
	}
	f.sql = func(string) sqlAnswer {
		return sqlAnswer{state: "COMPLETED", schema: cols("job_id", "user_name", "query_type", "queried_datasets", "error_msg", "submitted_ts:TIMESTAMP"), rows: rows}
	}
	w := newTestWatch(t, f, map[string]any{"datasets": []string{"shop_pg.sales"}, "conditions": []string{conditionJobFailed}})
	var events []pluginsdk.TriggerEvent
	emit := func(e pluginsdk.TriggerEvent) error { events = append(events, e); return nil }
	require.NoError(t, w.poll(context.Background(), time.Now(), emit))
	require.Len(t, events, 1)
	assert.Equal(t, "j1", events[0].Target.Name)
	assert.Equal(t, "shop_pg.sales.orders", events[0].Facts["dataset"])
	assert.Equal(t, "boom", events[0].Detail)
	require.NoError(t, w.poll(context.Background(), time.Now(), emit))
	assert.Len(t, events, 1, "a job is reported once")
	stmt := f.sqlCalls()[0]
	assert.True(t, strings.Contains(stmt, "WHERE status = 'FAILED' AND submitted_ts >= TIMESTAMP '2026-12-20 15:00:00.000'"), stmt)
}

func TestWatchNeedsDatasets(t *testing.T) {
	f := newFake(t)
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	_, err = newWatch(nil, cfg, map[string]any{}, time.Now())
	assert.Error(t, err)
	_, err = newWatch(nil, cfg, map[string]any{"datasets": []string{`a."b`}}, time.Now())
	assert.Error(t, err)
}
