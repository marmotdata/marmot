package datadog

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// watchFor makes a watch over the fake, checking every event it emits as Serve would.
func watchFor(t *testing.T, f *fake, params map[string]any) (*monitorWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	spec := TriggerSpecs()[0]
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		ev.Trigger = spec.Name
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	s := &Source{baseURL: f.srv.URL, now: func() time.Time { return testNow }}
	w, err := newMonitorWatch(s, pluginsdk.NormalizeTriggerParams(spec, params), emit)
	require.NoError(t, err)
	config, err := loadConfig(keyConfig(nil))
	require.NoError(t, err)
	w.c, err = s.newAPIClient(context.Background(), config, "test")
	require.NoError(t, err)
	return w, &events
}

func setState(f *fake, id int, state, modified string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.monitors {
		if m["id"] == id {
			m["overall_state"] = state
			m["overall_state_modified"] = modified
		}
	}
}

func TestMonitorAlertFiresOncePerTransition(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, map[string]any{"services": []any{"checkout-api", "orders-db"}})

	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1, "1001 is alerting when the watch starts; 1002 is OK")
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindMonitor, Namespace: "checkout-api", Name: "1001"}, ev.Target)
	assert.Equal(t, "alert", ev.Facts["condition"])
	assert.Equal(t, int64(1001), ev.Facts["monitor_id"])
	assert.Equal(t, int64(2), ev.Facts["priority"])
	assert.Equal(t, "Checkout p99 latency", ev.Detail)
	assert.Equal(t, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), ev.ObservedAt.UTC())
	assert.Equal(t, "monitor_tags=service%3Acheckout-api&page=0&page_size=100", f.reqs(http.MethodGet, "/api/v1/monitor")[0].Query)

	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, *events, 1, "still alerting: nothing new")

	setState(f, 1001, "Warn", "2026-12-20T09:10:00+00:00")
	setState(f, 1002, "Alert", "2026-12-20T09:10:00+00:00")
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 3)
	assert.Equal(t, "warn", (*events)[1].Facts["condition"])
	assert.Equal(t, "orders-db", (*events)[2].Target.Namespace)
	assert.NotEqual(t, (*events)[0].Fingerprint, (*events)[1].Fingerprint)

	setState(f, 1001, "OK", "2026-12-20T09:20:00+00:00")
	require.NoError(t, w.pollOnce(context.Background()))
	setState(f, 1001, "Alert", "2026-12-20T09:30:00+00:00")
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 4, "recovered and alerting again fires again")
	assert.NotEqual(t, (*events)[0].Fingerprint, (*events)[3].Fingerprint)
}

func TestMonitorAlertStateFilter(t *testing.T) {
	f := newFake(t)
	setState(f, 1001, "Warn", "2026-12-20T09:00:00+00:00")
	w, events := watchFor(t, f, map[string]any{"services": []any{"checkout-api"}, "states": []any{"alert"}})
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events)
}

func TestWatchFailsFirstPollOnDeniedAccess(t *testing.T) {
	f := newFake(t)
	f.fail["/api/v1/monitor"] = http.StatusForbidden
	s := &Source{baseURL: f.srv.URL}
	err := s.Watch(context.Background(), keyConfig(nil), triggerMonitorAlert, map[string]any{"services": []string{"checkout-api"}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	err = s.Watch(context.Background(), keyConfig(nil), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}
