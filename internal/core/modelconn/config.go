package modelconn

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"unicode"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/pkg/config"
)

const (
	settingDefaultChat   = "models.defaults.chat"
	settingDefaultAgents = "models.defaults.agents"
	// envAPIKey is the variable that sets models.api_key.
	envAPIKey = "MARMOT_MODELS_API_KEY" //nolint:gosec // G101: the name of a variable, not a credential
)

// ConfigModels are the connections and defaults Marmot's configuration sets, checked and ready for UseConfig.
type ConfigModels struct {
	provided []Provided
	defaults Defaults
	managed  bool
}

// FromConfig checks the models section with the rules the API uses. An error names the entry and the field and never repeats a value that may be an API key, including one written where a file or variable name belongs.
func FromConfig(cfg config.ModelsConfig) (ConfigModels, error) {
	out := ConfigModels{managed: cfg.Managed}
	add := func(where string, m config.ModelConfig) error {
		if name := strings.TrimSpace(m.Name); name != "" {
			where = fmt.Sprintf("%s (%s)", where, name)
		}
		p, err := fromConfig(m)
		if err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		for _, other := range out.provided {
			if other.Connection.ID == p.Connection.ID {
				return fmt.Errorf("%s: %w", where, invalid("name", "it is too close to the name of another connection, "+other.Connection.Name))
			}
		}
		out.provided = append(out.provided, p)
		return nil
	}
	if cfg.ModelConfig != (config.ModelConfig{}) {
		if err := add("models", cfg.ModelConfig); err != nil {
			return ConfigModels{}, err
		}
		if cfg.APIKey != "" && cfg.APIKey == os.Getenv(envAPIKey) {
			out.provided[0].Connection.APIKeySource = &APIKeySource{Type: "env", Name: envAPIKey}
		}
	}
	for i, m := range cfg.Connections {
		if err := add(fmt.Sprintf("models.connections[%d]", i), m); err != nil {
			return ConfigModels{}, err
		}
	}

	for _, d := range []struct {
		setting, name string
		id            *string
	}{
		{settingDefaultChat, cfg.Defaults.Chat, &out.defaults.ChatModelID},
		{settingDefaultAgents, cfg.Defaults.Agents, &out.defaults.TasksModelID},
	} {
		name := strings.TrimSpace(d.name)
		if name == "" {
			continue
		}
		for _, p := range out.provided {
			if strings.EqualFold(p.Connection.Name, name) {
				*d.id = p.Connection.ID
			}
		}
		if *d.id == "" {
			return ConfigModels{}, fmt.Errorf("%s: no model in the configuration is named %q", d.setting, name)
		}
	}
	return out, nil
}

func fromConfig(m config.ModelConfig) (Provided, error) {
	key, source, err := configKey(m)
	if err != nil {
		return Provided{}, err
	}
	in := Input{
		Name: m.Name, Protocol: Protocol(strings.TrimSpace(m.Protocol)), BaseURL: m.BaseURL, Model: m.Model,
		ContextTokens: m.ContextTokens, MaxOutputTokens: m.MaxOutputTokens, Effort: m.Effort,
		InputPricePerMTok: m.InputPricePerMTok, OutputPricePerMTok: m.OutputPricePerMTok, APIKey: &key,
	}
	if err := normalise(&in); err != nil {
		return Provided{}, err
	}
	c := Connection{
		ID: configID(in.Name), Name: in.Name, Protocol: in.Protocol, BaseURL: in.BaseURL, Model: in.Model,
		ContextTokens: in.ContextTokens, MaxOutputTokens: in.MaxOutputTokens, Effort: in.Effort,
		InputPricePerMTok: in.InputPricePerMTok, OutputPricePerMTok: in.OutputPricePerMTok,
		HasAPIKey: *in.APIKey != "", APIKeySource: source, ReadOnly: true,
	}
	return Provided{Connection: c, Build: func(Purpose) (llm.ChatModel, error) { return build(c, *in.APIKey, 0) }}, nil
}

// configID derives a connection's id from its name, so a default or an agent that names it still finds it after a restart. Characters that would need escaping in a URL become dashes.
func configID(name string) string {
	return "config:" + strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return '-'
	}, name)
}

// configKey reads the API key from the one place m gives it and says where that was. It returns an empty key and no source when m gives none.
func configKey(m config.ModelConfig) (string, *APIKeySource, error) {
	set := 0
	for _, v := range []string{m.APIKey, m.APIKeyPath, m.APIKeyEnv} {
		if v != "" {
			set++
		}
	}
	if set > 1 {
		return "", nil, invalid("api_key", "set only one of api_key, api_key_path and api_key_env")
	}
	switch {
	case m.APIKeyPath != "":
		data, err := os.ReadFile(m.APIKeyPath)
		if err != nil {
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err
			}
			return "", nil, invalid("api_key_path", fmt.Sprintf("the file could not be read: %v", err))
		}
		key := strings.TrimSpace(string(data))
		if key == "" {
			return "", nil, invalid("api_key_path", "the file is empty")
		}
		return key, &APIKeySource{Type: "file", Name: m.APIKeyPath}, nil
	case m.APIKeyEnv != "":
		key := strings.TrimSpace(os.Getenv(m.APIKeyEnv))
		if key == "" {
			return "", nil, invalid("api_key_env", "the environment variable it names is not set or is empty")
		}
		return key, &APIKeySource{Type: "env", Name: m.APIKeyEnv}, nil
	case m.APIKey != "":
		return m.APIKey, &APIKeySource{Type: "value"}, nil
	}
	return "", nil, nil
}

// UseConfig lists the configuration's connections and applies its defaults and whether it alone may add models. All of it lives only in memory, so a restart with another configuration leaves nothing of this one behind. When a stored connection already has the name of one of them, both stay connected and the log says so.
func (s *Service) UseConfig(ctx context.Context, c ConfigModels) error {
	if err := s.AddProvided(c.provided...); err != nil {
		return err
	}
	s.mu.Lock()
	s.fixed = c.defaults
	s.managed = s.managed || c.managed
	s.mu.Unlock()
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	for _, m := range all {
		if m.NameConflict {
			log.Warn().Str("model", m.Name).Str("id", m.ID).Msg("A model added in Marmot has the same name as one in the configuration. The name now means the one in the configuration, and what already uses the other keeps it; rename or delete the one added in Marmot")
		}
	}
	return nil
}
