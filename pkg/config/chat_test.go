package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fakeBotToken = "not-a-real-bot-token-3b9f"

func loadChat(t *testing.T, yaml string) (ChatConfig, error) {
	t.Helper()
	previous := config
	t.Cleanup(func() { config = previous })
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	if err := loadConfig(path); err != nil {
		return ChatConfig{}, err
	}
	return config.Chat, nil
}

func TestChatBotsFromFile(t *testing.T) {
	c, err := loadChat(t, `
chat:
  connections:
    - provider: telegram
      name: Home
      bot_token_path: /run/secrets/telegram
    - provider: slack
      name: Work
      bot_token: `+fakeBotToken+`
      app_token_env: SLACK_APP_TOKEN
`)
	require.NoError(t, err)
	assert.True(t, c.Enabled, "chat is on unless it is switched off")
	assert.Equal(t, []ChatBotConfig{
		{Provider: "telegram", Name: "Home", BotTokenPath: "/run/secrets/telegram"},
		{Provider: "slack", Name: "Work", BotToken: fakeBotToken, AppTokenEnv: "SLACK_APP_TOKEN"},
	}, c.Connections)
	assert.Equal(t, ChatBotConfig{}, c.ChatBotConfig)
}

// Someone running the container sets variables and has no file, so one bot must need nothing else.
func TestOneChatBotFromTheEnvironmentAlone(t *testing.T) {
	for name, value := range map[string]string{
		"PROVIDER": "slack", "NAME": "Work", "BOT_TOKEN": fakeBotToken, "BOT_TOKEN_PATH": "/bot", "BOT_TOKEN_ENV": "BOT",
		"APP_TOKEN": fakeBotToken + "-app", "APP_TOKEN_PATH": "/app", "APP_TOKEN_ENV": "APP", "ENABLED": "false",
	} {
		t.Setenv("MARMOT_CHAT_"+name, value)
	}
	c, err := loadChat(t, "chat:\n  connections:\n    - name: Home\n")
	require.NoError(t, err)
	assert.False(t, c.Enabled)
	assert.Equal(t, ChatBotConfig{
		Provider: "slack", Name: "Work", BotToken: fakeBotToken, BotTokenPath: "/bot", BotTokenEnv: "BOT",
		AppToken: fakeBotToken + "-app", AppTokenPath: "/app", AppTokenEnv: "APP",
	}, c.ChatBotConfig)
	require.Len(t, c.Connections, 1, "the environment adds a bot to those in the file")
}

// The decoder prints a value it cannot use, so a token nested by mistake must be caught before it.
func TestAMisplacedChatTokenIsNotPrinted(t *testing.T) {
	for yaml, want := range map[string]string{
		"chat:\n  connections:\n    - name: Home\n    - bot_token:\n        value: " + fakeBotToken: "chat.connections[1]: bot_token",
		"chat:\n  connections:\n    - app_token: [" + fakeBotToken + "]\n":                          "chat.connections[0]: app_token",
		"chat:\n  connections:\n    - " + fakeBotToken + "\n":                                       "chat.connections[0]",
		"chat:\n  connections: " + fakeBotToken + "\n":                                              "chat.connections",
		"chat:\n  bot_token:\n    value: " + fakeBotToken + "\n":                                    "chat: bot_token",
		"chat:\n  defaults:\n    bot_token: " + fakeBotToken + "\n":                                 "chat: defaults",
		"chat: [" + fakeBotToken + "]\n":                                                            "chat",
		"chat: " + fakeBotToken + "\n":                                                              "chat",
		"chat:\n  enabled: " + fakeBotToken + "\n":                                                  "chat.enabled",
		"chat:\n  approve_from_chat: " + fakeBotToken + "\n":                                        "chat.approve_from_chat",
	} {
		_, err := loadChat(t, yaml)
		require.Error(t, err, yaml)
		assert.Contains(t, err.Error(), want)
		assert.NotContains(t, err.Error(), fakeBotToken)
	}
	for _, empty := range []string{"chat:\n", "chat:\n  connections:\n", "chat:\n  connections: []\n"} {
		c, err := loadChat(t, empty)
		require.NoError(t, err, empty)
		assert.True(t, c.Enabled, empty)
		assert.Empty(t, c.Connections)
	}
}

func TestAChatTokenIsNeverShown(t *testing.T) {
	c := ChatConfig{ChatBotConfig: ChatBotConfig{BotToken: fakeBotToken}, Connections: []ChatBotConfig{{AppToken: fakeBotToken}}}
	encoded, err := json.Marshal(c)
	require.NoError(t, err)
	for _, shown := range []string{string(encoded), fmt.Sprint(c), fmt.Sprintf("%v %+v %#v %s %q", c, c, c, c.BotToken, c.BotToken)} {
		assert.NotContains(t, shown, fakeBotToken)
		assert.Contains(t, shown, "[set]")
	}
	assert.Empty(t, Secret("").String())
}

func TestTokenEnvNamesIncludeEntriesThatAreNotValid(t *testing.T) {
	t.Setenv("MARMOT_CHAT_BOT_TOKEN_ENV", "FLAT")
	c, err := loadChat(t, "chat:\n  connections:\n    - bot_token_env: NOTHING_ELSE_SET\n      app_token_env: APP\n    - bot_token_path: /token\n      bot_token_env: FLAT\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"FLAT", "NOTHING_ELSE_SET", "APP"}, c.TokenEnvNames())
}

func TestApprovingFromChatIsLeftToTheConsoleUnlessSet(t *testing.T) {
	c, err := loadChat(t, "chat:\n  enabled: true\n")
	require.NoError(t, err)
	assert.Nil(t, c.ApproveFromChat)
	c, err = loadChat(t, "chat:\n  approve_from_chat: false\n")
	require.NoError(t, err)
	require.NotNil(t, c.ApproveFromChat)
	assert.False(t, *c.ApproveFromChat)
	t.Setenv("MARMOT_CHAT_APPROVE_FROM_CHAT", "true")
	c, err = loadChat(t, "chat:\n  approve_from_chat: false\n")
	require.NoError(t, err)
	require.NotNil(t, c.ApproveFromChat)
	assert.True(t, *c.ApproveFromChat)
}
