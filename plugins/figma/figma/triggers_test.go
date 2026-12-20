package figma

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// watchFor makes a watch over the fake, checking every event it emits as Serve would.
func watchFor(t *testing.T, f *fake, params map[string]any) (*libraryWatch, *[]pluginsdk.TriggerEvent) {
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
	w, err := newLibraryWatch(pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return testNow })
	require.NoError(t, err)
	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}})
	require.NoError(t, err)
	w.c, err = f.source().newAPIClient(context.Background(), config, "test")
	require.NoError(t, err)
	return w, &events
}

func TestLibraryPublished(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, map[string]any{"files": []any{"LIB1"}})
	ctx := context.Background()

	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "the first poll only sets the baseline")
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "nothing published")

	// A publish: one component republished and one style added.
	f.comps["LIB1"][1]["updated_at"] = "2026-12-20T09:30:00Z"
	f.styles["LIB1"] = append(f.styles["LIB1"], map[string]any{"key": "sty-new", "node_id": "2:3", "style_type": "EFFECT", "name": "Shadow", "description": "", "created_at": "2026-12-20T09:30:00Z", "updated_at": "2026-12-20T09:30:00Z", "user": user()})
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, triggerLibraryPublished, ev.Trigger)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindFile, Name: "LIB1"}, ev.Target)
	assert.Equal(t, map[string]any{"file_key": "LIB1", "added": int64(1), "changed": int64(1), "removed": int64(0), "latest_published_at": "2026-12-20T09:30:00Z"}, ev.Facts)
	assert.Equal(t, "Core library", ev.Detail)
	assert.Equal(t, time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC), ev.ObservedAt)
	assert.NotContains(t, ev.Detail, trapHandle)

	// Seen again: no second event for the same publish.
	require.NoError(t, w.pollOnce(ctx))
	assert.Len(t, *events, 1)

	// A removal fires too, at the time it was seen.
	f.sets["LIB1"] = nil
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 2)
	assert.Equal(t, int64(1), (*events)[1].Facts["removed"])
	assert.Equal(t, testNow, (*events)[1].ObservedAt)
	assert.NotEqual(t, ev.Fingerprint, (*events)[1].Fingerprint)
	assert.Zero(t, f.writes())
}

func TestLibraryPublishedFailsFirstPollOnDeniedRead(t *testing.T) {
	f := newFake(t)
	f.fail["/v1/files/LIB1/components"] = http.StatusForbidden
	w, events := watchFor(t, f, map[string]any{"files": []any{"LIB1"}})
	err := w.run(context.Background())
	require.Error(t, err)
	assert.Empty(t, *events)
}

func TestWatchRefusesUnknownTrigger(t *testing.T) {
	err := (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}}, "nope", nil, nil)
	assert.Error(t, err)
}
