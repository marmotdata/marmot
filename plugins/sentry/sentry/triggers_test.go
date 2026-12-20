package sentry

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWatch(t *testing.T, f *fakeSentry, params map[string]any) (*issueWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	var events []pluginsdk.TriggerEvent
	s := f.source()
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w, err := newIssueWatch(config, params, func(e pluginsdk.TriggerEvent) error {
		events = append(events, e)
		return nil
	}, s.clock)
	require.NoError(t, err)
	w.c, err = s.newAPIClient(context.Background(), config, "test")
	require.NoError(t, err)
	return w, &events
}

func TestWatchNewAndRegressed(t *testing.T) {
	f := newFake(t)
	f.seedIssue("1", map[string]any{"substatus": "new", "level": "error", "firstSeen": "2026-12-20T10:00:00Z"})
	f.seedIssue("2", map[string]any{"substatus": "regressed", "level": "fatal", "activity": []any{
		map[string]any{"id": "a1", "type": "set_regression", "dateCreated": "2026-12-10T00:00:00Z"},
		map[string]any{"id": "a2", "type": "set_regression", "dateCreated": "2026-12-20T09:00:00Z"},
	}})
	f.seedIssue("3", map[string]any{"substatus": "new", "level": "warning"})
	f.seedIssue("4", map[string]any{"substatus": "ongoing", "level": "error"})
	f.routes["GET /projects/acme/checkout/issues/"] = []any{f.issues["1"], f.issues["2"], f.issues["3"], f.issues["4"]}

	w, events := newTestWatch(t, f, map[string]any{"organization": "acme", "projects": []string{"checkout"}})
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 2, "a warning and an ongoing issue do not fire")
	e := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindIssue, Namespace: "acme/checkout", Name: "1"}, e.Target)
	assert.Equal(t, "new", e.Facts["condition"])
	assert.Equal(t, int64(150), e.Facts["events"])
	assert.Equal(t, "ZeroDivisionError: division by zero", e.Detail)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerIssue, "regressed", "2", "2026-12-20T09:00:00Z"), (*events)[1].Fingerprint)

	// Nothing changed: nothing fires again.
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, *events, 2)

	// Issue 2 is resolved, then regresses again: it fires again with a new fingerprint.
	f.routes["GET /projects/acme/checkout/issues/"] = []any{f.issues["1"]}
	require.NoError(t, w.pollOnce(context.Background()))
	f.issues["2"]["activity"] = append(f.issues["2"]["activity"].([]any), map[string]any{"id": "a3", "type": "set_regression", "dateCreated": "2026-12-20T11:30:00Z"})
	f.routes["GET /projects/acme/checkout/issues/"] = []any{f.issues["1"], f.issues["2"]}
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 3)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerIssue, "regressed", "2", "2026-12-20T11:30:00Z"), (*events)[2].Fingerprint)
}

func TestWatchParams(t *testing.T) {
	f := newFake(t)
	f.seedIssue("3", map[string]any{"substatus": "new", "level": "warning"})
	f.routes["GET /projects/acme/checkout/issues/"] = []any{f.issues["3"]}
	w, events := newTestWatch(t, f, map[string]any{"organization": "acme", "projects": []string{"checkout"}, "min_level": "warning", "conditions": []string{"new"}})
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, *events, 1)

	config, err := loadConfig(f.config(map[string]any{"projects": []any{"storefront"}}))
	require.NoError(t, err)
	_, err = newIssueWatch(config, map[string]any{"organization": "acme", "projects": []string{"checkout"}}, nil, nil)
	assert.Error(t, err, "a project outside the config is not watched")
}

func TestWatchFailsOnFirstPoll(t *testing.T) {
	f := newFake(t)
	f.fail["/projects/acme/checkout/issues/"] = 403
	err := f.source().Watch(context.Background(), f.config(nil), triggerIssue, map[string]any{"organization": "acme", "projects": []string{"checkout"}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Error(t, err)
}
