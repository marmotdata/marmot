package zendesk

import (
	"context"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func exportTicket(tid int, priority, status string, group int) map[string]any {
	return map[string]any{"id": tid, "subject": "Checkout down", "description": "secret customer text", "priority": priority, "status": status, "group_id": group, "brand_id": 1001, "type": "incident", "requester_id": 777}
}

func TestUrgentWatch(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg, acct, err := s.loadConfig(f.config(nil))
	require.NoError(t, err)
	var events []pluginsdk.TriggerEvent
	w, err := newUrgentWatch(map[string]any{"groups": []string{"41"}}, func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	}, s.clock)
	require.NoError(t, err)
	w.base = acct.base
	w.c, err = s.newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)

	// The first read starts a minute before the watch: 2026-12-20T09:59:00Z.
	f.override(route{Method: http.MethodGet, Path: incrementalPath, Query: map[string]string{"start_time": "1797760740"}, Body: map[string]any{
		"tickets":      []map[string]any{exportTicket(1, "urgent", "new", 41), exportTicket(2, "urgent", "open", 99), exportTicket(3, "high", "open", 41)},
		"after_cursor": "cur1", "end_of_stream": false,
	}})
	f.override(route{Method: http.MethodGet, Path: incrementalPath, Query: map[string]string{"cursor": "cur1"}, Body: map[string]any{
		"tickets":      []map[string]any{exportTicket(4, "urgent", "solved", 41)},
		"after_cursor": "cur2", "end_of_stream": true,
	}})
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, "1", ev.Target.Name)
	assert.Equal(t, "41", ev.Target.Namespace)
	assert.Equal(t, "urgent", ev.Facts["priority"])
	assert.Equal(t, "Checkout down", ev.Detail)
	assert.NotContains(t, ev.Facts, "requester_id")
	_, err = pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
	require.NoError(t, err)

	// The next poll carries on from the cursor; a ticket already reported does not fire again, one raised to urgent does.
	f.override(route{Method: http.MethodGet, Path: incrementalPath, Query: map[string]string{"cursor": "cur2"}, Body: map[string]any{
		"tickets":      []map[string]any{exportTicket(1, "urgent", "open", 41), exportTicket(3, "urgent", "open", 41)},
		"after_cursor": "cur3", "end_of_stream": true,
	}})
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 2)
	assert.Equal(t, "3", events[1].Target.Name)
	assert.Len(t, f.calls(http.MethodGet, incrementalPath), 3)
}

func TestUrgentWatchNeedsGroups(t *testing.T) {
	_, err := newUrgentWatch(map[string]any{}, nil, nil)
	assert.Error(t, err)
	_, err = newUrgentWatch(map[string]any{"groups": []string{"Tier 1"}}, nil, nil)
	assert.Error(t, err)
}
