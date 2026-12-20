package pagerduty

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// watchFor makes a watch over the fake with a settable clock, checking every event it emits as Serve would.
func watchFor(t *testing.T, f *fake, params map[string]any, now *time.Time) (*incidentWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	spec := TriggerSpecs()[0]
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	w, err := newIncidentWatch(pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return *now })
	require.NoError(t, err)
	config, err := loadConfig(pluginsdk.RawConfig{"token": testKey})
	require.NoError(t, err)
	w.c, err = (&Source{baseURL: f.srv.URL}).newAPIClient(context.Background(), config, "test")
	require.NoError(t, err)
	return w, &events
}

func TestTriggeredFiresOnceAfterForMinutes(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 20, 9, 5, 0, 0, time.UTC)
	w, events := watchFor(t, f, map[string]any{"services": []any{"PSVC001", "PSVC002"}, "conditions": []any{"triggered"}, "for_minutes": 10}, &now)

	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events, "triggered five minutes ago, under for_minutes")

	now = now.Add(10 * time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1, "PINC002 is acknowledged and PINC003 is on an unwatched service")
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindIncident, Namespace: "PSVC001", Name: "PINC001"}, ev.Target)
	assert.Equal(t, "triggered", ev.Facts["condition"])
	assert.Equal(t, int64(41), ev.Facts["incident_number"])
	assert.Equal(t, int64(15), ev.Facts["triggered_minutes"])
	assert.Equal(t, "Checkout latency high", ev.Detail)

	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, *events, 1, "an incident fires once while it stays triggered")

	// Acknowledged, then triggered again by the acknowledgement timeout: it fires again.
	f.incidents["PINC001"]["status"] = "acknowledged"
	require.NoError(t, w.pollOnce(context.Background()))
	f.incidents["PINC001"]["status"] = "triggered"
	f.incidents["PINC001"]["last_status_change_at"] = "2026-12-20T09:00:00Z"
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, *events, 2)
}

func TestEscalatedFromLog(t *testing.T) {
	f := newFake(t)
	open := incidentObj("PINC001", 41, "Checkout latency high", "triggered", "PSVC001", "2026-12-20T09:00:00Z")
	closed := incidentObj("PINC009", 49, "Old", "resolved", "PSVC001", "2026-12-20T09:00:00Z")
	other := incidentObj("PINC003", 43, "Card declines", "triggered", "PSVC003", "2026-12-20T09:00:00Z")
	f.accountLog = []map[string]any{
		{"id": "LE1", "type": "escalate_log_entry", "created_at": "2026-12-20T09:20:00Z", "incident": open},
		{"id": "LE2", "type": "acknowledge_log_entry", "created_at": "2026-12-20T09:21:00Z", "incident": open},
		{"id": "LE3", "type": "escalate_log_entry", "created_at": "2026-12-20T09:22:00Z", "incident": closed},
		{"id": "LE4", "type": "escalate_log_entry", "created_at": "2026-12-20T09:23:00Z", "incident": other},
	}
	now := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
	w, events := watchFor(t, f, map[string]any{"services": []any{"PSVC001"}, "conditions": []any{"escalated"}}, &now)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, "escalated", ev.Facts["condition"])
	assert.Equal(t, time.Date(2026, 12, 20, 9, 20, 0, 0, time.UTC), ev.ObservedAt)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerIncidentOpen, "escalated", "PINC001", "LE1"), ev.Fingerprint)

	logs := f.reqs("GET", "/log_entries")
	require.Len(t, logs, 1)
	assert.Contains(t, logs[0].Query, "since=2026-12-20T09%3A30%3A00Z")
	assert.Contains(t, logs[0].Query, "include%5B%5D=incidents")

	// The next poll reads on from where this one stopped.
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Contains(t, f.reqs("GET", "/log_entries")[1].Query, "since=2026-12-20T09%3A30%3A00Z&until=2026-12-20T09%3A31%3A00Z")
}

func TestWatchRefusals(t *testing.T) {
	s := &Source{}
	err := s.Watch(context.Background(), pluginsdk.RawConfig{"token": testKey}, "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	err = s.Watch(context.Background(), pluginsdk.RawConfig{"token": testKey}, triggerIncidentOpen, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// A key PagerDuty refuses fails the first poll, before any event.
	f := newFake(t)
	s = &Source{baseURL: f.srv.URL}
	err = s.Watch(context.Background(), pluginsdk.RawConfig{"token": "wrong"}, triggerIncidentOpen, map[string]any{"services": []string{"PSVC001"}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.ErrorContains(t, err, "401")
}
