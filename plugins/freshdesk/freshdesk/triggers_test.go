package freshdesk

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestTicketCreatedWatch(t *testing.T) {
	f := newFake(t)
	listed := []map[string]any{
		ticketBody(map[string]any{"id": 1, "created_at": "2026-12-20T10:00:05Z", "group_id": 41, "subject": "VPN down"}),
		ticketBody(map[string]any{"id": 2, "created_at": "2026-12-20T09:00:00Z", "group_id": 41}),
		ticketBody(map[string]any{"id": 3, "created_at": "2026-12-20T10:00:06Z", "group_id": 99}),
	}
	f.override(route{Method: http.MethodGet, Path: "/api/v2/tickets", Query: map[string]string{"updated_since": "2026-12-20T09:59:00Z", "order_by": "updated_at", "order_type": "asc", "per_page": "100", "page": "1"}, Body: listed})

	w, err := newCreatedWatch(map[string]any{"groups": []string{"41"}}, nil, func() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) })
	require.NoError(t, err)
	var events []pluginsdk.TriggerEvent
	w.emit = func(e pluginsdk.TriggerEvent) error { events = append(events, e); return nil }
	w.base = f.base()
	w.c = f.source().newAPIClient(context.Background(), &Config{APIKey: testKey}, "test")

	require.NoError(t, w.pollOnce(context.Background()))
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 1, "only the new ticket in a watched group fires, and only once")
	e := events[0]
	assert.Equal(t, "VPN down", e.Detail)
	assert.Equal(t, map[string]any{"condition": "created", "ticket_id": "1", "group_id": "41", "created_at": "2026-12-20T10:00:05Z", "priority": "high", "status": "open", "type": "Incident"}, e.Facts)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindTicket, Namespace: "41", Name: "1"}, e.Target)
	for _, v := range e.Facts {
		assert.NotContains(t, v, "colorful", "the description is never read")
		assert.NotContains(t, v, "@customer.example")
	}
}

func TestTicketCreatedWatchParams(t *testing.T) {
	now := time.Now
	_, err := newCreatedWatch(map[string]any{}, nil, now)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	_, err = newCreatedWatch(map[string]any{"groups": []string{"Tier 1"}}, nil, now)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	err = (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"domain": "acme", "api_key": testKey}, "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}

func TestTicketCreatedWatchFailsOnBadKey(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), pluginsdk.RawConfig{"domain": "acme", "api_key": "wrong"}, triggerTicketCreated, map[string]any{"groups": []string{"41"}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}
