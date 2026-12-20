package hightouch

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestWatchReportsEachBadRunOnce(t *testing.T) {
	f := newFake(t)
	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	w := newWatch(f.source().client(context.Background(), cfg), cfg.PageSize, nil)
	spec := TriggerSpecs()[0]
	f.set("GET /syncs/32/runs", map[string]any{"hasMore": false, "data": []any{
		map[string]any{"id": 40, "status": "success"},
		map[string]any{"id": 41, "status": "failed", "error": "Audience not found"},
	}})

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

	// Sync 32's last run failed.
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 1)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindSync, Name: "32"}, events[0].Target)
	assert.Equal(t, "failed", events[0].Facts["condition"])
	assert.Equal(t, "Audience not found", events[0].Detail)
	assert.Contains(t, f.queries["GET /syncs/32/runs"][0], "after=2026-11-30T09%3A59%3A00Z")

	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 1, "a failure still holding is not reported again")

	// A later failed run is a new event; a run detail that cannot be read does not hold it back.
	again := testSync(32)
	again["lastRunAt"] = "2026-12-01T10:00:00.000Z"
	f.set("GET /syncs", map[string]any{"hasMore": false, "data": []any{testSync(30), testSync(31), again}})
	f.failWith("GET /syncs/32/runs", http.StatusInternalServerError)
	w.c.sleep = func(context.Context, time.Duration) error { return nil }
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 2)
	assert.Equal(t, "", events[1].Detail)
}

func TestWatchFiltersConditionsAndSyncs(t *testing.T) {
	f := newFake(t)
	warn := testSync(30)
	warn["status"] = "warning"
	f.set("GET /syncs", map[string]any{"hasMore": false, "data": []any{warn, testSync(32)}})
	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	c := f.source().client(context.Background(), cfg)
	var got []string
	emit := func(ev pluginsdk.TriggerEvent) error { got = append(got, ev.Target.Name); return nil }

	require.NoError(t, newWatch(c, cfg.PageSize, map[string]any{"conditions": []string{"warning"}}).poll(context.Background(), time.Now(), emit))
	assert.Equal(t, []string{"30"}, got)

	got = nil
	require.NoError(t, newWatch(c, cfg.PageSize, map[string]any{"syncs": []string{"32"}}).poll(context.Background(), time.Now(), emit))
	assert.Equal(t, []string{"32"}, got)
}
