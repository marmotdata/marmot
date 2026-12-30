package clickup

import (
	"context"
	"strconv"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func watchFor(t *testing.T, f *fake, trigger string, params map[string]any, now *time.Time) (*taskWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	var spec pluginsdk.TriggerSpec
	for _, s := range TriggerSpecs() {
		if s.Name == trigger {
			spec = s
		}
	}
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	w, err := newTaskWatch(trigger, pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return *now })
	require.NoError(t, err)
	cfg, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	w.config = cfg
	w.c, err = f.source().newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)
	return w, &events
}

func TestTaskCreated(t *testing.T) {
	f := newFake(t)
	now := time.UnixMilli(f.clockMillis)
	w, events := watchFor(t, f, triggerTaskCreated, map[string]any{"lists": []any{"4001"}}, &now)
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "tasks from before the watch never fire")
	q := f.requests[len(f.requests)-1].Query
	assert.Equal(t, "updated", q["order_by"])
	assert.Equal(t, "true", q["include_closed"])
	assert.NotEmpty(t, q["date_updated_gt"])

	created := now.Add(30 * time.Second).UnixMilli()
	f.addTask("4001", "new77", "Disk alert E2E-TRAP-NAME", "to do", created, created)
	now = now.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, map[string]any{"list_id": "4001", "task_id": "new77", "status": "to do"}, ev.Facts)
	assert.Equal(t, "Disk alert E2E-TRAP-NAME", ev.Detail, "the task name travels only as detail")
	assert.Equal(t, "new77", ev.Target.Name)

	// An update to the same task inside the overlap does not fire again.
	f.tasks["new77"]["date_updated"] = "1767225720000"
	now = now.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	assert.Len(t, *events, 1)
}

func TestStatusChanged(t *testing.T) {
	f := newFake(t)
	now := time.UnixMilli(f.clockMillis)
	w, events := watchFor(t, f, triggerStatusChanged, map[string]any{"lists": []any{"4001"}, "to_statuses": []any{"Complete", "in progress"}}, &now)
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events)
	assert.Equal(t, "to do", w.statuses["abc123"], "the watch learns current statuses first")

	set := func(id, s string, at time.Time) {
		f.tasks[id]["status"] = map[string]any{"status": s}
		f.tasks[id]["date_updated"] = fmtMillis(at)
	}
	set("abc123", "in progress", now.Add(time.Minute))
	now = now.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1)
	assert.Equal(t, map[string]any{"list_id": "4001", "task_id": "abc123", "from_status": "to do", "to_status": "in progress"}, (*events)[0].Facts)

	// Seen again inside the overlap with no change: nothing fires.
	now = now.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	assert.Len(t, *events, 1)

	// A change to a status the watch does not ask for is skipped but remembered.
	set("abc123", "to do", now.Add(10*time.Second))
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	assert.Len(t, *events, 1)
	set("abc123", "complete", now.Add(10*time.Second))
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 2)
	assert.Equal(t, "to do", (*events)[1].Facts["from_status"])
}

func TestWatchRefusesBadParams(t *testing.T) {
	_, err := newTaskWatch(triggerTaskCreated, map[string]any{}, nil, time.Now)
	assert.Equal(t, "InvalidArgument", codeOf(err))
	err = (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, "nope", nil, nil)
	assert.Equal(t, "InvalidArgument", codeOf(err))
}

func TestWatchFailsOnUnknownList(t *testing.T) {
	f := newFake(t)
	f.fail["/list/4999/task"] = 404
	now := time.UnixMilli(f.clockMillis)
	w, _ := watchFor(t, f, triggerTaskCreated, map[string]any{"lists": []any{"4999"}}, &now)
	assert.Equal(t, "NotFound", codeOf(w.pollOnce(context.Background())))
}

func fmtMillis(t time.Time) string {
	return strconv.FormatInt(t.UnixMilli(), 10)
}
