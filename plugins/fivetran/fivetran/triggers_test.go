package fivetran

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

func TestWatchReportsEachFailureOnce(t *testing.T) {
	f := newFake(t)
	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	w := newWatch(f.source().client(context.Background(), cfg), cfg.PageSize, nil)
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
	failing := func(failedAt string) map[string]any {
		return map[string]any{"items": []any{
			map[string]any{"id": "conn_pg", "service": "postgres", "schema": "shop_pg", "group_id": "group_wh", "paused": false,
				"succeeded_at": "2026-12-01T10:00:00Z", "failed_at": failedAt,
				"status": map[string]any{"setup_state": "connected", "tasks": []any{map[string]any{"code": "reconnect", "message": "Password authentication failed"}}}},
			map[string]any{"id": "conn_sf", "service": "salesforce", "schema": "salesforce", "group_id": "group_wh", "paused": false,
				"status": map[string]any{"setup_state": "broken"}},
		}}
	}

	// The fixture's last sync succeeded after its last failure: nothing fires until a sync fails.
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Empty(t, events)

	f.set("GET /v1/groups/group_wh/connections", failing("2026-12-01T12:00:00Z"))
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 2)
	assert.Equal(t, "sync_failed", events[0].Facts["condition"])
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindConnection, Namespace: "group_wh", Name: "conn_pg"}, events[0].Target)
	assert.Equal(t, "reconnect: Password authentication failed", events[0].Detail)
	assert.Equal(t, "setup_broken", events[1].Facts["condition"])

	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, events, 2, "a failure still holding is not reported again")

	f.set("GET /v1/groups/group_wh/connections", failing("2026-12-01T14:00:00Z"))
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 3, "a later failed sync is a new event")
	assert.Equal(t, "2026-12-01T14:00:00Z", events[2].Facts["failed_at"])
}

func TestWatchFiltersConditionsAndDestinations(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/groups/group_wh/connections", map[string]any{"items": []any{
		map[string]any{"id": "conn_sf", "service": "salesforce", "schema": "salesforce", "group_id": "group_wh", "failed_at": "2026-12-01T12:00:00Z", "status": map[string]any{"setup_state": "broken"}},
	}})
	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	c := f.source().client(context.Background(), cfg)
	var got []string
	emit := func(ev pluginsdk.TriggerEvent) error { got = append(got, ev.Facts["condition"].(string)); return nil }

	require.NoError(t, newWatch(c, cfg.PageSize, map[string]any{"conditions": []string{"setup_broken"}}).poll(context.Background(), time.Now(), emit))
	assert.Equal(t, []string{"setup_broken"}, got)

	got = nil
	require.NoError(t, newWatch(c, cfg.PageSize, map[string]any{"destinations": []string{"lake"}}).poll(context.Background(), time.Now(), emit))
	assert.Empty(t, got)
}
