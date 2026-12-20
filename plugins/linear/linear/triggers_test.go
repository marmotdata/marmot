package linear

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var watchStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func watched(id, ident, created string, priority int, state map[string]any, labels []string, history []map[string]any) map[string]any {
	var l []any
	for _, n := range labels {
		l = append(l, map[string]any{"id": "l-" + n, "name": n})
	}
	n := map[string]any{
		"id": id, "identifier": ident, "title": "Title of " + ident, "priority": priority,
		"createdAt": created, "updatedAt": created, "team": map[string]any{"key": "ENG"},
		"state": state, "labels": map[string]any{"nodes": l},
	}
	if history != nil {
		n["history"] = map[string]any{"nodes": history}
	}
	return n
}

var (
	todo  = map[string]any{"id": "s-todo", "name": "Todo", "type": "unstarted"}
	doing = map[string]any{"id": "s-doing", "name": "In Progress", "type": "started"}
)

func newTestWatch(t *testing.T, w *workspace, trigger string, params map[string]any) (*issueWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	var events []pluginsdk.TriggerEvent
	spec := TriggerSpecs()[0]
	if trigger == triggerIssueStateChanged {
		spec = TriggerSpecs()[1]
	}
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	params = pluginsdk.NormalizeTriggerParams(spec, params)
	iw, err := newIssueWatch(trigger, params, func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		if err != nil {
			return err
		}
		events = append(events, checked)
		return nil
	}, func() time.Time { return watchStart })
	require.NoError(t, err)
	iw.c = newClient(w.srv.URL, testAPIKey)
	return iw, &events
}

func TestIssueCreatedFiresOnceForNewIssues(t *testing.T) {
	w := newWorkspace(t)
	w.watch = []map[string]any{
		watched("i-old", "ENG-1", "2026-12-10T11:00:00.000Z", 1, todo, nil, nil),
		watched("i-new", "ENG-2", "2026-12-10T12:00:30.000Z", 1, todo, []string{"Bug"}, nil),
	}
	iw, events := newTestWatch(t, w, triggerIssueCreated, map[string]any{"teams": []any{"eng"}})
	require.NoError(t, iw.pollOnce(context.Background()))
	require.NoError(t, iw.pollOnce(context.Background()), "the overlap reads ENG-2 again")
	require.Len(t, *events, 1, "only the issue created after the watch started, once")
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindIssue, Namespace: "ENG", Name: "ENG-2"}, ev.Target)
	assert.Equal(t, "Title of ENG-2", ev.Detail)
	assert.Equal(t, map[string]any{"issue_id": "i-new", "identifier": "ENG-2", "team": "ENG", "priority": "urgent", "state": "Todo", "state_type": "unstarted"}, ev.Facts)
	assert.NotContains(t, ev.Facts, "title", "the title travels only as detail")

	// The filter asks for the watched teams, updated since the start less the overlap.
	filter, err := json.Marshal(w.vars[0]["filter"])
	require.NoError(t, err)
	assert.JSONEq(t, `{"team":{"key":{"in":["ENG"]}},"updatedAt":{"gt":"2026-12-10T11:58:00Z"}}`, string(filter))
	assert.Equal(t, "query WatchIssues", w.ops[0])
}

func TestIssueCreatedFilters(t *testing.T) {
	w := newWorkspace(t)
	w.watch = []map[string]any{
		watched("a", "ENG-1", "2026-12-10T12:01:00.000Z", 1, todo, []string{"Bug"}, nil),
		watched("b", "ENG-2", "2026-12-10T12:01:00.000Z", 3, todo, []string{"Bug"}, nil),
		watched("c", "ENG-3", "2026-12-10T12:01:00.000Z", 1, doing, []string{"Bug"}, nil),
		watched("d", "ENG-4", "2026-12-10T12:01:00.000Z", 1, todo, []string{"docs"}, nil),
	}
	iw, events := newTestWatch(t, w, triggerIssueCreated, map[string]any{
		"teams": []any{"ENG"}, "priorities": []any{"urgent", "high"}, "labels": []any{"bug"}, "state_types": []any{"unstarted"},
	})
	require.NoError(t, iw.pollOnce(context.Background()))
	require.Len(t, *events, 1)
	assert.Equal(t, "ENG-1", (*events)[0].Target.Name)
}

func TestIssueStateChangedFiresPerHistoryEntry(t *testing.T) {
	w := newWorkspace(t)
	history := []map[string]any{
		{"id": "h-2", "createdAt": "2026-12-10T12:05:00.000Z", "fromState": doing, "toState": todo},
		{"id": "h-1", "createdAt": "2026-12-10T12:02:00.000Z", "fromState": todo, "toState": doing},
		{"id": "h-0", "createdAt": "2026-12-10T11:00:00.000Z", "fromState": todo, "toState": doing},
		{"id": "h-title", "createdAt": "2026-12-10T12:03:00.000Z", "fromState": nil, "toState": nil},
	}
	w.watch = []map[string]any{watched("i-1", "ENG-1", "2026-11-01T00:00:00.000Z", 2, todo, nil, history)}
	iw, events := newTestWatch(t, w, triggerIssueStateChanged, map[string]any{"teams": []any{"ENG"}})
	require.NoError(t, iw.pollOnce(context.Background()))
	require.NoError(t, iw.pollOnce(context.Background()))
	require.Len(t, *events, 2, "the two moves after the start, once each")
	assert.Equal(t, "In Progress", (*events)[0].Facts["state"], "oldest first")
	assert.Equal(t, "Todo", (*events)[0].Facts["from_state"])
	assert.Equal(t, "started", (*events)[0].Facts["state_type"])
	assert.Equal(t, "Todo", (*events)[1].Facts["state"])
	assert.NotEqual(t, (*events)[0].Fingerprint, (*events)[1].Fingerprint)
	assert.Equal(t, "query WatchIssueStates", w.ops[0])

	// A filter on the state type applies to the state the issue moved to.
	w2 := newWorkspace(t)
	w2.watch = w.watch
	iw, events = newTestWatch(t, w2, triggerIssueStateChanged, map[string]any{"teams": []any{"ENG"}, "state_types": []any{"started"}})
	require.NoError(t, iw.pollOnce(context.Background()))
	require.Len(t, *events, 1)
	assert.Equal(t, "In Progress", (*events)[0].Facts["state"])
}

func TestWatchRefusesBadAccessOnTheFirstPoll(t *testing.T) {
	w := newWorkspace(t)
	w.errNext = "AUTHENTICATION_ERROR"
	s := &Source{endpoint: w.srv.URL, now: func() time.Time { return watchStart }}
	err := s.Watch(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, triggerIssueCreated, map[string]any{"teams": []string{"ENG"}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testAPIKey)

	err = s.Watch(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	err = s.Watch(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, triggerIssueCreated, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}
