package trello

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func act(id, typ string, at time.Time, data map[string]any) map[string]any {
	return map[string]any{"id": id, "type": typ, "date": at.Format("2006-01-02T15:04:05.000Z"), "data": data,
		"memberCreator": map[string]any{"fullName": "Ada Lovelace", "username": "ada"}}
}

func ref24(prefix string, n int) string {
	return fmt.Sprintf("%s%0*d", prefix, 24-len(prefix), n)
}

func watchFor(t *testing.T, f *fake, trigger string, params map[string]any, now *time.Time) (*actionWatch, *[]pluginsdk.TriggerEvent) {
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
	w, err := newActionWatch(trigger, pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return *now })
	require.NoError(t, err)
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w.c, err = f.source().newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)
	return w, &events
}

func TestCardCreated(t *testing.T) {
	f := newFake(t)
	now := testNow
	w, events := watchFor(t, f, triggerCardCreated, map[string]any{"boards": []any{bInc}}, &now)
	ctx := context.Background()
	f.actions[bInc] = []map[string]any{act(ref24("aa", 0), "createCard", testNow.Add(-time.Minute), map[string]any{"card": map[string]any{"id": cardTwo, "name": "Before"}})}
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "actions from before the watch never fire")

	now = testNow.Add(2 * time.Minute)
	f.actions[bInc] = append([]map[string]any{
		act(ref24("aa", 2), "createCard", testNow.Add(90*time.Second), map[string]any{"card": map[string]any{"id": cardTwo, "name": "Second"}, "list": map[string]any{"id": lOpen, "name": "Open"}}),
		act(ref24("aa", 3), "updateCard", testNow.Add(60*time.Second), map[string]any{"card": map[string]any{"id": cardOne}, "listBefore": map[string]any{"id": lOpen}, "listAfter": map[string]any{"id": lDone}}),
		act(ref24("aa", 1), "createCard", testNow.Add(30*time.Second), map[string]any{"card": map[string]any{"id": cardOne, "name": "First\ncard", "desc": "secret desc"}, "list": map[string]any{"id": lTriage, "name": "Triage"}}),
	}, f.actions[bInc]...)
	require.NoError(t, w.pollOnce(ctx))
	now = testNow.Add(4 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 2, "each action fires once however many polls see it")
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindCard, Namespace: bInc, Name: cardOne}, ev.Target)
	assert.Equal(t, map[string]any{"board_id": bInc, "card_id": cardOne, "list_id": lTriage}, ev.Facts)
	assert.Equal(t, "First card", ev.Detail)
	assert.Equal(t, testNow.Add(30*time.Second), ev.ObservedAt)
	assert.Equal(t, cardTwo, (*events)[1].Target.Name)
	assert.NotEqual(t, ev.Fingerprint, (*events)[1].Fingerprint)

	q := f.last("GET", "/boards/"+bInc+"/actions").Query
	assert.Equal(t, testNow.Add(2*time.Minute).Add(-overlap).Format("2006-01-02T15:04:05Z"), q.Get("since"), "each poll reaches back before the last one")
	assert.Equal(t, actionFilter, q.Get("filter"))
	assert.Equal(t, "false", q.Get("memberCreator"))
	raw, _ := json.Marshal(*events)
	assert.NotContains(t, string(raw), "secret desc")
	assert.NotContains(t, string(raw), "ada")
}

func TestCardMoved(t *testing.T) {
	f := newFake(t)
	now := testNow
	w, events := watchFor(t, f, triggerCardMoved, map[string]any{"boards": []any{bInc}, "to_lists": []any{lDone}}, &now)
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))
	f.actions[bInc] = []map[string]any{
		act(ref24("bb", 3), "updateCard", testNow.Add(50*time.Second), map[string]any{"card": map[string]any{"id": cardOne, "name": "Orders"}, "listBefore": map[string]any{"id": lDone}, "listAfter": map[string]any{"id": lOpen}}),
		act(ref24("bb", 2), "updateCard", testNow.Add(40*time.Second), map[string]any{"card": map[string]any{"id": cardOne}, "old": map[string]any{"name": "x"}}),
		act(ref24("bb", 1), "updateCard", testNow.Add(30*time.Second), map[string]any{"card": map[string]any{"id": cardOne, "name": "Orders load failed"}, "listBefore": map[string]any{"id": lOpen, "name": "Open"}, "listAfter": map[string]any{"id": lDone, "name": "Resolved"}}),
		act(ref24("bb", 0), "createCard", testNow.Add(20*time.Second), map[string]any{"card": map[string]any{"id": cardTwo}}),
	}
	now = testNow.Add(time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1, "only moves to a watched list fire")
	ev := (*events)[0]
	assert.Equal(t, map[string]any{"board_id": bInc, "card_id": cardOne, "from_list_id": lOpen, "to_list_id": lDone}, ev.Facts)
	assert.Equal(t, "Orders load failed", ev.Detail)
}

func TestWatchFailsOnFirstPoll(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), f.config(nil), triggerCardCreated, map[string]any{"boards": []string{"6a00000000000000000000ff"}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Equal(t, "NotFound", codeOf(err))
	err = f.source().Watch(context.Background(), f.config(nil), "nope", nil, nil)
	assert.Equal(t, "InvalidArgument", codeOf(err))
	_, err = newActionWatch(triggerCardCreated, map[string]any{}, nil, time.Now)
	assert.Equal(t, "InvalidArgument", codeOf(err))
}
