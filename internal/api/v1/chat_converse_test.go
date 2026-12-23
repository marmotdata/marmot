package v1

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/integrations/chatops/converse"
	"github.com/marmotdata/marmot/pkg/config"
)

// A plugin's tool is asked for and approved in a direct message, with the same tools and rules the page has.
func TestAPluginToolIsApprovedInAConversation(t *testing.T) {
	r := newChatRig(t, toolCall("1", "scale", `{"replicas":3}`), says("It ran."))
	r.fromChat = true
	ctx := t.Context()
	platform := chattest.NewPlatform()
	platform.Name = "discord"
	platform.Limit.EditInterval = time.Millisecond
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	encryptor, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	conns := chatops.NewConnections(r.db, encryptor, platform)
	token := "token"
	conn, err := conns.Create(ctx, chatops.Editor{Name: "test"}, chatops.ConnectionInput{Provider: "discord", BotToken: &token})
	require.NoError(t, err)
	bots := chatops.NewService(chatops.Config{RootURL: "https://marmot.example.com"}, chatops.Deps{
		DB: r.db, Conns: conns, Platforms: []chat.Platform{platform}, Users: r.users, Teams: team.NewService(team.NewPostgresRepository(r.db)), Settings: settings.NewPostgresStore(r.db),
	})
	talk := converse.New(converse.Deps{
		DB: r.db, Bots: bots, Assistant: r.chat, Tokens: r.tokens, Audience: auth.NewFlatAudience(r.db), Actions: r.broker, Users: r.users,
		Authenticate: func(ctx context.Context, token string) (auth.Principal, auth.Credential, int) {
			return common.AuthenticateChatToken(ctx, r.users, r.tokens, &config.Config{}, token)
		},
	})
	t.Cleanup(func() { talk.Close(context.Background()) })
	r.exec(`INSERT INTO chat_account_links (user_id, provider, workspace_id, external_user_id) SELECT id, 'discord', 'workspace', username FROM users WHERE username = 'alice'`)

	alice := chat.Actor{Provider: "discord", WorkspaceID: "workspace", UserID: "alice"}
	require.NoError(t, talk.Message(ctx, conn.ID, chat.Inbound{EventID: "1", MessageID: "1", Actor: alice, Direct: true, Target: chat.Target{ChannelID: "dm-alice"}, Text: "scale web to 3"}))
	card := func() (body, approve string) {
		for _, m := range platform.Screen() {
			if m.Card == nil || m.Card.Kind != "change" {
				continue
			}
			for _, b := range m.Buttons {
				if b.Label == "Approve" {
					approve = b.ID
				}
			}
			body = m.Card.Body
		}
		return body, approve
	}
	var body, approve string
	require.Eventually(t, func() bool { body, approve = card(); return approve != "" }, 10*time.Second, 10*time.Millisecond)
	assert.Contains(t, body, "`replicas`: `3`")
	var on chat.Ref
	require.NoError(t, r.db.QueryRow(ctx, `SELECT channel_id, message_id FROM chat_posts WHERE kind = 'proposal'`).Scan(&on.ChannelID, &on.MessageID))
	// The turn lets go of the conversation a moment after its last message
	require.Eventually(t, func() bool {
		reply := talk.Press(ctx, conn.ID, chat.Press{EventID: fmt.Sprint(time.Now()), Actor: alice, ButtonID: approve, On: on, Direct: true}).Reply
		return reply == ""
	}, 10*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool { body, _ = card(); return strings.Contains(body, "Approved by alice. Done.") }, 10*time.Second, 10*time.Millisecond)
	replicas, ran := r.runner.now()
	assert.Equal(t, int64(3), replicas)
	assert.Equal(t, 1, ran)
	var status string
	require.NoError(t, r.db.QueryRow(ctx, `SELECT status FROM task_action_proposals`).Scan(&status))
	assert.Equal(t, actions.StatusSucceeded, status)
	require.Eventually(t, func() bool { return slices.Contains(platform.Texts(), "It ran.") }, 10*time.Second, 10*time.Millisecond)
}
