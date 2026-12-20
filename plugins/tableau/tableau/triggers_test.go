package tableau

import (
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailureWatchReportsOnlyNewFailures(t *testing.T) {
	f := newFake(t)
	cfg, err := parseConfig(f.config())
	require.NoError(t, err)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	w := &failureWatch{config: cfg, seen: map[string]bool{}, now: func() time.Time { return now }}

	f.failedJobs = []map[string]any{{"id": "old-job", "status": "Failed", "jobType": "refresh_extracts", "title": "Orders"}}
	events, err := w.poll(t.Context(), true)
	require.NoError(t, err)
	assert.Empty(t, events, "failures from before the watch are not replayed")

	f.failedJobs = []map[string]any{
		{"id": "new-job", "status": "Failed", "jobType": "refresh_extracts", "title": "Orders", "subtitle": "Data source", "endedAt": "2026-12-19T11:59:00Z"},
		{"id": "old-job", "status": "Failed", "jobType": "refresh_extracts", "title": "Orders"},
	}
	events, err = w.poll(t.Context(), false)
	require.NoError(t, err)
	require.Len(t, events, 1)
	ev, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], events[0])
	require.NoError(t, err)
	assert.Equal(t, "new-job", ev.Target.Name)
	assert.Equal(t, "failed", ev.Facts["condition"])
	assert.Equal(t, "Orders", ev.Facts["title"])
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerExtractRefreshFailed, "new-job"), ev.Fingerprint)

	events, err = w.poll(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, events, "each failure fires once")
	assert.Equal(t, 1, f.signIns, "the session is reused between polls")
}

func TestFailureWatchSignsInAgainWhenTheSessionExpires(t *testing.T) {
	f := newFake(t)
	cfg, err := parseConfig(f.config())
	require.NoError(t, err)
	w := &failureWatch{config: cfg, seen: map[string]bool{}, now: time.Now}
	_, err = w.poll(t.Context(), true)
	require.NoError(t, err)

	w.client.token = "expired"
	_, err = w.poll(t.Context(), false)
	require.NoError(t, err)
	assert.Equal(t, 2, f.signIns)
}

func TestWatchRefusesUnknownTrigger(t *testing.T) {
	err := (&Source{}).Watch(t.Context(), pluginsdk.RawConfig{}, "nope", nil, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Error(t, err)
}
