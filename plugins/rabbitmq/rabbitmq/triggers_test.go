package rabbitmq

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
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	return newWatch(newAPIClient(context.Background(), config), config.PageSize, params)
}

func listing(queues ...map[string]any) []any {
	out := make([]any, len(queues))
	for i, q := range queues {
		out[i] = q
	}
	return out
}

func q(name, queueType string, messages, consumers int) map[string]any {
	return map[string]any{"name": name, "vhost": "/", "type": queueType, "state": "running", "messages": messages, "consumers": consumers}
}

func TestWatchFiresOnTransitions(t *testing.T) {
	f := newFake(t)
	w := newTestWatch(t, f, map[string]any{"depth_threshold": int64(100)})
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
	ctx, now := context.Background(), time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	key := "GET /api/queues/%2F"

	f.set(key, http.StatusOK, listing(q("orders", "quorum", 10, 2), q("events", "stream", 5000, 1)))
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Empty(t, events, "a healthy queue and a long stream fire nothing")

	f.set(key, http.StatusOK, listing(q("orders", "quorum", 150, 0), q("events", "stream", 5000, 1)))
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 2)
	assert.Equal(t, "depth_exceeded", events[0].Facts["condition"])
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindQueue, Namespace: "/", Name: "orders"}, events[0].Target)
	assert.EqualValues(t, 150, events[0].Facts["messages"])
	assert.Equal(t, "no_consumers", events[1].Facts["condition"])

	f.set(key, http.StatusOK, listing(q("orders", "quorum", 900, 0)))
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 2, "a condition still holding is not reported again, however the depth moves")

	f.set(key, http.StatusOK, listing(q("orders", "quorum", 5, 0)))
	require.NoError(t, w.poll(ctx, now, emit))
	f.set(key, http.StatusOK, listing(q("orders", "quorum", 500, 0)))
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 3, "depth that recovers and returns fires again")
	assert.Equal(t, "depth_exceeded", events[2].Facts["condition"])
}

func TestWatchNamedQueuesAndConditions(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/queues/billing/invoices", http.StatusOK, map[string]any{"name": "invoices", "vhost": "billing", "type": "quorum", "messages": 5000, "consumers": 0})
	w := newTestWatch(t, f, map[string]any{"vhost": "billing", "queues": []string{"invoices", "gone"}, "conditions": []string{"no_consumers"}})
	var got []string
	require.NoError(t, w.poll(context.Background(), time.Now(), func(ev pluginsdk.TriggerEvent) error {
		got = append(got, ev.Facts["condition"].(string)+":"+ev.Target.Namespace+"/"+ev.Target.Name)
		return nil
	}))
	assert.Equal(t, []string{"no_consumers:billing/invoices"}, got, "a missing named queue is skipped and depth is not watched")
}

func TestWatchPollErrorIsReturned(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/queues/%2F", http.StatusUnauthorized, map[string]any{"error": "not_authorised"})
	w := newTestWatch(t, f, nil)
	assert.Error(t, w.poll(context.Background(), time.Now(), func(pluginsdk.TriggerEvent) error { return nil }))
}
