package stripe

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripego "github.com/stripe/stripe-go/v87"
)

func TestWebhookDisabledFiresOncePerDisable(t *testing.T) {
	f := newFake(t)
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w := newWatch((&Source{}).client(context.Background(), config).webhookEndpoints, map[string]any{})
	var events []pluginsdk.TriggerEvent
	emit := func(e pluginsdk.TriggerEvent) error { events = append(events, e); return nil }
	ctx, now := context.Background(), time.Unix(1700000000, 0)

	require.NoError(t, w.poll(ctx, now, emit))
	assert.Empty(t, events, "an enabled endpoint fires nothing")

	f.endpoints[0]["status"] = "disabled"
	require.NoError(t, w.poll(ctx, now, emit))
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 1, "a disabled endpoint fires once")
	ev := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindWebhook, Name: "we_orders"}, ev.Target)
	assert.Equal(t, map[string]any{"status": "disabled", "livemode": false, "enabled_event_count": int64(2), "url_host": "hooks.example.com"}, ev.Facts)
	assert.Equal(t, "Order service", ev.Detail)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerWebhookDisabled, "we_orders"), ev.Fingerprint)

	f.endpoints[0]["status"] = "enabled"
	require.NoError(t, w.poll(ctx, now, emit))
	f.endpoints[0]["status"] = "disabled"
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 2, "disabled again after being enabled fires again")
}

func TestWebhookDisabledFiltersEndpoints(t *testing.T) {
	endpoints := []*stripego.WebhookEndpoint{{ID: "we_a", Status: "disabled"}, {ID: "we_b", Status: "disabled"}}
	w := newWatch(func(context.Context) ([]*stripego.WebhookEndpoint, error) { return endpoints, nil }, map[string]any{"endpoints": []string{"we_b"}})
	var got []string
	require.NoError(t, w.poll(context.Background(), time.Now(), func(e pluginsdk.TriggerEvent) error { got = append(got, e.Target.Name); return nil }))
	assert.Equal(t, []string{"we_b"}, got)
}
