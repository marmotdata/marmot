package chatops

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

// fixedBots is a ConnectionSource with these bots.
type fixedBots struct{ bots []chat.Credentials }

func (f *fixedBots) ChatWorkspaces(_ context.Context, provider string) ([]chat.Workspace, error) {
	var out []chat.Workspace
	for _, b := range f.bots {
		if b.Provider == provider {
			out = append(out, b.Workspace)
		}
	}
	return out, nil
}

func (f *fixedBots) ChatCredentials(_ context.Context, id string) (*chat.Credentials, error) {
	i := slices.IndexFunc(f.bots, func(b chat.Credentials) bool { return b.ConnectionID == id })
	if i < 0 {
		return nil, ErrConnection
	}
	b := f.bots[i]
	return &b, nil
}

func TestReachIsOneConversationForEachBot(t *testing.T) {
	slack := chattest.NewPlatform()
	slack.Name = "slack"
	w := newWorld(t, slack)
	src := &fixedBots{bots: []chat.Credentials{
		// One Telegram bot in two places, and two Slack workspaces with a bot each.
		{Workspace: chat.Workspace{ConnectionID: "t1", Provider: "telegram", WorkspaceID: "one", OK: true}, BotToken: "same"},
		{Workspace: chat.Workspace{ConnectionID: "t2", Provider: "telegram", WorkspaceID: "two", OK: true}, BotToken: "same"},
		{Workspace: chat.Workspace{ConnectionID: "s1", Provider: "slack", WorkspaceID: "S1", OK: true}, BotToken: "first"},
		{Workspace: chat.Workspace{ConnectionID: "s2", Provider: "slack", WorkspaceID: "S2", OK: true}, BotToken: "second"},
		{Workspace: chat.Workspace{ConnectionID: "s3", Provider: "slack", WorkspaceID: "S3"}, BotToken: "broken"},
	}}
	w.svc.conns = src
	link := func(user, provider, workspace, account string) {
		w.exec(`INSERT INTO chat_account_links (user_id, provider, workspace_id, external_user_id) VALUES ($1, $2, $3, $4)`, user, provider, workspace, account)
	}
	link(w.alice.ID, "telegram", "one", "a")
	link(w.alice.ID, "telegram", "two", "a")
	link(w.alice.ID, "slack", "S1", "U1")
	link(w.alice.ID, "slack", "S2", "U1")
	link(w.alice.ID, "slack", "S3", "U1")
	link(w.alice.ID, "slack", "gone", "U1")

	got, err := w.svc.Reach(w.ctx, w.alice.ID)
	require.NoError(t, err)
	var where []string
	for _, r := range got {
		where = append(where, r.Provider+" "+r.ConnectionID+" "+r.ExternalUserID)
	}
	assert.Len(t, where, 3)
	assert.Contains(t, where, "slack s1 U1")
	assert.Contains(t, where, "slack s2 U1")

	got, err = w.svc.Reach(w.ctx, w.bob.ID)
	require.NoError(t, err)
	assert.Empty(t, got, "bob linked nothing")

	w.exec(`UPDATE users SET active = FALSE WHERE id = $1`, w.alice.ID)
	got, err = w.svc.Reach(w.ctx, w.alice.ID)
	require.NoError(t, err)
	assert.Empty(t, got, "a deactivated user is not written to")
}
