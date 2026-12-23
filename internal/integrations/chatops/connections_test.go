package chatops

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/pkg/config"
)

func (w *world) configured(bots ...config.ChatBotConfig) *Connections {
	w.t.Helper()
	got, err := FromConfig(config.ChatConfig{Connections: bots}, w.platforms...)
	require.NoError(w.t, err)
	c := NewConnections(w.db, w.encryptor, w.platforms...)
	c.UseConfig(got)
	return c
}

func (w *world) events(id string) []string {
	w.t.Helper()
	rows, err := w.db.Query(w.ctx, `SELECT action || ' ' || actor FROM chat_connection_events WHERE connection_id = $1 ORDER BY id`, id)
	require.NoError(w.t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(w.t, rows.Scan(&s))
		out = append(out, s)
	}
	return out
}

func TestATokenIsEncryptedAndNeverShown(t *testing.T) {
	w := newWorld(t)
	in := ConnectionInput{Provider: "telegram", BotToken: ptr("one-secret")}
	c, err := w.conns.Create(w.ctx, w.editor(), in)
	require.NoError(t, err)
	assert.True(t, c.OK)
	assert.Zero(t, w.count(`chat_connections c WHERE c::text LIKE '%one-secret%'`))
	assert.Zero(t, w.count(`chat_connection_events c WHERE c::text LIKE '%one-secret%'`))
	creds, err := w.conns.ChatCredentials(w.ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, "one-secret", creds.BotToken)
	shown, err := json.Marshal(c)
	require.NoError(t, err)
	assert.NotContains(t, string(shown)+fmt.Sprintf("%v %+v %#v", in, creds, creds)+fmt.Sprintf("%#v", in), "one-secret")
}

func TestAConnectionIsSavedOnlyWhenItsBotIsReady(t *testing.T) {
	w := newWorld(t)
	in := ConnectionInput{Provider: "telegram", BotToken: ptr("one-se cret")}
	_, err := w.conns.Create(w.ctx, w.editor(), in)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "cret")

	token := "one-a:b/c"
	in.BotToken = &token
	w.fake.verifyErr = fmt.Errorf("%w: GET https://chat.example/bot%s/me and %s", chat.ErrFatal, url.PathEscape(token), token)
	_, err = w.conns.Create(w.ctx, w.editor(), in)
	var refused *VerifyError
	require.ErrorAs(t, err, &refused)
	assert.True(t, refused.Refused)
	for e := err; e != nil; e = errors.Unwrap(e) {
		assert.NotContains(t, e.Error(), "one-a")
	}

	w.fake.verifyErr, w.fake.missing = nil, []string{"Invite the bot."}
	check, err := w.conns.Verify(w.ctx, "", in)
	require.NoError(t, err)
	assert.False(t, check.Ready)
	assert.Equal(t, []string{"Invite the bot."}, check.Missing)
	_, err = w.conns.Create(w.ctx, w.editor(), in)
	require.ErrorContains(t, err, "Invite the bot.")
	assert.Zero(t, w.count(`chat_connections`))

	_, err = NewConnections(w.db, nil, w.platforms...).Create(w.ctx, w.editor(), in)
	require.ErrorIs(t, err, ErrNoEncryption)
}

func TestChangingATokenIsRecordedAndStartsThePollAgain(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	creds, err := w.conns.ChatCredentials(w.ctx, c.ID)
	require.NoError(t, err)
	old := w.conns.ChatCursor(creds)
	require.NoError(t, old.Save(w.ctx, 7))

	_, err = w.conns.Update(w.ctx, w.editor(), c.ID, ConnectionInput{Name: "Ours", BotToken: ptr("two-a")})
	require.ErrorContains(t, err, "another workspace")
	_, err = w.conns.Update(w.ctx, w.editor(), c.ID, ConnectionInput{Name: "Ours"})
	require.NoError(t, err)
	at, err := old.Load(w.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(7), at)
	got, err := w.conns.Update(w.ctx, w.editor(), c.ID, ConnectionInput{BotToken: ptr("one-b")})
	require.NoError(t, err)
	assert.Equal(t, "Ours", got.Name)
	assert.Equal(t, []string{"connected ada", "changed ada", "token_changed ada"}, w.events(c.ID))
	assert.Equal(t, 3, w.count(`chat_connection_events WHERE actor_user_id = $1`, w.admin.ID))

	creds, err = w.conns.ChatCredentials(w.ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, "one-b", creds.BotToken)
	require.NoError(t, old.Save(w.ctx, 9), "a listener that has not stopped yet")
	at, err = w.conns.ChatCursor(creds).Load(w.ctx)
	require.NoError(t, err)
	assert.Zero(t, at)
}

