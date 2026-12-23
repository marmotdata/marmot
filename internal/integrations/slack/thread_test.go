package slack

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

func asked(t *testing.T, r chattest.Request) url.Values {
	t.Helper()
	q, err := url.ParseQuery(r.Query)
	require.NoError(t, err)
	return q
}

func said(ts, user, text string) map[string]any {
	return map[string]any{"type": "message", "ts": ts, "user": user, "text": text}
}

func TestReadingAThread(t *testing.T) {
	api, _, c := fake(t)
	in := chat.Target{ChannelID: "C1", ThreadID: "1700000000.000100"}
	joined := said("1700000001.000100", "U3", "has joined")
	joined["subtype"] = "channel_join"
	shared := said("1700000002.000100", "U4", "from the other company")
	shared["user_team"], shared["user_profile"] = "T02", map[string]any{"display_name": "Sam", "real_name": "Samuel", "email": "sam@example.com"}
	alert := map[string]any{"type": "message", "subtype": "bot_message", "ts": "1700000003.000100", "bot_id": "B9", "username": "Alerts", "text": "", "attachments": []any{map[string]any{"title": "Orders are late", "text": "by <https://x.example|2 hours>"}}}
	own := said("1700000004.000100", "U0BOT", "An answer")
	own["bot_id"] = "B01"
	api.Next("/conversations.replies",
		ok(map[string]any{"messages": []any{said("1700000000.000100", "U1", "Is &lt;orders&gt; right, <@U2>?"), joined, shared}, "has_more": true, "response_metadata": map[string]any{"next_cursor": "more"}}),
		ok(map[string]any{"messages": []any{alert, own, said("1700000005.000100", "U1", "the mention itself")}}))
	got, err := c.Thread(context.Background(), creds(), in, "", "1700000005.000100")
	require.NoError(t, err)
	at := func(s int64) time.Time { return time.Unix(1700000000+s, 0).UTC() }
	who := func(team, user, name string) chat.Actor {
		return chat.Actor{Provider: "slack", WorkspaceID: team, UserID: user, Name: name}
	}
	assert.Equal(t, []chat.ThreadMessage{
		{ID: "1700000000.000100", Actor: who("T01", "U1", ""), At: at(0), Text: "Is <orders> right, @U2?"},
		{ID: "1700000002.000100", Actor: who("T02", "U4", "Sam"), At: at(2), Text: "from the other company"},
		{ID: "1700000003.000100", Actor: who("T01", "", "Alerts"), Bot: true, At: at(3), Text: "Orders are late\nby 2 hours (https://x.example)"},
		{ID: "1700000004.000100", Actor: who("T01", "U0BOT", ""), Bot: true, Own: true, At: at(4), Text: "An answer"},
	}, got)
	reqs := api.Requests("/conversations.replies")
	require.Len(t, reqs, 2)
	q := asked(t, reqs[0])
	assert.Equal(t, url.Values{"channel": {"C1"}, "ts": {"1700000000.000100"}, "limit": {"200"}, "latest": {"1700000005.000100"}}, q)
	assert.Equal(t, "more", asked(t, reqs[1]).Get("cursor"))

	// Slack may give the first message again whatever was asked for
	api.Next("/conversations.replies", ok(map[string]any{"messages": []any{said("1700000000.000100", "U1", "first"), said("1700000006.000100", "U1", "new")}}))
	got, err = c.Thread(context.Background(), creds(), in, "1700000005.000100", "1700000007.000100")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "new", got[0].Text)
	assert.Equal(t, "1700000005.000100", asked(t, api.Requests("/conversations.replies")[2]).Get("oldest"))
}

func TestAThreadThatCannotBeRead(t *testing.T) {
	api, _, c := fake(t)
	ctx, in := context.Background(), chat.Target{ChannelID: "C1", ThreadID: "1.1"}
	api.Next("/conversations.replies", refused("missing_scope"))
	_, err := c.Thread(ctx, creds(), in, "", "2.1")
	var lacks *chat.PermissionError
	require.ErrorAs(t, err, &lacks)
	assert.Contains(t, lacks.Fix, "channels:history and groups:history")

	api.Next("/conversations.replies", chattest.Reply{Status: 429, Header: map[string]string{"Retry-After": "30"}, Body: map[string]any{"ok": false, "error": "ratelimited"}})
	_, err = c.Thread(ctx, creds(), in, "", "2.1")
	after, limited := chat.RateLimited(err)
	assert.True(t, limited)
	assert.Equal(t, 30*time.Second, after)

	n := 0
	api.Handle("/conversations.replies", func(chattest.Request) chattest.Reply {
		n++
		return ok(map[string]any{"messages": []any{said(fmt.Sprintf("1.%d", n), "U1", "again")}, "response_metadata": map[string]any{"next_cursor": "more"}})
	})
	_, err = c.Thread(ctx, creds(), in, "", "2.1")
	require.ErrorIs(t, err, chat.ErrLongThread)
	assert.Equal(t, maxThreadPages, n)
}

func TestTheNameOfAPerson(t *testing.T) {
	api, _, c := fake(t)
	ctx := context.Background()
	person := func(display string) chattest.Reply {
		return ok(map[string]any{"user": map[string]any{"id": "U1", "profile": map[string]any{"display_name": display, "real_name": "Samuel Smith", "phone": "555", "status_text": "away"}}})
	}
	api.Next("/users.info", person("Sam"), person(""), refused("missing_scope"))
	for _, want := range []string{"Sam", "Samuel Smith"} {
		name, err := c.PersonName(ctx, creds(), "U1")
		require.NoError(t, err)
		assert.Equal(t, want, name)
	}
	assert.Equal(t, "U1", asked(t, api.Requests("/users.info")[0]).Get("user"))
	_, err := c.PersonName(ctx, creds(), "U1")
	var lacks *chat.PermissionError
	require.ErrorAs(t, err, &lacks)
	assert.Contains(t, lacks.Fix, "users:read")
}

// What came with a message is not its writer's own words, and Slackbot is no person.
func TestWhatIsNotAPersonsOwnWords(t *testing.T) {
	shared := said("1700000001.000100", "U1", "")
	shared["attachments"] = []any{map[string]any{"is_share": true, "text": "what a bot said"}}
	both := said("1700000002.000100", "U1", "look at this")
	both["attachments"] = []any{map[string]any{"is_share": true, "text": "what a bot said"}}
	file, me := said("1700000003.000100", "U1", "the report"), said("1700000004.000100", "U1", "is late")
	file["files"], me["subtype"] = []any{map[string]any{"id": "F1"}}, "me_message"
	api, _, c := fake(t)
	api.Next("/conversations.replies", ok(map[string]any{"messages": []any{said("1700000000.000100", "USLACKBOT", "a reminder"), shared, both, file, me}}))
	got, err := c.Thread(context.Background(), creds(), chat.Target{ChannelID: "C1", ThreadID: "1700000000.000100"}, "", "1700000005.000100")
	require.NoError(t, err)
	require.Len(t, got, 5)
	assert.True(t, got[3].Passed)
	assert.True(t, got[4].Passed)
	assert.True(t, got[0].Bot)
	assert.True(t, got[1].Passed)
	assert.Equal(t, "what a bot said", got[1].Text)
	assert.False(t, got[2].Bot || got[2].Passed)
	assert.Equal(t, "look at this", got[2].Text)
}
