package azuredatafactory

import (
	"context"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestWatchReportsEachFailedRunOnce(t *testing.T) {
	f := newFake(t)
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	f.runs = []pipelineRun{
		// Failed before the watch started: not reported.
		{RunID: "11111111-1111-4111-8111-111111111111", PipelineName: "load_orders", Status: runStatusFailed, RunEnd: "2026-12-20T08:59:00Z", LastUpdated: "2026-12-20T08:59:00Z"},
		{RunID: testRun, PipelineName: "load_orders", Status: runStatusFailed, RunEnd: "2026-12-20T09:00:30Z", LastUpdated: "2026-12-20T09:00:30Z", Message: "Operation on target CopyToSnowflake failed\x07"},
		// Not failed: the query filters these out, and the plugin ignores one that slips through.
		{RunID: testChildRun, PipelineName: "export_orders", Status: "Succeeded", RunEnd: "2026-12-20T09:00:40Z"},
	}
	s := f.source()
	var mu sync.Mutex
	now := start
	s.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Second)
		return now
	}

	ctx, cancel := context.WithCancel(context.Background())
	var events []pluginsdk.TriggerEvent
	done := make(chan error, 1)
	go func() {
		done <- s.Watch(ctx, secretConfig(nil), triggerRunFailed, map[string]any{"factories": []string{testRG + "/" + testFactory}}, func(ev pluginsdk.TriggerEvent) error {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			return nil
		})
	}()
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.bodies["POST "+factoryBase+"/queryPipelineRuns"]) >= 3
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	require.NoError(t, <-done)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 1, "polls overlap, yet the run fires once")
	ev := events[0]
	assert.Equal(t, kindPipeline, ev.Target.Kind)
	assert.Equal(t, testRG+"/"+testFactory, ev.Target.Namespace)
	assert.Equal(t, "load_orders", ev.Target.Name)
	assert.Equal(t, map[string]any{"condition": conditionFailed, "resource_group": testRG, "factory": testFactory, "pipeline": "load_orders", "run_id": testRun}, ev.Facts)
	assert.Equal(t, "Operation on target CopyToSnowflake failed\x07", ev.Detail, "the detail is untrusted text the host sanitises")
	assert.NotEmpty(t, ev.Fingerprint)

	f.mu.Lock()
	body := f.bodies["POST "+factoryBase+"/queryPipelineRuns"][0]
	f.mu.Unlock()
	assert.Contains(t, body, `"filters":[{"operand":"Status","operator":"Equals","values":["Failed"]}]`)
	assert.Contains(t, body, `"lastUpdatedAfter":"2026-12-20T09:00:01.000Z"`, "the first poll looks back no further than the watch's start")
}

func TestWatchStopsWhenAzureRefusesTheIdentity(t *testing.T) {
	f := newFake(t)
	f.failPath = factoryBase + "/queryPipelineRuns"
	err := f.source().Watch(context.Background(), secretConfig(nil), triggerRunFailed, map[string]any{"factories": []string{testRG + "/" + testFactory}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
}

func TestWatchRefusesBadParams(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), secretConfig(nil), "other", nil, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = f.source().Watch(context.Background(), secretConfig(nil), triggerRunFailed, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
}
