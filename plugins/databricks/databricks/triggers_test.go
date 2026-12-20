package databricks

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The watch reports each failed run once, skips runs that succeeded, and stops quietly when its context ends.
func TestWatchReportsEachFailedRunOnce(t *testing.T) {
	f := newFake(t)
	now := time.UnixMilli(1766196400000).UTC()
	since := now.Add(-60 * time.Second).UnixMilli()
	runs := `{"runs":[
		{"job_id":1001,"run_id":5002,"state":{"life_cycle_state":"TERMINATED","result_state":"FAILED","state_message":"Task load failed"},"start_time":1766196000000,"end_time":1766196300000,"attempt_number":0},
		{"job_id":1001,"run_id":5001,"state":{"life_cycle_state":"TERMINATED","result_state":"SUCCESS"},"start_time":1766196000000,"end_time":1766196100000}],"has_more":false}`
	f.override(route{Name: "completed runs", Method: http.MethodGet, Path: "/api/2.2/jobs/runs/list",
		Query:    map[string]string{"job_id": "1001", "completed_only": "true", "start_time_from": jsonNumber(since), "limit": "25"},
		Response: json.RawMessage(runs)})

	c, err := f.source().newClient(context.Background(), mustParse(t, f.config(nil)), f.config(nil), "")
	require.NoError(t, err)
	var events []pluginsdk.TriggerEvent
	w := &runWatch{client: c, jobIDs: []int64{1001}, seen: map[int64]int64{}, now: func() time.Time { return now },
		emit: func(e pluginsdk.TriggerEvent) error { events = append(events, e); return nil }}
	polls := 0
	c.sleep = func(ctx context.Context, _ time.Duration) error {
		polls++
		if polls > 2 {
			return context.Canceled
		}
		return nil
	}
	require.NoError(t, w.run(context.Background(), 60*time.Second))
	f.checkMatched(t)

	require.Len(t, events, 1, "three polls, one failure")
	e := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindJobRun, Namespace: "1001", Name: "5002"}, e.Target)
	assert.Equal(t, "failed", e.Facts["condition"])
	assert.Equal(t, "Task load failed", e.Detail)
	assert.Equal(t, time.UnixMilli(1766196300000).UTC(), e.ObservedAt)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerJobRunFailed, "failed", "1001", "5002"), e.Fingerprint)
}

func TestWatchRefusesAnUnknownTrigger(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), f.config(nil), "job_run_succeeded", nil, func(pluginsdk.TriggerEvent) error { return nil })
	assert.ErrorContains(t, err, "not in the plugin's manifest")
}

func mustParse(t *testing.T, raw pluginsdk.RawConfig) *Config {
	t.Helper()
	c, err := parseConfig(raw)
	require.NoError(t, err)
	return c
}

func jsonNumber(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}
