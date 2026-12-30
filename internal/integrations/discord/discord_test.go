package discord

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chat/stream"
)

func TestSendPostsAReplyThatNotifiesNobody(t *testing.T) {
	w := newWorld(t)
	ref, err := w.c.Send(context.Background(), creds(), chat.Target{ChannelID: "111", ReplyTo: "7000"}, chat.Outgoing{Text: "hello"})
	require.NoError(t, err)
	assert.Equal(t, chat.Ref{ChannelID: "111", MessageID: "7001"}, ref)
	r := w.api.Requests("/channels/111/messages")
	require.Len(t, r, 1)
	assert.Equal(t, http.MethodPost, r[0].Method)
	assert.Equal(t, "Bot "+fakeToken, r[0].Header.Get("Authorization"))
	b := body(t, r[0])
	assert.Equal(t, "hello", b.Content)
	assert.Equal(t, &messageReference{MessageID: "7000"}, b.Reference)
	assert.Contains(t, string(r[0].Body), `"allowed_mentions":{"parse":[],"replied_user":false}`)
	assert.True(t, b.EnforceNonce)
	assert.LessOrEqual(t, len(b.Nonce), 25)
}

func TestAMessageInAThreadIsFoundAgain(t *testing.T) {
	w := newWorld(t)
	w.api.Handle("/channels/444/messages/7001", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{}} })
	ref, err := w.c.Send(context.Background(), creds(), chat.Target{ChannelID: "111", ThreadID: "444", ReplyTo: "444:7000"}, chat.Outgoing{Text: "hello"})
	require.NoError(t, err)
	assert.Equal(t, chat.Ref{ChannelID: "111", MessageID: "444:7001"}, ref, "the channel is the one the thread is in, which is what a team is connected to")
	assert.Equal(t, "7000", body(t, w.api.Requests("/channels/444/messages")[0]).Reference.MessageID)
	require.NoError(t, w.c.Edit(context.Background(), creds(), ref, chat.Outgoing{Text: "more"}))
	require.NoError(t, w.c.Delete(context.Background(), creds(), ref))
	r := w.api.Requests("/channels/444/messages/7001")
	require.Len(t, r, 2)
	assert.Equal(t, []string{http.MethodPatch, http.MethodDelete}, []string{r[0].Method, r[1].Method})
}

func TestEditReplacesEverythingTheMessageShowed(t *testing.T) {
	w := newWorld(t)
	w.api.Handle("/messages/7001", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{}} })
	require.NoError(t, w.c.Edit(context.Background(), creds(), chat.Ref{ChannelID: "111", MessageID: "7001"}, chat.Outgoing{Text: "decided"}))
	raw := string(w.api.Requests("/messages/7001")[0].Body)
	assert.Contains(t, raw, `"embeds":[]`)
	assert.Contains(t, raw, `"components":[]`)
}

func TestAMessageForOnePersonNeverGoesToTheChannel(t *testing.T) {
	w := newWorld(t)
	ref, err := w.c.Send(context.Background(), creds(), chat.Target{ChannelID: "111", ThreadID: "444", ReplyTo: "7000"}, chat.Outgoing{Text: "for you", OnlyTo: "42"})
	require.NoError(t, err)
	assert.Equal(t, chat.Ref{ChannelID: "333", MessageID: "7001"}, ref)
	assert.Empty(t, w.api.Requests("/channels/111/messages"))
	assert.Empty(t, w.api.Requests("/channels/444/messages"))
	assert.Nil(t, body(t, w.api.Requests("/channels/333/messages")[0]).Reference)

	w.api.Next("/users/@me/channels", refused(http.StatusForbidden, codeNoDirect, "Cannot send messages to this user"))
	_, err = w.c.Send(context.Background(), creds(), chat.Target{ChannelID: "111"}, chat.Outgoing{Text: "for you", OnlyTo: "42"})
	require.ErrorContains(t, err, "does not take direct messages")
	assert.Empty(t, w.api.Requests("/channels/111/messages"))
}

func TestRateLimitsAreHandedBackWithWhatDiscordAsksFor(t *testing.T) {
	w := newWorld(t)
	w.api.Next("/messages", chattest.TooMany(1500*time.Millisecond))
	_, err := w.c.Send(context.Background(), creds(), chat.Target{ChannelID: "111"}, chat.Outgoing{Text: "x"})
	after, limited := chat.RateLimited(err)
	require.True(t, limited)
	assert.Equal(t, 1500*time.Millisecond, after)
	assert.Len(t, w.api.Requests("/messages"), 1, "waiting is the caller's")
}

func TestASendWithNoAnswerIsAskedAgainWithTheSameNonce(t *testing.T) {
	w := newWorld(t)
	w.api.Next("/messages", chattest.Reply{Drop: true}, refused(http.StatusBadGateway, 0, ""), chattest.Reply{Body: map[string]any{"id": "7001"}})
	_, err := w.c.Send(context.Background(), creds(), chat.Target{ChannelID: "111"}, chat.Outgoing{Text: "x"})
	require.Error(t, err, "it is asked again once and no more")
	r := w.api.Requests("/messages")
	require.Len(t, r, 2)
	assert.Equal(t, body(t, r[0]).Nonce, body(t, r[1]).Nonce)
}

