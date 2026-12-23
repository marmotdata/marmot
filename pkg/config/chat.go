package config

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/spf13/viper"
)

// Secret is a value from the configuration that must not be shown: printing, logging or encoding it says only whether it is set. Convert it to a string to use it.
type Secret string

func (s Secret) String() string {
	if s == "" {
		return ""
	}
	return "[set]"
}

// GoString keeps the value out of %#v.
func (s Secret) GoString() string { return fmt.Sprintf("%q", s.String()) }

// MarshalText keeps the value out of JSON, YAML and structured logs.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// ChatBotConfig is one chat bot set in the configuration. Each token comes from one place: the token itself, a file that holds it, such as a mounted secret, or the name of an environment variable that holds it.
type ChatBotConfig struct {
	// Provider is the platform: discord, slack or telegram.
	Provider string `mapstructure:"provider"`
	Name     string `mapstructure:"name"`

	BotToken     Secret `mapstructure:"bot_token"`
	BotTokenPath string `mapstructure:"bot_token_path"`
	BotTokenEnv  string `mapstructure:"bot_token_env"`
	// AppToken is Slack's app-level token, which it needs besides the bot's to be listened to.
	AppToken     Secret `mapstructure:"app_token"`
	AppTokenPath string `mapstructure:"app_token_path"`
	AppTokenEnv  string `mapstructure:"app_token_env"`
}

// ChatConfig is asking Marmot from chat, and the bots set in the configuration rather than in the console. The fields of one bot may sit directly in the section, because an environment variable cannot name an entry of a list: MARMOT_CHAT_PROVIDER and MARMOT_CHAT_BOT_TOKEN set up one bot with no file. The internal/integrations/chatops package checks the values.
type ChatConfig struct {
	ChatBotConfig `mapstructure:",squash"`
	// Enabled lets Marmot post to chat and listen there. Bots can be connected in the console unless it is off.
	Enabled     bool            `mapstructure:"enabled"`
	Connections []ChatBotConfig `mapstructure:"connections"`
	// ApproveFromChat lets people approve changes from a direct message in chat. Nil leaves it to the console, where it is on unless an administrator turns it off; one that is set wins over the console.
	ApproveFromChat *bool `mapstructure:"approve_from_chat"`
}

// TokenEnvNames are the environment variables the section names as holding a token, whether or not the rest of an entry is valid or the variable is set.
func (c ChatConfig) TokenEnvNames() []string {
	var names []string
	for _, b := range append([]ChatBotConfig{c.ChatBotConfig}, c.Connections...) {
		for _, name := range []string{b.BotTokenEnv, b.AppTokenEnv} {
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// bindChatEnv lets every field of the chat section that is not part of the list come from the environment.
func bindChatEnv(v *viper.Viper) {
	t := reflect.TypeFor[ChatBotConfig]()
	for i := range t.NumField() {
		_ = v.BindEnv("chat." + t.Field(i).Tag.Get("mapstructure"))
	}
	_ = v.BindEnv("chat.enabled")
	_ = v.BindEnv("chat.approve_from_chat")
}

// checkChatShape refuses what the decoder's own error would print, since it may be a token written in the wrong place.
func checkChatShape(v *viper.Viper) error {
	if err := checkConnectionsShape(v, "chat"); err != nil {
		return err
	}
	for _, name := range []string{"chat.enabled", "chat.approve_from_chat"} {
		value := v.Get(name)
		if value == nil {
			continue
		}
		if _, err := strconv.ParseBool(fmt.Sprint(value)); err != nil {
			return fmt.Errorf("%s: must be true or false", name)
		}
	}
	return nil
}
