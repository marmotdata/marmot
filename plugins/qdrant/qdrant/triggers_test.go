package qdrant

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pollOnce(t *testing.T, w *watch) []pluginsdk.TriggerEvent {
	t.Helper()
	var got []pluginsdk.TriggerEvent
	spec := TriggerSpecs()[0]
	require.NoError(t, w.poll(context.Background(), time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), func(ev pluginsdk.TriggerEvent) error {
		// Serve checks every event against the manifest; so does this test.
		_, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		got = append(got, ev)
		return nil
	}))
	return got
}

func TestWatchFiresOnTransitions(t *testing.T) {
	f := newFake(t)
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w := newWatch(newSourceClient(context.Background(), config), nil)

	assert.Empty(t, pollOnce(t, w), "healthy collections raise nothing")

	f.collections["reviews"]["status"] = "red"
	f.collections["products_v1"]["status"] = "yellow"
	got := pollOnce(t, w)
	require.Len(t, got, 1, "yellow is off by default")
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindCollection, Name: "reviews"}, got[0].Target)
	assert.Equal(t, conditionStatusRed, got[0].Facts["condition"])
	assert.Equal(t, int64(3), got[0].Facts["points_count"])

	assert.Empty(t, pollOnce(t, w), "a condition that still holds fires once")

	f.collections["reviews"]["status"] = "green"
	assert.Empty(t, pollOnce(t, w))
	f.collections["reviews"]["status"] = "red"
	assert.Len(t, pollOnce(t, w), 1, "a cleared condition fires again")
}

func TestWatchOptimizerErrorAndYellow(t *testing.T) {
	f := newFake(t)
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w := newWatch(newSourceClient(context.Background(), config), map[string]any{
		"collections": []string{"products_v1", "gone"},
		"conditions":  []string{conditionStatusYellow, conditionOptimizerError},
	})
	f.collections["products_v1"]["status"] = "yellow"
	f.collections["products_v1"]["optimizer_status"] = map[string]any{"error": "No space left on device"}
	f.collections["reviews"]["status"] = "red"

	got := pollOnce(t, w)
	require.Len(t, got, 2)
	assert.Equal(t, conditionStatusYellow, got[0].Facts["condition"])
	assert.Equal(t, conditionOptimizerError, got[1].Facts["condition"])
	assert.Equal(t, "No space left on device", got[1].Detail)
	assert.Equal(t, false, got[1].Facts["optimizer_ok"])
	assert.NotEqual(t, got[0].Fingerprint, got[1].Fingerprint)
}

func TestOptimizerStatus(t *testing.T) {
	ok, _ := optimizerStatus([]byte(`"ok"`))
	assert.True(t, ok)
	ok, msg := optimizerStatus([]byte(`{"error":"boom"}`))
	assert.False(t, ok)
	assert.Equal(t, "boom", msg)
}
