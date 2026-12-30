package slack

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

type appManifest struct {
	Display struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"display_information"`
	Features struct {
		Home struct {
			Messages bool `json:"messages_tab_enabled"`
			ReadOnly bool `json:"messages_tab_read_only_enabled"`
		} `json:"app_home"`
		Bot struct {
			Name string `json:"display_name"`
		} `json:"bot_user"`
		Commands []struct {
			Command string `json:"command"`
			Escape  bool   `json:"should_escape"`
		} `json:"slash_commands"`
	} `json:"features"`
	OAuth struct {
		Scopes map[string][]string `json:"scopes"`
	} `json:"oauth_config"`
	Settings struct {
		Events        map[string][]string `json:"event_subscriptions"`
		Interactivity struct {
			Enabled bool `json:"is_enabled"`
		} `json:"interactivity"`
		SocketMode bool `json:"socket_mode_enabled"`
		Rotation   bool `json:"token_rotation_enabled"`
	} `json:"settings"`
}

func TestTheManifestAsksForWhatIsUsedAndNoMore(t *testing.T) {
	var m appManifest
	require.NoError(t, json.Unmarshal([]byte(Manifest()), &m))
	assert.LessOrEqual(t, len(m.Display.Name), 35)
	assert.LessOrEqual(t, len(m.Display.Description), 140)
	assert.NotEmpty(t, m.Features.Bot.Name)
	assert.True(t, m.Features.Home.Messages, "without the messages tab nobody can write to the bot")
	assert.False(t, m.Features.Home.ReadOnly)
	assert.True(t, m.Settings.SocketMode)
	assert.True(t, m.Settings.Interactivity.Enabled, "buttons need it")
	assert.False(t, m.Settings.Rotation, "a token that expires would stop the bot")
	require.Len(t, m.Features.Commands, 1)
	assert.Equal(t, "/marmot", m.Features.Commands[0].Command)

	// The scopes each event needs, from Slack's reference page for the event.
	needs := map[string][]string{
		"app_mention": {"app_mentions:read"}, "message.im": {"im:history"}, "member_joined_channel": {"channels:read", "groups:read"},
		"channel_left": {"channels:read"}, "group_left": {"groups:read"}, "channel_id_changed": nil,
	}
	// Besides those, posting, the command, and conversations.replies and users.info for a thread the bot is mentioned in
	want := map[string]bool{"chat:write": true, "commands": true, "channels:history": true, "groups:history": true, "users:read": true}
	var events []string
	for e, scopes := range needs {
		events = append(events, e)
		for _, s := range scopes {
			want[s] = true
		}
	}
	var scopes, checked []string
	for s := range want {
		scopes = append(scopes, s)
	}
	for _, p := range permissions {
		checked = append(checked, p.scope)
	}
	assert.ElementsMatch(t, events, m.Settings.Events["bot_events"], "a channel's messages are not among them")
	assert.ElementsMatch(t, scopes, m.OAuth.Scopes["bot"])
	assert.ElementsMatch(t, scopes, checked, "what Verify checks is what the manifest asks for")
	assert.NotContains(t, Manifest(), "users:read.email")
	assert.Len(t, m.OAuth.Scopes, 1, "nothing is asked for on behalf of a person")
	assert.NotContains(t, Manifest(), "http", "everything arrives over Socket Mode")
}

func TestCreateURLCarriesTheManifest(t *testing.T) {
	u, err := url.Parse(CreateURL())
	require.NoError(t, err)
	assert.Equal(t, "api.slack.com", u.Host)
	assert.Equal(t, "/apps", u.Path)
	assert.Equal(t, "1", u.Query().Get("new_app"))
	assert.JSONEq(t, Manifest(), u.Query().Get("manifest_json"))
}

func TestVerify(t *testing.T) {
	all := "app_mentions:read,channels:history,channels:read,chat:write,commands,groups:history,groups:read,im:history,users:read"
	who := func(scopes string) chattest.Reply {
		r := ok(map[string]any{"team": "Example", "user": "marmot", "team_id": "T01", "user_id": "U0BOT", "bot_id": "B01"})
		r.Header = map[string]string{"X-OAuth-Scopes": scopes}
		return r
	}
	ctx := context.Background()

	api, d, c := fake(t)
	api.Next("/auth.test", who(all))
	bot, err := c.Verify(ctx, creds())
	require.NoError(t, err)
	assert.Equal(t, &chat.Bot{UserID: "U0BOT", Username: "marmot", Name: "marmot", WorkspaceID: "T01", WorkspaceName: "Example", URL: "slack://user?id=U0BOT&team=T01"}, bot)
	assert.Equal(t, "Bearer "+botToken, api.Requests("/auth.test")[0].Header.Get("Authorization"))
	assert.Equal(t, "Bearer "+appToken, api.Requests("/apps.connections.open")[0].Header.Get("Authorization"))
	assert.Empty(t, d.Conns, "nothing is listened to yet")

	api.Next("/auth.test", who(strings.Replace(all, "im:history", "im:read", 1)))
	bot, err = c.Verify(ctx, creds())
	require.NoError(t, err)
	require.Len(t, bot.Missing, 1)
	assert.Contains(t, bot.Missing[0], "hear direct messages")
	assert.Contains(t, bot.Missing[0], "im:history")

	api.Next("/auth.test", who(strings.Replace(all, "groups:history,", "", 1)))
	bot, err = c.Verify(ctx, creds())
	require.NoError(t, err)
	assert.Empty(t, bot.Missing, "it works without reading threads")
	require.Len(t, bot.Notes, 1)
	assert.Contains(t, bot.Notes[0], "groups:history")

	api.Next("/auth.test", who(all))
	silent := creds()
	silent.AppToken = ""
	bot, err = c.Verify(ctx, silent)
	require.NoError(t, err)
	require.Len(t, bot.Missing, 1)
	assert.Contains(t, bot.Missing[0], "connections:write")

	api.Next("/auth.test", refused("invalid_auth"))
	_, err = c.Verify(ctx, creds())
	require.ErrorIs(t, err, chat.ErrFatal)
	assert.Contains(t, err.Error(), "bot token")
	assert.NotContains(t, err.Error(), botToken)

	api.Next("/auth.test", who(all))
	api.Next("/apps.connections.open", refused("not_allowed_token_type"))
	_, err = c.Verify(ctx, creds())
	require.ErrorIs(t, err, chat.ErrFatal)
	assert.Contains(t, err.Error(), "app-level token")

	api.Next("/auth.test", ok(map[string]any{"team": "Example", "user": "jane", "team_id": "T01", "user_id": "U42"}))
	_, err = c.Verify(ctx, creds())
	require.ErrorIs(t, err, chat.ErrFatal)
	assert.Contains(t, err.Error(), "belongs to a person")
}
