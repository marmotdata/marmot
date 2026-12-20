package census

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

func newTestWatch(t *testing.T, f *fake, params map[string]any) *watch {
	t.Helper()
	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	w := newWatch(f.source().client(context.Background(), cfg), cfg.PageSize, params)
	w.c.sleep = func(context.Context, time.Duration) error { return nil }
	return w
}

func TestWatchReportsEachFailedRunOnce(t *testing.T) {
	f := newFake(t)
	w := newTestWatch(t, f, nil)
	spec := TriggerSpecs()[0]
	// Syncs 32 and 33 are failing; 32's newest run is still working, so the failed one before it is reported.
	f.set("GET /syncs/32/sync_runs", page(
		map[string]any{"id": 90, "sync_id": 32, "status": "working"},
		map[string]any{"id": 89, "sync_id": 32, "status": "failed", "completed_at": "2026-12-01T10:00:00.000Z", "error_code": "AUTH", "error_message": "Salesforce session expired"},
	))
	f.set("GET /syncs/33/sync_runs", page(map[string]any{"id": 70, "sync_id": 33, "status": "failed", "error_message": "Audience not found"}))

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

	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 2)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindSync, Name: "32"}, events[0].Target)
	assert.Equal(t, "failed", events[0].Facts["condition"])
	assert.Equal(t, "89", events[0].Facts["run_id"])
	assert.Equal(t, "AUTH: Salesforce session expired", events[0].Detail)
	assert.Equal(t, "Audience not found", events[1].Detail)
	assert.Equal(t, "order=desc&page=1&per_page=5", f.queries["GET /syncs/32/sync_runs"][0])

	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 2, "a failure still holding is not reported again")

	// Runs that cannot be read hold what was reported rather than clearing it.
	f.failWith("GET /syncs/33/sync_runs", http.StatusInternalServerError)
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 2)
	f.mu.Lock()
	delete(f.fail, "GET /syncs/33/sync_runs")
	f.mu.Unlock()

	// A later failed run is a new event.
	f.set("GET /syncs/33/sync_runs", page(map[string]any{"id": 71, "sync_id": 33, "status": "failed"}))
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 3)
	assert.Equal(t, "71", events[2].Facts["run_id"])

	// A sync that recovers clears, so its next failure fires again even on the same run ID.
	ok := testSync(33)
	ok["status"] = "up to date"
	f.set("GET /syncs", page(testSync(30), testSync(32), ok))
	require.NoError(t, w.poll(context.Background(), now, emit))
	f.set("GET /syncs", page(testSync(30), testSync(32), testSync(33)))
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 4)
}

func TestWatchFiltersSyncs(t *testing.T) {
	f := newFake(t)
	f.set("GET /syncs/32/sync_runs", page(map[string]any{"id": 1, "sync_id": 32, "status": "failed"}))
	f.set("GET /syncs/33/sync_runs", page(map[string]any{"id": 2, "sync_id": 33, "status": "failed"}))
	var got []string
	emit := func(ev pluginsdk.TriggerEvent) error { got = append(got, ev.Target.Name); return nil }

	require.NoError(t, newTestWatch(t, f, map[string]any{"syncs": []string{"33"}}).poll(context.Background(), time.Now(), emit))
	assert.Equal(t, []string{"33"}, got)
	assert.Equal(t, 0, f.calls("GET /syncs/32/sync_runs"), "an unwatched sync's runs are not read")
}
