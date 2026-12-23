package chatops

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// told is a Conversation that remembers which connection and account it was told of.
type told struct {
	talk
	connection string
	actor      chat.Actor
}

func (c *told) Message(_ context.Context, id string, in chat.Inbound) error {
	c.connection, c.actor = id, in.Actor
	return nil
}

// shared is a world with a bot of the provider in two workspaces, both heard by one listener.
func shared(t *testing.T, provider string) (*world, *handler, *told) {
	t.Helper()
	w := newWorld(t, newPlatform(provider))
	h := &handler{svc: w.svc, provider: provider, onConnected: func(bool) {}}
	for _, token := range []string{"one-a", "two-a"} {
		c, err := w.conns.Create(w.ctx, w.editor(), ConnectionInput{Provider: provider, BotToken: &token})
		require.NoError(t, err)
		h.connections = append(h.connections, c.ID)
	}
	heard := &told{}
	w.svc.SetConversation(heard)
	return w, h, heard
}

func (w *world) codeFor(provider, userID string) string {
	w.t.Helper()
	c, err := w.svc.CreateLinkCode(w.ctx, userID, provider)
	require.NoError(w.t, err)
	return c.Code
}

func (w *world) link(userID, provider, workspace, external string) {
	w.t.Helper()
	w.exec(`INSERT INTO chat_account_links (user_id, provider, workspace_id, external_user_id) VALUES ($1, $2, $3, $4)`, userID, provider, workspace, external)
}

func TestADirectMessageFromNoWorkspaceIsWhoTheAccountIsLinkedTo(t *testing.T) {
	w, h, heard := shared(t, "discord")
	from := chat.Actor{Provider: "discord", UserID: "U1"}

	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: from, Direct: true}))
	assert.Equal(t, h.connections[0], heard.connection)
	_, _, err := w.svc.LinkedUser(w.ctx, heard.actor)
	require.ErrorIs(t, err, ErrNotLinked)

	w.link(w.alice.ID, "discord", "two", "U1")
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "2", Actor: from, Direct: true}))
	assert.Equal(t, h.connections[1], heard.connection, "where it is linked")
	u, _, err := w.svc.LinkedUser(w.ctx, heard.actor)
	require.NoError(t, err)
	assert.Equal(t, "alice", u.Username)

	heard.connection = ""
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "3", Actor: from}))
	assert.Empty(t, heard.connection, "only a direct message may come from nowhere")
}

func TestALinkOutsideTheListenersWorkspacesDoesNotCount(t *testing.T) {
	w, h, heard := shared(t, "discord")
	h.connections = h.connections[:1]
	w.link(w.alice.ID, "discord", "two", "U1")
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: chat.Actor{Provider: "discord", UserID: "U1"}, Direct: true}))
	_, _, err := w.svc.LinkedUser(w.ctx, heard.actor)
	require.ErrorIs(t, err, ErrNotLinked)
}

func TestAnAccountLinkedToTwoUsersIsRefusedUntilItUnlinks(t *testing.T) {
	w, h, heard := shared(t, "discord")
	w.link(w.alice.ID, "discord", "one", "U1")
	w.link(w.bob.ID, "discord", "two", "U1")
	from := chat.Actor{Provider: "discord", UserID: "U1"}
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: from, Direct: true}))
	_, _, err := w.svc.LinkedUser(w.ctx, heard.actor)
	require.ErrorIs(t, err, ErrLinkedApart)
	require.ErrorIs(t, err, ErrNotLinked, "refused by whoever knows only that")

	code := w.codeFor("discord", w.bob.ID)
	out := h.Command(w.ctx, chat.Command{EventID: "2", Actor: from, Direct: true, Name: chat.CommandLink, Arg: code})
	assert.Contains(t, out.Text, "Unlink it first")
	h.Command(w.ctx, chat.Command{EventID: "2a", Actor: from, Direct: true, Name: chat.CommandUnlink})
	out = h.Command(w.ctx, chat.Command{EventID: "2b", Actor: from, Direct: true, Name: chat.CommandLink, Arg: code})
	assert.Contains(t, out.Text, "bob")
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "3", Actor: from, Direct: true}))
	u, _, err := w.svc.LinkedUser(w.ctx, heard.actor)
	require.NoError(t, err)
	assert.Equal(t, "bob", u.Username)
	assert.Equal(t, 2, w.count(`chat_account_links WHERE user_id = $1`, w.bob.ID))

	h.Command(w.ctx, chat.Command{EventID: "4", Actor: from, Direct: true, Name: chat.CommandUnlink})
	assert.Zero(t, w.count(`chat_account_links`))
}