func TestRefusalsSayWhatTheyMeanAndKeepTheToken(t *testing.T) {
	w := newWorld(t)
	ref := chat.Ref{ChannelID: "111", MessageID: "7001"}
	for _, tc := range []struct {
		name  string
		reply chattest.Reply
		is    error
		says  string
	}{
		{"token", refused(http.StatusUnauthorized, 0, "401: Unauthorized"), chat.ErrFatal, "401"},
		{"message gone", refused(http.StatusNotFound, codeUnknownMessage, "Unknown Message"), chat.ErrGone, "Unknown Message"},
		{"channel gone", refused(http.StatusNotFound, codeUnknownChannel, "Unknown Channel"), chat.ErrGone, "Unknown Channel"},
		{"permission", refused(http.StatusForbidden, codeNoPermission, "Missing Permissions"), nil, "permission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w.api.Next("/messages/7001", tc.reply)
			err := w.c.Edit(context.Background(), creds(), ref, chat.Outgoing{Text: "x"})
			require.ErrorContains(t, err, tc.says)
			var api *chat.APIError
			require.ErrorAs(t, err, &api)
			for _, target := range []error{chat.ErrFatal, chat.ErrGone} {
				assert.Equal(t, target == tc.is, errors.Is(err, target))
			}
			assert.NotContains(t, err.Error(), fakeToken)
		})
	}
	w.api.Next("/messages/7001", refused(http.StatusNotFound, codeUnknownMessage, "Unknown Message"))
	assert.NoError(t, w.c.Delete(context.Background(), creds(), ref), "a message that is gone is deleted")
}

func TestIDsFromElsewhereNeverReachTheAddress(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	_, err := w.c.Send(ctx, creds(), chat.Target{ChannelID: "111/../222"}, chat.Outgoing{Text: "x"})
	require.Error(t, err)
	require.Error(t, w.c.Edit(ctx, creds(), chat.Ref{ChannelID: "111", MessageID: "a:b"}, chat.Outgoing{Text: "x"}))
	require.Error(t, w.c.Delete(ctx, creds(), chat.Ref{ChannelID: "111"}))
	_, err = w.c.DirectChannel(ctx, creds(), "@me")
	require.Error(t, err)
	assert.Empty(t, w.api.Requests(""))
}

func TestAnAddressDiscordDoesNotTakeIsWrittenOut(t *testing.T) {
	w := newWorld(t)
	w.api.Next("/messages", chattest.Reply{Status: http.StatusBadRequest, Body: map[string]any{"code": codeInvalidForm, "message": "Invalid Form Body",
		"errors": map[string]any{"components": map[string]any{"0": map[string]any{"components": map[string]any{"0": map[string]any{"url": map[string]any{"_errors": []any{map[string]any{"code": "X", "message": "Not a well formed URL."}}}}}}}}}})
	out := chat.Outgoing{Card: &chat.Card{Title: "Restart", URL: "http://localhost:8080/actions/1"}, Buttons: []chat.Button{{ID: "deny1", Label: "Deny"}}}
	_, err := w.c.Send(context.Background(), creds(), chat.Target{ChannelID: "111"}, out)
	require.NoError(t, err)
	r := w.api.Requests("/messages")
	require.Len(t, r, 2)
	b := body(t, r[1])
	assert.Equal(t, "Open in Marmot: `http://localhost:8080/actions/1`", b.Content)
	assert.Equal(t, []component{{Type: typeRow, Components: []component{{Type: typeButton, Style: styleSecondary, Label: "Deny", CustomID: "m:deny1"}}}}, b.Components)
	assert.Equal(t, "Restart", b.Embeds[0].Title)
	assert.NotEmpty(t, out.Card.URL, "the caller's card is left as it was")
}

func TestAnAnswerIsStreamedAsEdits(t *testing.T) {
	w := newWorld(t)
	w.api.Handle("/messages/7001", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{}} })
	w.api.Next("/messages/7001", chattest.TooMany(10*time.Millisecond))
	s, err := stream.Start(context.Background(), stream.Config{Platform: w.c, Creds: creds(), To: chat.Target{ChannelID: "111"}})
	require.NoError(t, err)
	s.Text("Orders has **12")
	w.api.WaitRequests(t, "/messages/7001", 1)
	s.Text(" columns**.")
	require.NoError(t, s.Finish(context.Background()))
	edits := w.api.Requests("/messages/7001")
	assert.Equal(t, "Orders has", strings.TrimSpace(body(t, edits[0]).Content), "a format that is not closed yet is held back")
	assert.Equal(t, "Orders has **12 columns**.", body(t, edits[len(edits)-1]).Content)
	assert.Len(t, w.api.Requests("/channels/111/messages"), 1, "one message, edited")
}

