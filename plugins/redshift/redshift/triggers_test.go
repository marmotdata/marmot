package redshift

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func newTestWatch(t *testing.T, f *fakeRedshift, raw pluginsdk.RawConfig, params map[string]any, emit func(pluginsdk.TriggerEvent) error) *loadWatch {
	t.Helper()
	params = pluginsdk.NormalizeTriggerParams(TriggerSpecs()[0], params)
	require.NoError(t, pluginsdk.ValidateTriggerParams(TriggerSpecs()[0], params))
	config, err := loadConfig(raw)
	require.NoError(t, err)
	w, err := newLoadWatch(params, emit, func() time.Time { return time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC) })
	require.NoError(t, err)
	w.config = config
	w.run = f.source().runner(f, config.target())
	return w
}

func TestLoadWatchReportsEachLoadOnce(t *testing.T) {
	f := newFake()
	f.set("analytics", "load_errors", colsLoadErrors,
		[]any{88232, "2026-12-19 08:20:00.000000", 100102, "s3://e2e-landing/orders/part-0002.csv", 3, "amount", 1207, "Invalid digit"},
		[]any{88231, "2026-12-19 08:15:02.000000", 100102, "s3://e2e-landing/orders/part-0001.csv", 18, "amount", 1207, "Invalid digit\nsecond line"},
		[]any{88231, "2026-12-19 08:15:01.000000", 100102, "s3://e2e-landing/orders/part-0001.csv", 17, "amount", 1214, "Delimiter not found"},
	)
	f.set("analytics", "table_names", []string{"oid", "nspname", "relname"}, []any{100102, "public", "orders"})
	var events []pluginsdk.TriggerEvent
	w := newTestWatch(t, f, clusterConfig(nil), map[string]any{"database": "analytics"}, func(ev pluginsdk.TriggerEvent) error {
		ev.Trigger = triggerLoadFailed
		checked, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	})

	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 2)
	first := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindTable, Namespace: "analytics.public", Name: "orders"}, first.Target)
	assert.Equal(t, map[string]any{
		"condition": "load_error", "database": "analytics", "schema": "public", "table": "orders",
		"query_id": int64(88231), "error_count": int64(2), "error_code": int64(1214), "file": "s3://e2e-landing/orders/part-0001.csv",
	}, first.Facts)
	assert.Equal(t, "Delimiter not found", first.Detail)
	assert.Equal(t, time.Date(2026, 12, 19, 8, 15, 1, 0, time.UTC), first.ObservedAt)
	assert.Equal(t, int64(88232), events[1].Facts["query_id"])
	assert.NotEqual(t, first.Fingerprint, events[1].Fingerprint)

	sql := aws.ToString(f.ran[0].Sql)
	assert.Contains(t, sql, "starttime > CAST(:since AS TIMESTAMP)")
	assert.Equal(t, "2026-12-19 08:00:00.000000", aws.ToString(f.ran[0].Parameters[0].Value), "the first read starts when the watch starts")

	// The next poll reads from the newest error seen; a load already reported is not reported again.
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, events, 2)
	var last string
	for _, in := range f.ran {
		if markerPattern.FindStringSubmatch(aws.ToString(in.Sql))[1] == "load_errors" {
			last = aws.ToString(in.Parameters[0].Value)
		}
	}
	assert.Equal(t, "2026-12-19 08:20:00.000000", last)
}

func TestLoadWatchNamedTables(t *testing.T) {
	f := newFake()
	f.set("analytics", "table_names", []string{"oid", "nspname", "relname"}, []any{100102, "public", "orders"})
	f.set("analytics", "load_errors", colsLoadErrors)
	w := newTestWatch(t, f, clusterConfig(nil), map[string]any{"database": "analytics", "tables": []string{"public.orders"}, "poll_seconds": 60}, func(pluginsdk.TriggerEvent) error { return nil })
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Contains(t, aws.ToString(f.ran[0].Sql), "(n.nspname = 'public' AND c.relname = 'orders')")
	assert.Contains(t, aws.ToString(f.ran[1].Sql), "tbl IN (100102)")
	assert.Equal(t, time.Minute, w.poll)

	f.set("analytics", "table_names", []string{"oid", "nspname", "relname"})
	assert.Error(t, w.pollOnce(context.Background()), "watching only tables that do not exist is an error, not silence")
}

func TestLoadWatchParamsRefuseInjection(t *testing.T) {
	spec := TriggerSpecs()[0]
	assert.Error(t, pluginsdk.ValidateTriggerParams(spec, map[string]any{"database": "analytics", "tables": []string{"public.orders' OR '1'='1"}}))
	assert.Error(t, pluginsdk.ValidateTriggerParams(spec, map[string]any{"tables": []string{"public.orders"}}))
}

func TestWatchFailsOnFirstPoll(t *testing.T) {
	f := newFake()
	f.setResult("analytics", "load_errors", fakeResult{fail: "permission denied for relation stl_load_errors"})
	err := f.source().Watch(context.Background(), clusterConfig(nil), triggerLoadFailed, map[string]any{"database": "analytics"}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission denied")
	err = f.source().Watch(context.Background(), clusterConfig(nil), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
}
