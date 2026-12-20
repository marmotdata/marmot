package airbyte

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailedJobWatch(t *testing.T) {
	f, srv := newFake(t)
	f.jobs = append(f.jobs,
		map[string]any{"jobId": 8, "status": "failed", "jobType": "sync", "startTime": "2026-12-01T01:00:00Z", "connectionId": connID},
		map[string]any{"jobId": 9, "status": "incomplete", "jobType": "sync", "startTime": "2026-12-01T02:00:00Z", "connectionId": connID},
	)
	cfg, err := parseConfig(baseConfig(srv.URL))
	require.NoError(t, err)
	spec := TriggerSpecs()[0]
	now := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)

	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		_, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, ev)
		return nil
	}
	w := newFailedJobWatch(newClient(context.Background(), cfg, "test"), cfg, map[string]any{}, now)
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, events, 2)
	assert.Equal(t, "failed", events[0].Facts["condition"])
	assert.Equal(t, int64(8), events[0].Facts["job_id"])
	assert.Equal(t, connID, events[0].Target.Name)
	assert.Equal(t, "incomplete", events[1].Facts["condition"])
	assert.Contains(t, f.requests, "GET /jobs?jobType=sync&limit=100&offset=0&orderBy=updatedAt%7CDESC&status=failed&updatedAtStart=2026-12-01T02%3A00%3A00Z")

	// The same failures are not reported again.
	require.NoError(t, w.poll(context.Background(), now.Add(time.Minute), emit))
	assert.Len(t, events, 2)
}

func TestFailedJobWatchFilters(t *testing.T) {
	f, srv := newFake(t)
	f.jobs = append(f.jobs,
		map[string]any{"jobId": 8, "status": "failed", "jobType": "sync", "startTime": "2026-12-01T01:00:00Z", "connectionId": connID},
		map[string]any{"jobId": 9, "status": "incomplete", "jobType": "sync", "startTime": "2026-12-01T02:00:00Z", "connectionId": connID},
	)
	cfg, err := parseConfig(baseConfig(srv.URL))
	require.NoError(t, err)
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil }

	w := newFailedJobWatch(newClient(context.Background(), cfg, "test"), cfg, map[string]any{"conditions": []string{"failed"}}, time.Now())
	require.NoError(t, w.poll(context.Background(), time.Now(), emit))
	assert.Len(t, events, 1)

	events = nil
	w = newFailedJobWatch(newClient(context.Background(), cfg, "test"), cfg, map[string]any{"connections": []string{"99999999-9999-4999-8999-999999999999"}}, time.Now())
	require.NoError(t, w.poll(context.Background(), time.Now(), emit))
	assert.Empty(t, events)
}