func TestVerify(t *testing.T) {
	const all = "274877991936" // the sum of the five permissions in the invite
	app := map[string]any{"id": "600", "bot_public": false, "bot_require_code_grant": false}
	one := []any{map[string]any{"id": server, "name": "Acme", "permissions": all}}
	for _, tc := range []struct {
		name      string
		app       map[string]any
		guilds    []any
		workspace string
		in        string
		missing   []string
	}{
		{name: "ready", app: app, guilds: one, in: server},
		{name: "named server", app: app, guilds: append([]any{map[string]any{"id": "901", "name": "Other", "permissions": "0"}}, one...), workspace: server, in: server},
		{name: "administrator", app: app, guilds: []any{map[string]any{"id": server, "name": "Acme", "permissions": "8"}}, in: server},
		{name: "no server", app: app, guilds: []any{}, missing: []string{"Add the bot to your server"}},
		{name: "left the server", app: app, guilds: []any{}, workspace: server, missing: []string{"no longer in this server"}},
		{name: "two servers", app: app, guilds: append([]any{map[string]any{"id": "901"}}, one...), missing: []string{"2 servers"}},
		{name: "permissions", app: app, guilds: []any{map[string]any{"id": server, "name": "Acme", "permissions": "3072"}}, in: server, missing: []string{"in Acme these permissions: Send Messages in Threads, Embed Links, Read Message History."}},
		{name: "application settings", app: map[string]any{"id": "600", "bot_require_code_grant": true, "interactions_endpoint_url": "https://elsewhere.test"}, guilds: one, in: server, missing: []string{"Code Grant", "Interactions Endpoint URL"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.api.Handle("/applications/@me", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: tc.app} })
			w.api.Handle("/users/@me", func(chattest.Request) chattest.Reply {
				return chattest.Reply{Body: map[string]any{"id": botID, "username": "marmot"}}
			})
			w.api.Handle("/users/@me/guilds", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: tc.guilds} })
			cr := creds()
			cr.WorkspaceID = tc.workspace
			bot, err := w.c.Verify(context.Background(), cr)
			require.NoError(t, err)
			assert.Equal(t, botID, bot.UserID)
			assert.Equal(t, tc.in, bot.WorkspaceID)
			assert.Equal(t, "https://discord.com/oauth2/authorize?client_id=600&permissions="+all+"&scope=bot+applications.commands", bot.URL)
			require.Len(t, bot.Missing, len(tc.missing))
			for i, m := range tc.missing {
				assert.Contains(t, bot.Missing[i], m)
			}
		})
	}
}

func TestChannelsAreThoseTheBotCanPostTo(t *testing.T) {
	w := newWorld(t)
	const view, send = "1024", "2048"
	ow := func(id string, kind int, allow, deny string) map[string]any {
		return map[string]any{"id": id, "type": kind, "allow": allow, "deny": deny}
	}
	w.api.Handle("/users/@me", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{"id": botID}} })
	w.api.Handle("/guilds/900/roles", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: []any{map[string]any{"id": server, "permissions": "3072"}, map[string]any{"id": botRole, "permissions": "0"}, map[string]any{"id": "777", "permissions": "8"}}}
	})
	w.api.Handle("/guilds/900/members/500", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"roles": []string{botRole}}}
	})
	w.api.Handle("/guilds/900/channels", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: []any{
			map[string]any{"id": "1", "name": "ops", "type": 0},
			map[string]any{"id": "2", "name": "voice", "type": 2},
			map[string]any{"id": "3", "name": "news", "type": 5},
			map[string]any{"id": "4", "name": "private", "type": 0, "permission_overwrites": []any{ow(server, 0, "0", view)}},
			map[string]any{"id": "5", "name": "let in by role", "type": 0, "permission_overwrites": []any{ow(botRole, 0, view, "0"), ow(server, 0, "0", view)}},
			map[string]any{"id": "6", "name": "read only", "type": 0, "permission_overwrites": []any{ow(botRole, 0, send, "0"), ow(botID, 1, "0", send)}},
			map[string]any{"id": "7", "name": "another role", "type": 0, "permission_overwrites": []any{ow("777", 0, "0", view)}},
		}}
	})
	got, err := w.c.Channels(context.Background(), creds())
	require.NoError(t, err)
	assert.Equal(t, []chat.Channel{{ID: "7", Name: "another role"}, {ID: "5", Name: "let in by role"}, {ID: "3", Name: "news"}, {ID: "1", Name: "ops"}}, got)
}

type brokenConn struct{ chat.Conn }

func (brokenConn) Write([]byte) error { panic("the token") }

func TestAHeartbeatThatPanicsClosesTheConnection(t *testing.T) {
	acked := &atomic.Bool{}
	acked.Store(true)
	closed := false
	(&listener{}).heartbeat(t.Context(), &writer{conn: brokenConn{}}, time.Millisecond, acked, func() { closed = true })
	assert.True(t, closed, "so that Listen opens another")
}
