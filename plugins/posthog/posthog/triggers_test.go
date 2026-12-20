package posthog

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func watchFor(t *testing.T, f *fake, trigger string, params map[string]any) *watch {
	t.Helper()
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c, err := (&Source{}).client(context.Background(), cfg)
	require.NoError(t, err)
	return newWatch(c, cfg, trigger, params)
}

func collect(t *testing.T, w *watch) []pluginsdk.TriggerEvent {
	t.Helper()
	var got []pluginsdk.TriggerEvent
	require.NoError(t, w.poll(context.Background(), time.Unix(1700000000, 0), func(ev pluginsdk.TriggerEvent) error {
		spec := TriggerSpecs()[0]
		if ev.Trigger == triggerBatchExportFailed {
			spec = TriggerSpecs()[1]
		}
		_, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		got = append(got, ev)
		return nil
	}))
	return got
}

func TestEventCreatedFiresOnlyForNewEvents(t *testing.T) {
	f := newFake(t)
	w := watchFor(t, f, triggerEventCreated, map[string]any{"projects": []string{"12345"}})
	assert.Empty(t, collect(t, w), "events defined when the watch starts never fire")

	page := f.routes["GET "+apiPath(webApp, "event_definitions/")].(map[string]any)
	results := page["results"].([]any)
	page["results"] = append(results,
		map[string]any{"id": "0188a1b2-0000-7000-8000-000000000009", "name": "Plan Upgraded", "description": nil, "verified": false},
		map[string]any{"id": "0188a1b2-0000-7000-8000-00000000000a", "name": "documented_one", "description": "Has words", "verified": false},
	)
	got := collect(t, w)
	require.Len(t, got, 2)
	assert.Equal(t, "Plan Upgraded", got[0].Facts["event_name"])
	assert.Equal(t, false, got[0].Facts["documented"])
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindEvent, Namespace: "12345", Name: "0188a1b2-0000-7000-8000-000000000009"}, got[0].Target)
	assert.Empty(t, collect(t, w), "each new event fires once")

	// undocumented_only skips events that already have a description.
	w = watchFor(t, f, triggerEventCreated, map[string]any{"projects": []string{"12345"}, "undocumented_only": true})
	page["results"] = results
	collect(t, w)
	page["results"] = append(results,
		map[string]any{"id": "0188a1b2-0000-7000-8000-000000000009", "name": "Plan Upgraded", "description": nil},
		map[string]any{"id": "0188a1b2-0000-7000-8000-00000000000a", "name": "documented_one", "description": "Has words"},
	)
	got = collect(t, w)
	require.Len(t, got, 1)
	assert.Equal(t, "Plan Upgraded", got[0].Facts["event_name"])
}

func TestBatchExportFailedFiresOncePerRun(t *testing.T) {
	f := newFake(t)
	w := watchFor(t, f, triggerBatchExportFailed, nil)
	got := collect(t, w)
	require.Len(t, got, 1, "be-1's newest finished run failed; be-2 has none and be-3 succeeded")
	assert.Equal(t, "Events to Snowflake", got[0].Facts["batch_export"])
	assert.Equal(t, "Failed", got[0].Facts["status"])
	assert.Equal(t, "Snowflake: insufficient privileges", got[0].Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindBatchExport, Namespace: "12345", Name: "be-1"}, got[0].Target)
	assert.Empty(t, collect(t, w))

	exports := f.routes["GET "+apiPath(webApp, "batch_exports/")].(map[string]any)["results"].([]any)
	exports[0].(map[string]any)["latest_runs"] = []any{map[string]any{"id": "run-3", "status": "TimedOut"}, map[string]any{"id": "run-1", "status": "Failed"}}
	got = collect(t, w)
	require.Len(t, got, 1)
	assert.Equal(t, "run-3", got[0].Facts["run_id"])
}

func TestFact(t *testing.T) {
	long := ""
	for range 300 {
		long += "é"
	}
	assert.LessOrEqual(t, len(fact(long)), pluginsdk.MaxTriggerFactLength)
	assert.Equal(t, "a b", fact("a\nb"))
}
