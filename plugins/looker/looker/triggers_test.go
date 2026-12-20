package looker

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

func TestScheduleFailingFiresOncePerFailedRun(t *testing.T) {
	f := newFake(t)
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w := newWatch(f.source().client(context.Background(), config))
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	}

	// Plan 41 succeeded and plan 42 failed while disabled: nothing fires.
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Empty(t, events)

	plans := func(status, lastRun string) {
		f.set("GET /scheduled_plans", j(`[{"id":"41","name":"Weekly orders to finance","enabled":true,"look_id":"11","last_run_status":"`+status+`","last_run_at":"`+lastRun+`"}]`))
	}
	plans("failure", "2026-12-20T08:00:00.000+00:00")
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindScheduledPlan, Name: "41"}, ev.Target)
	assert.Equal(t, map[string]any{"condition": "last_run_failed", "last_run_status": "failure", "last_run_at": "2026-12-20T08:00:00.000+00:00", "look_id": "11"}, ev.Facts)
	assert.Equal(t, "Weekly orders to finance", ev.Detail)

	// The same failed run is reported once.
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 1)

	// A later failed run fires again; a success clears.
	plans("failure", "2026-12-20T09:00:00.000+00:00")
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 2)
	plans("success", "2026-12-20T10:00:00.000+00:00")
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 2)
	assert.Empty(t, w.active)

	f.failWith("GET /scheduled_plans", 500)
	// Retries of a failing read do not wait in tests.
	w.c.sleep = func(context.Context, time.Duration) error { return nil }
	assert.Error(t, w.poll(context.Background(), now, emit))
}
