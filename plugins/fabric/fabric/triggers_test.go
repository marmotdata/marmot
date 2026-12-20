package fabric

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestJobFailedFiresOncePerFailure(t *testing.T) {
	f := newFake(t)
	old := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.9999999")
	fresh := time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05.9999999")
	failedOld := finished("44444444-4444-4444-8444-000000000002", jobFailed, old)
	failedNew := finished(testJob, jobFailed, fresh)
	failedNew.FailureReason = json.RawMessage(`{"errorCode":"ActivityFailed","message":"the copy failed"}`)
	f.jobs = []jobInstance{failedOld, failedNew, finished("44444444-4444-4444-8444-000000000003", "Completed", fresh)}

	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var events []pluginsdk.TriggerEvent
	done := make(chan error, 1)
	go func() {
		done <- f.source().Watch(ctx, secretConfig(nil), triggerJobFailed, map[string]any{"workspaces": []string{testWS}, "items": []string{testPipeline}}, func(ev pluginsdk.TriggerEvent) error {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, ev)
			return nil
		})
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	require.NoError(t, <-done)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 1, "only the failure after the watch started, once, for the watched item")
	ev := events[0]
	assert.Equal(t, triggerJobFailed, ev.Trigger)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindItem, Namespace: testWS, Name: testPipeline}, ev.Target)
	assert.Equal(t, "ActivityFailed", ev.Facts["error_code"])
	assert.Equal(t, "nightly", ev.Facts["item_name"])
	assert.Equal(t, "DataPipeline", ev.Facts["item_type"])
	assert.Equal(t, "the copy failed", ev.Detail)
}

func TestJobFailedNeedsWorkspaces(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), secretConfig(nil), triggerJobFailed, map[string]any{}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	err = f.source().Watch(context.Background(), secretConfig(nil), "nope", map[string]any{"workspaces": []string{testWS}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
}

func TestJobFailedStopsWhenRefused(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), pluginsdk.RawConfig{"access_token": "stale"}, triggerJobFailed, map[string]any{"workspaces": []string{testWS}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Equal(t, 401, statusOf(err))
}