func TestAWorkspaceIsConnectedOnce(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	_, err := w.conns.Create(w.ctx, w.editor(), ConnectionInput{Provider: "telegram", BotToken: ptr("one-b")})
	require.ErrorIs(t, err, ErrConnected)
}

func TestRemovingABotClearsWhatItLeft(t *testing.T) {
	w := newWorld(t)
	kept, gone := w.connect("one-a"), w.connect("two-a")
	for _, c := range []*Connection{kept, gone} {
		thread := uuid.NewString()
		w.exec(`INSERT INTO chat_threads (id, connection_id, channel_id, user_id) VALUES ($1, $2, 'C1', $3)`, thread, c.ID, w.alice.ID)
		w.exec(`INSERT INTO chat_posts (connection_id, channel_id, message_id, thread_id, kind) VALUES ($1, 'C1', '1', $2, 'answer')`, c.ID, thread)
		w.exec(`INSERT INTO chat_posts (connection_id, channel_id, message_id, kind) VALUES ($1, 'C1', '2', 'report')`, c.ID)
		w.exec(`INSERT INTO chat_buttons (id, connection_id, kind, ref, expires_at) VALUES ($2, $1, 'new', '', NOW() + INTERVAL '1 day')`, c.ID, thread[:30])
		w.exec(`INSERT INTO chat_seen (connection_id, event_id) VALUES ($1, 'e')`, c.ID)
		w.exec(`INSERT INTO chat_channels (connection_id, channel_id) VALUES ($1, 'C1')`, c.ID)
		_, err := w.svc.CreateDestination(w.ctx, w.as(w.admin), w.team, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true})
		require.NoError(t, err)
	}
	h := &handler{svc: w.svc, provider: "telegram", connections: []string{gone.ID}}
	a := actor("U1")
	a.WorkspaceID = "two"
	question := h.Command(w.ctx, chat.Command{EventID: "l", Actor: a, Name: chat.CommandLink, Arg: w.code(w.alice)})
	require.Len(t, question.Buttons, 1)
	require.Contains(t, h.Press(w.ctx, chat.Press{EventID: "p", Actor: a, ButtonID: question.Buttons[0].ID}).Update.Text, "alice")

	require.NoError(t, w.conns.Delete(w.ctx, w.editor(), gone.ID))
	require.ErrorIs(t, w.conns.Delete(w.ctx, w.editor(), gone.ID), ErrNotFound)
	for _, table := range []string{"chat_threads", "chat_posts", "chat_buttons", "chat_seen", "chat_channels", "chat_destinations"} {
		assert.Zero(t, w.count(table+` WHERE connection_id = $1`, gone.ID), table)
		assert.NotZero(t, w.count(table+` WHERE connection_id = $1`, kept.ID), table)
	}
	assert.Equal(t, []string{"connected ada", "removed ada"}, w.events(gone.ID))
	assert.Equal(t, 1, w.count(`chat_account_links`), "a link is the person's, and of no use without a bot")

	// What a listener that was still closing wrote is swept up
	w.exec(`INSERT INTO chat_seen (connection_id, event_id) VALUES ($1, 'late')`, gone.ID)
	require.NoError(t, w.svc.sweep(w.ctx))
	assert.Zero(t, w.count(`chat_seen WHERE connection_id = $1`, gone.ID))
	assert.Equal(t, 1, w.count(`chat_seen WHERE connection_id = $1`, kept.ID))
}

