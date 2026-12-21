package onetrust

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

func watchFor(t *testing.T, f *fake) (*activityWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c, err := f.source().client(context.Background(), cfg)
	require.NoError(t, err)
	spec := TriggerSpecs()[0]
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	return newActivityWatch(c, pluginsdk.NormalizeTriggerParams(spec, map[string]any{"poll_seconds": 300}), emit, func() time.Time { return testNow }), &events
}

func TestTriggerManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestWatchFiresOnAddedUpdatedAndRemoved(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f)
	assert.Equal(t, 300*time.Second, w.poll)
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events, "the first poll only sets the baseline")
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events, "nothing changed")

	f.mu.Lock()
	// Onboarding is updated, marketing is removed and a new activity appears.
	f.routes["GET "+inv+"processing-activities/"+paOnboarding].(map[string]any)["data"].(map[string]any)["updatedDate"] = "2026-12-20T10:00:00Z"
	const added = "11111111-1111-4111-8111-333333333333"
	f.routes["GET "+inv+"processing-activities?page=1&size=50"] = map[string]any{
		"data": []any{map[string]any{"id": added, "name": "Payroll"}}, "meta": last(1, 2),
	}
	f.routes["GET "+inv+"processing-activities/"+added] = map[string]any{"data": map[string]any{
		"id": added, "name": "Payroll", "number": 7, "status": map[string]any{"key": "active"}, "updatedDate": "2026-12-20T11:00:00Z",
		"owner": []any{opt(userDPO, "dpo@acme.example")},
	}}
	f.mu.Unlock()

	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 3)
	byCond := map[string]pluginsdk.TriggerEvent{}
	for _, ev := range *events {
		byCond[ev.Facts["condition"].(string)] = ev
		assert.Equal(t, triggerActivityChanged, ev.Trigger)
		assert.Equal(t, testNow, ev.ObservedAt)
		assert.NotContains(t, ev.Detail, "@")
	}
	assert.Equal(t, paOnboarding, byCond["updated"].Target.Name)
	assert.Equal(t, "Customer onboarding", byCond["updated"].Detail)
	assert.Equal(t, added, byCond["added"].Target.Name)
	assert.Equal(t, "7", byCond["added"].Facts["number"])
	assert.Equal(t, paMarketing, byCond["removed"].Target.Name)
	assert.Equal(t, "draft", byCond["removed"].Facts["status"])

	*events = nil
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events, "a change fires once")
}

func TestWatchFailsOnFirstPoll(t *testing.T) {
	f := newFake(t)
	f.fail = http.StatusForbidden
	err := f.source().Watch(context.Background(), f.config(nil), triggerActivityChanged, nil, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	err = f.source().Watch(context.Background(), f.config(nil), "nope", nil, nil)
	require.Error(t, err)
}
