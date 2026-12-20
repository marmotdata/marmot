package asana

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var testNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// watchFor makes a watch over the fake, checking every event it emits as Serve would.
func watchFor(t *testing.T, f *fake, params map[string]any) (*projectWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	spec := TriggerSpecs()[0]
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		ev.Trigger = spec.Name
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	w, err := newProjectWatch(pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return testNow })
	require.NoError(t, err)
	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	w.c, err = (&Source{baseURL: f.srv.URL}).newAPIClient(context.Background(), config, "test")
	require.NoError(t, err)
	return w, &events
}

func taskEvent(action, created string, extra map[string]any) map[string]any {
	ev := map[string]any{"action": action, "created_at": created, "type": "task", "resource": ref("9001", "task", "Move the orders table"), "user": ref("1101", "user", "Grace Hopper")}
	for k, v := range extra {
		ev[k] = v
	}
	return ev
}

func TestTaggedAndAssignedFromEvents(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, map[string]any{"projects": []any{"3001"}, "conditions": []any{"task_tagged", "task_assigned"}, "tags": []any{"Blocked"}})

	// The first poll only takes a sync token: nothing from before the watch fires.
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events)
	assert.Equal(t, "sync-3001-1", w.state["3001"].sync)

	f.events["3001"] = []map[string]any{
		{"data": []any{
			taskEvent("added", "2026-12-20T10:01:00.000Z", map[string]any{"parent": ref("9501", "tag", "blocked")}),
			taskEvent("added", "2026-12-20T10:01:30.000Z", map[string]any{"parent": ref("9502", "tag", "nice-to-have")}),
			taskEvent("added", "2026-12-20T10:01:40.000Z", map[string]any{"parent": ref("4002", "section", "Done")}),
		}, "has_more": true},
		{"data": []any{
			taskEvent("changed", "2026-12-20T10:02:00.000Z", map[string]any{"change": map[string]any{"field": "assignee", "action": "changed", "new_value": ref("1100", "user", "Ada Lovelace")}}),
			taskEvent("changed", "2026-12-20T10:02:30.000Z", map[string]any{"change": map[string]any{"field": "assignee", "action": "changed", "new_value": nil}}),
			map[string]any{"action": "changed", "created_at": "2026-12-20T10:03:00.000Z", "resource": ref("3001", "project", "Warehouse migration"), "change": map[string]any{"field": "name", "action": "changed"}},
		}, "has_more": false},
	}
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 2, "an untracked tag, a section move, an unassignment and a project rename do not fire")
	tagged, assigned := (*events)[0], (*events)[1]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindTask, Namespace: "3001", Name: "9001"}, tagged.Target)
	assert.Equal(t, map[string]any{"condition": "task_tagged", "project_id": "3001", "task_id": "9001", "tag": "blocked"}, tagged.Facts)
	assert.Equal(t, "Move the orders table", tagged.Detail)
	assert.Equal(t, time.Date(2026, 12, 20, 10, 1, 0, 0, time.UTC), tagged.ObservedAt)
	assert.Equal(t, map[string]any{"condition": "task_assigned", "project_id": "3001", "task_id": "9001", "assignee": "Ada Lovelace"}, assigned.Facts)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerProjectActivity, "task_assigned", "9001", "1100", "2026-12-20T10:02:00.000Z"), assigned.Fingerprint)
	assert.Equal(t, "sync-3001-3", w.state["3001"].sync, "the token from the last page is kept")

	reqs := f.reqs("GET", "/events")
	require.Len(t, reqs, 3)
	assert.Contains(t, reqs[1].Query, "sync=sync-3001-1")
	assert.Contains(t, reqs[1].Query, "resource=3001")

	// An expired token is replaced without firing for the gap.
	w.state["3001"].sync = "expired"
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, *events, 2)
	assert.Equal(t, "sync-3001-4", w.state["3001"].sync)
	assert.Empty(t, f.reqs("GET", "/projects/3001"), "no status condition, no status reads")
}

func TestTagsAddedAsChange(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, map[string]any{"projects": []any{"3001"}, "conditions": []any{"task_tagged"}})
	require.NoError(t, w.pollOnce(context.Background()))
	f.events["3001"] = []map[string]any{{"data": []any{
		taskEvent("changed", "2026-12-20T10:01:00.000Z", map[string]any{"change": map[string]any{"field": "tags", "action": "added", "added_value": ref("9502", "tag", "nice-to-have")}}),
		taskEvent("changed", "2026-12-20T10:02:00.000Z", map[string]any{"change": map[string]any{"field": "assignee", "action": "changed", "new_value": ref("1100", "user", "Ada Lovelace")}}),
	}, "has_more": false}}
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1, "assignment is not a watched condition here")
	assert.Equal(t, "nice-to-have", (*events)[0].Facts["tag"])
}

func TestStatusTurnsAtRiskThenOffTrack(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, map[string]any{"projects": []any{"3001", "3002"}, "conditions": []any{"status_at_risk", "status_off_track"}})

	// Baseline: on track, and no status at all on 3002.
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events)
	assert.Empty(t, f.reqs("GET", "/events"), "no task condition, no events read")

	// The same status read again does not re-read the update.
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, f.reqs("GET", "/status_updates/7001"), 1)

	f.statusUpdates["7002"] = map[string]any{"gid": "7002", "resource_type": "status_update", "title": "Cluster delayed", "status_type": "at_risk", "created_at": "2026-12-20T10:05:00.000Z"}
	f.projects["3001"]["current_status_update"] = map[string]any{"gid": "7002", "resource_type": "status_update", "title": "Cluster delayed"}
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindProject, Name: "3001"}, ev.Target)
	assert.Equal(t, map[string]any{"condition": "status_at_risk", "project_id": "3001", "status_type": "at_risk", "previous_status_type": "on_track"}, ev.Facts)
	assert.Equal(t, "Warehouse migration: Cluster delayed", ev.Detail)

	// A new update that stays at risk does not fire; turning off track does.
	f.statusUpdates["7003"] = map[string]any{"gid": "7003", "title": "Still delayed", "status_type": "at_risk", "created_at": "2026-12-20T10:06:00.000Z"}
	f.projects["3001"]["current_status_update"] = map[string]any{"gid": "7003", "resource_type": "status_update"}
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, *events, 1)
	f.statusUpdates["7004"] = map[string]any{"gid": "7004", "title": "Blocked", "status_type": "off_track", "created_at": "2026-12-20T10:07:00.000Z"}
	f.projects["3001"]["current_status_update"] = map[string]any{"gid": "7004", "resource_type": "status_update"}
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 2)
	assert.Equal(t, "status_off_track", (*events)[1].Facts["condition"])

	// A first status that is already off track fires too, since none was set at the baseline.
	f.statusUpdates["7005"] = map[string]any{"gid": "7005", "title": "Late", "status_type": "off_track", "created_at": "2026-12-20T10:08:00.000Z"}
	f.projects["3002"]["current_status_update"] = map[string]any{"gid": "7005", "resource_type": "status_update"}
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 3)
	assert.NotContains(t, (*events)[2].Facts, "previous_status_type")
}

func TestWatchRefusals(t *testing.T) {
	s := &Source{}
	err := s.Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	err = s.Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, triggerProjectActivity, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// A token Asana refuses fails the first poll, before any event.
	f := newFake(t)
	s = &Source{baseURL: f.srv.URL}
	err = s.Watch(context.Background(), pluginsdk.RawConfig{"token": "wrong"}, triggerProjectActivity, map[string]any{"projects": []string{"3001"}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.ErrorContains(t, err, "401")
}
