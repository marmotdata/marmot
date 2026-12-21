package monday

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

// logTime writes a time the way the activity log does: 100-nanosecond units since the epoch, 17 digits.
func logTime(t time.Time) string {
	return strconv.FormatInt(t.UnixNano()/100, 10)
}

func entry(id, event string, at time.Time, data map[string]any) map[string]any {
	raw, _ := json.Marshal(data)
	return map[string]any{"id": id, "event": event, "entity": "pulse", "data": string(raw), "created_at": logTime(at), "user_id": "7002", "account_id": "1"}
}

func statusData(item, name, from, to string) map[string]any {
	return map[string]any{
		"board_id": 2001, "group_id": "topics", "pulse_id": item, "pulse_name": name, "column_id": "status", "column_type": "color", "column_title": "Status",
		"value":          map[string]any{"label": map[string]any{"index": 1, "text": to, "style": map[string]any{"color": "#00c875"}}, "post_id": nil},
		"previous_value": map[string]any{"label": map[string]any{"index": 0, "text": from}},
	}
}

func watchFor(t *testing.T, f *fake, trigger string, params map[string]any, now *time.Time) (*activityWatch, *[]pluginsdk.TriggerEvent) {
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
	w, err := newActivityWatch(trigger, pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return *now })
	require.NoError(t, err)
	cfg, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	w.c, err = f.source().newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)
	return w, &events
}

func TestItemCreated(t *testing.T) {
	f := newFake(t)
	now := testNow
	w, events := watchFor(t, f, triggerItemCreated, map[string]any{"boards": []any{"2001"}}, &now)
	ctx := context.Background()
	f.activity["2001"] = []map[string]any{entry("a0", eventCreateItem, testNow.Add(-time.Minute), map[string]any{"pulse_id": 5001, "pulse_name": "Before the watch"})}
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "entries from before the watch never fire")

	now = testNow.Add(2 * time.Minute)
	f.activity["2001"] = append([]map[string]any{
		entry("a2", eventCreateItem, testNow.Add(90*time.Second), map[string]any{"board_id": 2001, "group_id": "topics", "pulse_id": 5011, "pulse_name": "Second"}),
		entry("a1", eventCreateItem, testNow.Add(30*time.Second), map[string]any{"board_id": 2001, "group_id": "topics", "pulse_id": "5010", "pulse_name": "First\nitem"}),
		entry("s1", eventColumnValue, testNow.Add(40*time.Second), statusData("5001", "Orders", "Working on it", "Done")),
	}, f.activity["2001"]...)
	require.NoError(t, w.pollOnce(ctx))
	now = testNow.Add(4 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 2, "each entry fires once however many polls see it")
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindItem, Namespace: "2001", Name: "5010"}, ev.Target)
	assert.Equal(t, map[string]any{"board_id": "2001", "item_id": "5010", "group_id": "topics"}, ev.Facts)
	assert.Equal(t, "First item", ev.Detail)
	assert.Equal(t, testNow.Add(30*time.Second), ev.ObservedAt)
	assert.Equal(t, "5011", (*events)[1].Target.Name)
	assert.NotEqual(t, ev.Fingerprint, (*events)[1].Fingerprint)

	q := f.last("MarmotActivity")
	assert.Equal(t, testNow.Add(2*time.Minute).Add(-overlap).Format(time.RFC3339), q.Vars["from"], "each poll reaches back before the last one")
	assert.NotContains(t, q.Query, "column_values")
}

func TestStatusChanged(t *testing.T) {
	f := newFake(t)
	now := testNow
	w, events := watchFor(t, f, triggerStatusChanged, map[string]any{"boards": []any{"2001"}, "to_labels": []any{"Done", "Stuck"}}, &now)
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))
	f.activity["2001"] = []map[string]any{
		entry("s3", eventColumnValue, testNow.Add(50*time.Second), statusData("5001", "Orders", "Done", "Working on it")),
		entry("s2", eventColumnValue, testNow.Add(40*time.Second), map[string]any{"pulse_id": 5001, "column_id": "text", "column_type": "text", "value": map[string]any{"value": "secret text"}}),
		entry("s1", eventColumnValue, testNow.Add(30*time.Second), statusData("5001", "Orders load failed", "Working on it", "Done")),
		entry("c1", eventCreateItem, testNow.Add(20*time.Second), map[string]any{"pulse_id": 5011}),
	}
	now = testNow.Add(time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1, "only status changes to a watched label fire")
	ev := (*events)[0]
	assert.Equal(t, map[string]any{"board_id": "2001", "item_id": "5001", "group_id": "topics", "column_id": "status", "from_label": "Working on it", "to_label": "Done"}, ev.Facts)
	assert.Equal(t, "Orders load failed", ev.Detail)
	raw, _ := json.Marshal(*events)
	assert.NotContains(t, string(raw), "secret text", "other column values never leave the plugin")
}

func TestWatchFailsOnFirstPoll(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, triggerItemCreated, map[string]any{"boards": []string{"2999"}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Equal(t, "NotFound", codeOf(err))
	err = f.source().Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, "nope", nil, nil)
	assert.Equal(t, "InvalidArgument", codeOf(err))
	_, err = newActivityWatch(triggerItemCreated, map[string]any{}, nil, time.Now)
	assert.Equal(t, "InvalidArgument", codeOf(err))
}

func TestEntryTime(t *testing.T) {
	at, ok := entryTime("17661312000000000")
	require.True(t, ok)
	assert.Equal(t, time.Date(2025, 12, 19, 8, 0, 0, 0, time.UTC), at)
	_, ok = entryTime("not a time")
	assert.False(t, ok)
}