func TestTheConfigurationWinsOverTheConsole(t *testing.T) {
	w := newWorld(t)
	byHand := w.connect("one-ui")
	d, err := w.svc.CreateDestination(w.ctx, w.as(w.admin), w.team, DestinationInput{ConnectionID: byHand.ID, ChannelID: "C1", Answers: true})
	require.NoError(t, err)

	c := w.configured(config.ChatBotConfig{Provider: "telegram", Name: "Config bot", BotToken: "one-config"})
	require.NoError(t, c.Sync(w.ctx))
	list, err := c.List(w.ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, byHand.ID, list[0].ID, "the same workspace, so its channels stay")
	assert.Equal(t, "Config bot", list[0].Name)
	assert.True(t, list[0].ReadOnly)
	creds, err := c.ChatCredentials(w.ctx, byHand.ID)
	require.NoError(t, err)
	assert.Equal(t, "one-config", creds.BotToken)
	assert.Equal(t, 1, w.count(`chat_connections WHERE bot_token_encrypted IS NULL AND provided`), "nothing stored to come to differ")
	assert.Equal(t, []string{"connected ada", "token_changed configuration"}, w.events(byHand.ID))
	_, err = w.svc.GetDestination(w.ctx, w.as(w.admin), w.team, d.ID)
	require.NoError(t, err)

	for name, change := range map[string]func() error{
		"update": func() error { _, err := c.Update(w.ctx, w.editor(), byHand.ID, ConnectionInput{Name: "x"}); return err },
		"verify": func() error { _, err := c.Verify(w.ctx, byHand.ID, ConnectionInput{}); return err },
		"create": func() error {
			_, err := c.Create(w.ctx, w.editor(), ConnectionInput{Provider: "telegram", BotToken: ptr("one-x")})
			return err
		},
		"delete": func() error { return c.Delete(w.ctx, w.editor(), byHand.ID) },
	} {
		require.ErrorIs(t, change(), ErrReadOnly, name)
	}

	// A replica without that configuration cannot use it, but may be told to take it over
	list, err = w.conns.List(w.ctx)
	require.NoError(t, err)
	assert.True(t, list[0].GoneFromConfig)
	assert.False(t, list[0].OK)
	_, err = w.conns.ChatCredentials(w.ctx, byHand.ID)
	require.ErrorIs(t, err, ErrConnection)
	_, err = w.conns.Update(w.ctx, w.editor(), byHand.ID, ConnectionInput{BotToken: ptr("one-hand")})
	require.NoError(t, err)
	creds, err = c.ChatCredentials(w.ctx, byHand.ID)
	require.NoError(t, err)
	assert.Equal(t, "one-config", creds.BotToken, "whatever is stored")
	require.NoError(t, c.Sync(w.ctx))
	assert.Equal(t, 1, w.count(`chat_connections WHERE bot_token_encrypted IS NULL AND provided`), "and put right at the next look")
}

func TestABotFromTheConfigurationWaitsForItsPlatformAndStartsWithoutIt(t *testing.T) {
	w := newWorld(t)
	bot := config.ChatBotConfig{Provider: "telegram", Name: "Config bot", BotToken: "one-config"}
	c := w.configured(bot)
	w.fake.verifyErr = errors.New("one-config is out of reach")
	require.Error(t, c.Sync(w.ctx))
	list, err := c.List(w.ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "config:config-bot", list[0].ID)
	assert.Contains(t, list[0].LastError, "[token] is out of reach")
	require.ErrorIs(t, c.Delete(w.ctx, w.editor(), list[0].ID), ErrReadOnly)
	w.fake.verifyErr = nil
	require.NoError(t, c.Sync(w.ctx))
	id := c.mustOne(t, w)

	// The platform is not needed again for tokens it has confirmed
	w.fake.verifyErr = errors.New("out of reach")
	again := w.configured(bot)
	require.NoError(t, again.Sync(w.ctx))
	assert.Equal(t, id, again.mustOne(t, w))
	assert.Equal(t, []string{"connected configuration"}, w.events(id), "a restart is nothing to record")
}

