package jenkins

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWatch(t *testing.T, f *fake, params map[string]any) *watch {
	t.Helper()
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	return newWatch(newConfiguredClient(context.Background(), config), config, params)
}

func collect(t *testing.T, w *watch) []pluginsdk.TriggerEvent {
	t.Helper()
	var got []pluginsdk.TriggerEvent
	require.NoError(t, w.poll(context.Background(), time.Unix(0, 0), func(ev pluginsdk.TriggerEvent) error {
		_, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
		require.NoError(t, err)
		got = append(got, ev)
		return nil
	}))
	return got
}

func TestWatchReportsEachFailedBuildOnce(t *testing.T) {
	f := newFake(t)
	w := newTestWatch(t, f, nil)

	first := collect(t, w)
	require.Len(t, first, 2, "data/orders-etl failed and data/shop/main is unstable; deploy-api succeeded")
	assert.Equal(t, "data/orders-etl", first[0].Target.Name)
	assert.Equal(t, "data", first[0].Target.Namespace)
	assert.Equal(t, kindJob, first[0].Target.Kind)
	assert.Equal(t, map[string]any{"condition": "failure", "job": "data/orders-etl", "build": int64(12)}, first[0].Facts)
	assert.Equal(t, "unstable", first[1].Facts["condition"])

	assert.Empty(t, collect(t, w), "the same builds are not reported again")

	jobs := f.json["/job/data|jobs"].(map[string]any)["jobs"].([]any)
	etl := copyMap(jobs[0].(map[string]any))
	etl["lastCompletedBuild"] = map[string]any{"number": 13, "result": "FAILURE"}
	f.set("/job/data|jobs", map[string]any{"jobs": []any{etl, jobs[1], jobs[2]}})
	again := collect(t, w)
	require.Len(t, again, 1, "a new failed build fires")
	assert.Equal(t, int64(13), again[0].Facts["build"])
}

func TestWatchNamedJobsAndResults(t *testing.T) {
	f := newFake(t)
	w := newTestWatch(t, f, map[string]any{"jobs": []string{"data/orders-etl"}, "results": []string{"unstable"}})
	assert.Empty(t, collect(t, w), "orders-etl failed, which is not a watched result")

	w = newTestWatch(t, f, map[string]any{"jobs": []string{"data/orders-etl"}})
	assert.Len(t, collect(t, w), 1)
}