func TestABotInManyWorkspacesGivesNoMoreTriesAtACode(t *testing.T) {
	w, h, _ := shared(t, "discord")
	for i, workspace := range []string{"one", "two", "", "one", "two"} {
		h.Command(w.ctx, chat.Command{EventID: string(rune('a' + i)), Actor: chat.Actor{Provider: "discord", WorkspaceID: workspace, UserID: "U1"}, Direct: true, Name: chat.CommandLink, Arg: "AAAA-AAAA"})
	}
	out := h.Command(w.ctx, chat.Command{EventID: "z", Actor: chat.Actor{Provider: "discord", UserID: "U1"}, Direct: true, Name: chat.CommandLink, Arg: w.codeFor("discord", w.alice.ID)})
	assert.Contains(t, out.Text, "Too many")
}

func TestASlackAccountIsOnlyEverOfItsWorkspace(t *testing.T) {
	w, h, heard := shared(t, "slack")
	w.link(w.alice.ID, "slack", "one", "U1")
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: chat.Actor{Provider: "slack", UserID: "U1"}, Direct: true}))
	assert.Empty(t, heard.connection)
	assert.Equal(t, replyNotConnected, h.Command(w.ctx, chat.Command{EventID: "2", Actor: chat.Actor{Provider: "slack", UserID: "U1"}, Direct: true, Name: chat.CommandUnlink}).Text)

	in := chat.Actor{Provider: "slack", WorkspaceID: "two", UserID: "U1"}
	h.Command(w.ctx, chat.Command{EventID: "3", Actor: in, Name: chat.CommandLink, Arg: w.codeFor("slack", w.bob.ID)})
	assert.Equal(t, 1, w.count(`chat_account_links WHERE user_id = $1 AND workspace_id = 'one'`, w.alice.ID), "someone else's account with the same id")
	assert.Equal(t, 1, w.count(`chat_account_links WHERE user_id = $1`, w.bob.ID))
}

func TestAMessageIDOfTwoPartsFits(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	const id = "12345678901234567890:12345678901234567890"
	require.Len(t, id, 41)
	w.exec(`INSERT INTO chat_posts (connection_id, channel_id, message_id, kind) VALUES ($1, $2, $3, 'answer')`, c.ID, id[:20], id)
	w.exec(`INSERT INTO chat_threads (connection_id, channel_id, thread_key, user_id) VALUES ($1, $2, $3, $4)`, c.ID, id[:20], id, w.alice.ID)
	w.exec(`INSERT INTO chat_buttons (id, connection_id, kind, ref, expires_at) VALUES ('b', $1, 'new', $2, NOW())`, c.ID, id)
	assert.Equal(t, 1, w.count(`chat_posts WHERE message_id = $1`, id))
	first, err := w.svc.store.firstTime(w.ctx, c.ID, "message:"+id, w.now)
	require.NoError(t, err)
	assert.True(t, first)
}

func TestDirectMessagesReadAgainAreThoseOfLinkedPeople(t *testing.T) {
	w, h, _ := shared(t, "discord")
	wrote := func(userID, connection, channel string, minutes int, team *string) {
		w.exec(`INSERT INTO chat_threads (connection_id, channel_id, user_id, audience_team_id, last_message_at) VALUES ($1, $2, $3, $4::uuid, NOW() - make_interval(mins => $5))`, connection, channel, userID, team, minutes)
	}
	w.link(w.alice.ID, "discord", "one", "U1")
	wrote(w.alice.ID, h.connections[0], "11", 30, nil)
	wrote(w.alice.ID, h.connections[1], "12", 5, nil)
	wrote(w.alice.ID, h.connections[0], "13", 1, &w.team)
	wrote(w.alice.ID, "gone", "14", 1, nil)
	wrote(w.bob.ID, h.connections[0], "15", 1, nil)

	got, err := h.DirectChannels(w.ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"12", "11"}, got, "neither a channel of a team, another bot's nor someone's who unlinked")
}

func TestAMessageThatComesAgainIsNotTooFast(t *testing.T) {
	w, h, _ := shared(t, "discord")
	heard := &talk{}
	w.svc.SetConversation(heard)
	in := chat.Inbound{EventID: "1", Actor: chat.Actor{Provider: "discord", UserID: "U1"}, Direct: true}
	require.NoError(t, h.Message(w.ctx, in))
	heard.full = true
	require.NoError(t, h.Message(w.ctx, in))
	assert.Zero(t, heard.heldBack, "the limit is not asked, so it is left for what is new")
	in.EventID = "2"
	require.NoError(t, h.Message(w.ctx, in))
	assert.Equal(t, 1, heard.heldBack)
	assert.Len(t, heard.messages, 1)
}