func (c *Connections) mustOne(t *testing.T, w *world) string {
	t.Helper()
	list, err := c.List(w.ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.True(t, list[0].OK, list[0].LastError)
	return list[0].ID
}

func TestFromConfigReadsATokenFromOnePlaceAndRepeatsNone(t *testing.T) {
	slack := newPlatform("slack")
	slack.needsApp = true
	adapters := []chat.Platform{newPlatform("telegram"), slack}
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(path, []byte(" one-file\n"), 0o600))
	t.Setenv("CHATOPS_TEST_APP", "app-token")
	got, err := FromConfig(config.ChatConfig{
		ChatBotConfig: config.ChatBotConfig{Provider: "Slack", BotTokenPath: path, AppTokenEnv: "CHATOPS_TEST_APP"},
		Connections:   []config.ChatBotConfig{{Provider: "telegram", BotToken: "two-value"}},
	}, adapters...)
	require.NoError(t, err)
	require.Len(t, got.bots, 2)
	assert.Equal(t, tokens{bot: "one-file", app: "app-token"}, got.bots[0].tokens)
	assert.Equal(t, "two-value", got.bots[1].tokens.bot)
	assert.NotContains(t, fmt.Sprintf("%v %+v %#v", got, got, got), "two-value")

	const secret = "one-very-secret"
	for name, bad := range map[string]struct {
		bot  config.ChatBotConfig
		want string
	}{
		"unknown platform":        {config.ChatBotConfig{Provider: "irc", BotToken: secret}, "provider"},
		"no token":                {config.ChatBotConfig{Provider: "telegram"}, "bot_token"},
		"two places":              {config.ChatBotConfig{Provider: "telegram", BotToken: secret, BotTokenEnv: secret}, "only one of"},
		"a token as the path":     {config.ChatBotConfig{Provider: "telegram", BotTokenPath: secret}, "bot_token_path"},
		"a token as the variable": {config.ChatBotConfig{Provider: "telegram", BotTokenEnv: secret}, "bot_token_env"},
		"no app token":            {config.ChatBotConfig{Provider: "slack", BotToken: secret}, "app_token"},
		"an app token too many":   {config.ChatBotConfig{Provider: "telegram", BotToken: secret, AppToken: secret}, "app_token"},
		"a space in it":           {config.ChatBotConfig{Provider: "telegram", BotToken: secret + " x"}, "bot_token"},
	} {
		_, err := FromConfig(config.ChatConfig{Connections: []config.ChatBotConfig{bad.bot}}, adapters...)
		require.ErrorContains(t, err, bad.want, name)
		require.ErrorContains(t, err, "chat.connections[0]", name)
		assert.NotContains(t, err.Error(), secret, name)
	}
	_, err = FromConfig(config.ChatConfig{Connections: []config.ChatBotConfig{{Provider: "telegram", BotToken: secret}, {Provider: "telegram", Name: "Other", BotToken: secret}}}, adapters...)
	require.ErrorContains(t, err, "same bot")
}

func TestApprovingFromChatIsOnUntilSomeoneSaysNo(t *testing.T) {
	w := newWorld(t)
	got, err := w.svc.Settings(w.ctx)
	require.NoError(t, err)
	assert.Equal(t, Settings{ApproveFromChat: true}, got)
	_, err = w.svc.SetApproveFromChat(w.ctx, false, w.admin.ID)
	require.NoError(t, err)
	got, err = w.svc.Settings(w.ctx)
	require.NoError(t, err)
	assert.False(t, got.ApproveFromChat)

	fixed := w.service(w.conns, ptr(true))
	got, err = fixed.Settings(w.ctx)
	require.NoError(t, err)
	assert.Equal(t, Settings{ApproveFromChat: true, ApproveFromConfig: true}, got, "the configuration wins")
	_, err = fixed.SetApproveFromChat(w.ctx, false, w.admin.ID)
	require.ErrorIs(t, err, ErrApproveFixed)

	for _, broken := range []string{`{}`, `{"allowed": "maybe"}`, `[]`, `null`} {
		w.exec(`UPDATE instance_settings SET value = $1 WHERE key = 'chat.approve_from_chat'`, broken)
		got, err = w.svc.Settings(w.ctx)
		require.Error(t, err, broken)
		assert.False(t, got.ApproveFromChat, broken)
	}
	w.db.Close()
	got, err = w.svc.Settings(w.ctx)
	require.Error(t, err)
	assert.False(t, got.ApproveFromChat)
}
