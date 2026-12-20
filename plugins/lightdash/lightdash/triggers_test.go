package lightdash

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

func newTestWatch(t *testing.T, f *fake, trigger string, since time.Time) *watch {
	t.Helper()
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	return newWatch(f.source().client(context.Background(), config), config, trigger, since)
}

func TestDeliveryFailedFiresOncePerFailedRun(t *testing.T) {
	f := newFake(t)
	since := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	w := newTestWatch(t, f, triggerDeliveryFailed, since)
	now := since.Add(2 * time.Hour)
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	}

	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Empty(t, events)

	runs := func(body string) {
		f.set("GET /api/v1/schedulers/"+projUUID+"/runs", j(`{"data":[`+body+`],"pagination":{"page":1,"pageSize":100,"totalResults":1,"totalPageCount":1}}`))
	}
	old := `{"runId":"r0","schedulerUuid":"` + schedUUID + `","schedulerName":"Weekly orders","scheduledTime":"2026-12-19T09:00:00.000Z","runStatus":"failed","status":"error","resourceType":"chart","resourceUuid":"` + ordersChart + `","resourceName":"Orders by status","format":"csv"}`
	failed := `{"runId":"r1","schedulerUuid":"` + schedUUID + `","schedulerName":"Weekly orders","scheduledTime":"2026-12-20T09:00:00.000Z","runStatus":"partial_failure","status":"error","resourceType":"chart","resourceUuid":"` + ordersChart + `","resourceName":"Orders by status","format":"csv"}`
	ok := `{"runId":"r2","schedulerUuid":"` + schedUUID + `","schedulerName":"Weekly orders","scheduledTime":"2026-12-20T09:30:00.000Z","runStatus":"completed","status":"completed"}`
	runs(ok + "," + failed + "," + old)
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 1, "a run that failed before the watch started does not fire")
	ev := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindScheduler, Name: schedUUID}, ev.Target)
	assert.Equal(t, map[string]any{
		"condition": "run_failed", "run_status": "partial_failure", "run_id": "r1", "project_uuid": projUUID,
		"scheduled_time": "2026-12-20T09:00:00.000Z", "resource_type": "chart", "resource_uuid": ordersChart, "format": "csv",
	}, ev.Facts)
	assert.Equal(t, "Weekly orders: Orders by status", ev.Detail)

	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 1, "the same run is reported once")

	next := `{"runId":"r3","schedulerUuid":"` + schedUUID + `","scheduledTime":"2026-12-20T10:00:00.000Z","runStatus":"failed"}`
	runs(next + "," + ok + "," + failed)
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 2)

	f.failWith("GET /api/v1/schedulers/"+projUUID+"/runs", 500)
	w.c.sleep = func(context.Context, time.Duration) error { return nil }
	assert.Error(t, w.poll(context.Background(), now, emit))
}

func TestValidationErrorFiresAndClears(t *testing.T) {
	f := newFake(t)
	w := newTestWatch(t, f, triggerValidationError, time.Time{})
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	}
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Empty(t, events)

	errs := func(validationUUID string) {
		f.set("GET /api/v1/projects/"+projUUID+"/validate", j(`[{"validationUuid":"`+validationUUID+`","source":"chart","errorType":"dimension","error":"Dimension orders_status no longer exists","name":"Orders by status","chartUuid":"`+ordersChart+`","fieldName":"orders_status","tableName":"orders"}]`))
	}
	errs("v1")
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 1)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindChart, Name: ordersChart}, events[0].Target)
	assert.Equal(t, "dimension", events[0].Facts["error_type"])

	// A new validation run gives the same error a new UUID; it is still the same error.
	errs("v2")
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 1)

	f.set("GET /api/v1/projects/"+projUUID+"/validate", j(`[]`))
	require.NoError(t, w.poll(context.Background(), now, emit))
	errs("v3")
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 2, "an error that clears and comes back fires again")
}

func TestWatchRejectsUnknownTrigger(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), f.config(nil), "nope", nil, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Error(t, err)
}
