package chatops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"unicode"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/pkg/config"
)

// ConfigBots are the bots Marmot's configuration sets, checked and ready for Connections.UseConfig.
type ConfigBots struct{ bots []configBot }

// String keeps the tokens out of anything printed: a printer does not ask the fields inside.
func (b ConfigBots) String() string { return fmt.Sprintf("%d chat bots", len(b.bots)) }

// GoString does so for %#v.
func (b ConfigBots) GoString() string { return b.String() }

// configBot is one of them. Its tokens live only here, in memory, so what is stored about it can never disagree with the configuration.
type configBot struct {
	provider string
	name     string
	tokens   tokens
}

// FromConfig reads and checks the chat section. An error names the entry and the field and never repeats a value that may be a token, including one written where a file or variable name belongs.
func FromConfig(cfg config.ChatConfig, adapters ...chat.Platform) (ConfigBots, error) {
	var out ConfigBots
	known := newPlatforms(adapters)
	add := func(where string, c config.ChatBotConfig) error {
		b, err := fromConfig(known, c)
		if err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		for _, other := range out.bots {
			if other.provider == b.provider && other.tokens.key(b.provider) == b.tokens.key(b.provider) {
				return fmt.Errorf("%s: %w", where, invalid("bot_token", "another entry has the same bot"))
			}
			if configID(other.name) == configID(b.name) {
				return fmt.Errorf("%s: %w", where, invalid("name", "it is too close to the name of another entry, "+other.name))
			}
		}
		out.bots = append(out.bots, b)
		return nil
	}
	if cfg.ChatBotConfig != (config.ChatBotConfig{}) {
		if err := add("chat", cfg.ChatBotConfig); err != nil {
			return ConfigBots{}, err
		}
	}
	for i, c := range cfg.Connections {
		if err := add(fmt.Sprintf("chat.connections[%d]", i), c); err != nil {
			return ConfigBots{}, err
		}
	}
	return out, nil
}

func fromConfig(known platforms, c config.ChatBotConfig) (configBot, error) {
	b := configBot{provider: strings.ToLower(strings.TrimSpace(c.Provider)), name: strings.TrimSpace(c.Name)}
	if _, ok := known[b.provider]; !ok {
		return configBot{}, known.unknown()
	}
	if b.name == "" {
		b.name = title(b.provider)
	}
	if len([]rune(b.name)) > maxNameLength {
		return configBot{}, invalid("name", fmt.Sprintf("use at most %d characters", maxNameLength))
	}
	var err error
	if b.tokens.bot, err = configToken("bot_token", c.BotToken, c.BotTokenPath, c.BotTokenEnv); err != nil {
		return configBot{}, err
	}
	if b.tokens.app, err = configToken("app_token", c.AppToken, c.AppTokenPath, c.AppTokenEnv); err != nil {
		return configBot{}, err
	}
	if err := known.check(b.provider, b.tokens); err != nil {
		return configBot{}, err
	}
	return b, nil
}

// configToken reads a token from the one place the configuration gives it, or returns an empty one when it gives none.
func configToken(field string, value config.Secret, path, env string) (string, error) {
	set := 0
	for _, v := range []string{string(value), path, env} {
		if v != "" {
			set++
		}
	}
	if set > 1 {
		return "", invalid(field, fmt.Sprintf("set only one of %[1]s, %[1]s_path and %[1]s_env", field))
	}
	switch {
	case path != "":
		data, err := os.ReadFile(path)
		if err != nil {
			// The path is left out, since it may be the token itself in the wrong place
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err
			}
			return "", invalid(field+"_path", fmt.Sprintf("the file could not be read: %v", err))
		}
		token := strings.TrimSpace(string(data))
		if token == "" {
			return "", invalid(field+"_path", "the file is empty")
		}
		return token, nil
	case env != "":
		token := strings.TrimSpace(os.Getenv(env))
		if token == "" {
			return "", invalid(field+"_env", "the environment variable it names is not set or is empty")
		}
		return token, nil
	}
	return strings.TrimSpace(string(value)), nil
}

// configPrefix marks the id of a bot from the configuration that has no row yet, because its platform has not answered.
const configPrefix = "config:"

// configID derives such an id from the bot's name. Characters that would need escaping in a URL become dashes.
func configID(name string) string {
	return configPrefix + strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return '-'
	}, name)
}
