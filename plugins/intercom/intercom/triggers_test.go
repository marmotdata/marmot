package intercom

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

func TestTriggerSpecsAreValid(t *testing.T) {
	assert.NotEmpty(t, pluginsdk.TriggersDigest(TriggerSpecs()))
}

func watchOnce(t *testing.T, f *fakeIntercom, now time.Time, params map[string]any) (*conversationWatch, []pluginsdk.TriggerEvent) {
	t.Helper()
	var events []pluginsdk.TriggerEvent
	w, err := newConversationWatch(params, func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	}, func() time.Time { return now })
	require.NoError(t, err)
	w.c, err = f.source().newAPIClient(context.Background(), &Config{Token: fakeToken}, "test")
	require.NoError(t, err)
	require.NoError(t, w.pollOnce(context.Background()))
	return w, events
}

func TestWatchReportsPriorityAndTagged(t *testing.T) {
	f := newFake(t)
	start := time.Unix(1764999000, 0)
	priority := conversationJSON("6001", "7", "priority", 1765000000, "Down for everyone", nil)
	tagged := conversationJSON("6002", "7", "not_priority", 1765000010, "VIP question", []string{"VIP"})
	plain := conversationJSON("6003", "7", "not_priority", 1765000020, "Plain", nil)
	otherTeam := conversationJSON("6004", "8", "priority", 1765000030, "Other team", nil)
	old := conversationJSON("6005", "7", "priority", 1764990000, "Before the watch", nil)
	f.search = [][]map[string]any{{priority, tagged}, {plain, otherTeam, old}}

	w, events := watchOnce(t, f, start, map[string]any{"teams": []string{"7"}, "tags": []string{"vip"}})
	require.Len(t, events, 2)
	assert.Equal(t, "priority", events[0].Facts["condition"])
	assert.Equal(t, "6001", events[0].Target.Name)
	assert.Equal(t, "7", events[0].Target.Namespace)
	assert.Equal(t, "Down for everyone", events[0].Detail)
	assert.Equal(t, "tagged", events[1].Facts["condition"])
	assert.Equal(t, "VIP", events[1].Facts["tag"])
	for _, ev := range events {
		for _, v := range ev.Facts {
			if text, ok := v.(string); ok {
				assert.NotContains(t, text, "Grace", "the customer is never named")
			}
		}
	}

	// The search asked for the watched teams, conversations created after the watch started, over both pages.
	var searches []call
	for _, c := range f.recorded() {
		if c.Path == "/conversations/search" {
			searches = append(searches, c)
		}
	}
	require.Len(t, searches, 2)
	q := searches[0].Body["query"].(map[string]any)
	assert.Equal(t, "AND", q["operator"])
	assert.Contains(t, q["value"], map[string]any{"field": "team_assignee_id", "operator": "IN", "value": []any{"7"}})
	assert.Contains(t, q["value"], map[string]any{"field": "created_at", "operator": ">", "value": float64(start.Unix() - 1)})

	// A second poll fires nothing new.
	var again []pluginsdk.TriggerEvent
	w.emit = func(ev pluginsdk.TriggerEvent) error { again = append(again, ev); return nil }
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, again)
}

func TestWatchParams(t *testing.T) {
	_, err := newConversationWatch(map[string]any{}, nil, time.Now)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = newConversationWatch(map[string]any{"teams": []string{"7"}, "conditions": []string{"tagged"}}, nil, time.Now)
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "tagged alone needs tags")
	w, err := newConversationWatch(map[string]any{"teams": []string{"7"}}, nil, time.Now)
	require.NoError(t, err)
	assert.Equal(t, []string{"priority"}, w.conditions, "without tags only priority is watched")
	assert.Equal(t, 60*time.Second, w.poll)
}

func TestWatchFailsFirstPollOnDeniedAccess(t *testing.T) {
	f := newFake(t)
	f.fail["/conversations/search"] = 403
	err := f.source().Watch(context.Background(), baseConfig(), triggerConversation, map[string]any{"teams": []string{"7"}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
}

func TestWatchUnknownTrigger(t *testing.T) {
	err := (&Source{}).Watch(context.Background(), baseConfig(), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}
