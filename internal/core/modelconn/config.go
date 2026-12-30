package modelconn

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/pkg/config"
)

const (
	settingDefaultChat     = "models.defaults.chat"
	settingDefaultAgents   = "models.defaults.agents"
	settingDefaultPlanning = "models.defaults.planning"
	settingAllowed         = SensitiveDataKey + ".allowed"
	settingUntraced        = SensitiveDataKey + ".untraced"
	settingContinueOn      = SensitiveDataKey + ".continue_on"
	// envAPIKey is the variable that sets models.api_key.
	envAPIKey = "MARMOT_MODELS_API_KEY" //nolint:gosec // G101: the name of a variable, not a credential
)

// ConfigModels are the connections and defaults Marmot's configuration sets, checked and ready for UseConfig.
type ConfigModels struct {
	provided []Provided
	defaults Defaults
	managed  bool
	finding  bool
	rule     SensitiveData
	// undeclared are the connections that do not say where they run, with the key that would.
	undeclared []undeclared
}

type undeclared struct {
	connection Connection
	setting    string
}

// FromConfig checks the models section with the rules the API uses. An error names the entry and the field and never repeats a value that may be an API key, including one written where a file or variable name belongs.
func FromConfig(cfg config.ModelsConfig) (ConfigModels, error) {
	out := ConfigModels{managed: cfg.Managed, finding: cfg.FindLocal}
	add := func(where string, m config.ModelConfig) error {
		setting := where + ".location"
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
		if p.Connection.Location == "" && p.Connection.PrivateData != PrivateDataWithheld {
			out.undeclared = append(out.undeclared, undeclared{connection: p.Connection, setting: setting})
		}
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
		{settingDefaultPlanning, cfg.Defaults.Planning, &out.defaults.PlanningModelID},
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
	if err := out.setRule(cfg.SensitiveData); err != nil {
		return ConfigModels{}, err
	}
	return out, nil
}

// setRule checks what the configuration says of sensitive data.
func (c *ConfigModels) setRule(cfg config.SensitiveDataConfig) error {
	c.rule = SensitiveData{Allowed: strings.TrimSpace(cfg.Allowed), Untraced: strings.TrimSpace(cfg.Untraced)}
	if err := c.rule.check(); err != nil {
		return fmt.Errorf("%s.%w", SensitiveDataKey, err)
	}
	name := strings.TrimSpace(cfg.ContinueOn)
	if name == "" {
		return nil
	}
	for _, p := range c.provided {
		if !strings.EqualFold(p.Connection.Name, name) {
			continue
		}
		c.rule.ContinueOn = p.Connection.ID
		// Without allowed here the console decides it, and what does not fit then is said when it is read
		if c.rule.Allowed != "" && !c.rule.permitsSensitive(p.Connection) {
			return fmt.Errorf("%s: %s", settingContinueOn, continueOnNotAllowed)
		}
		return nil
	}
	return fmt.Errorf("%s: no model in the configuration has that name", settingContinueOn)
}

func fromConfig(m config.ModelConfig) (Provided, error) {
	key, source, err := configKey(m)
	if err != nil {
		return Provided{}, err
	}
	identity, err := configIdentity(m)
	if err != nil {
		return Provided{}, err
	}
	private := PrivateData(m.PrivateData)
	in := Input{
		Name: m.Name, Protocol: Protocol(strings.TrimSpace(m.Protocol)), BaseURL: m.BaseURL, Model: m.Model,
		ContextTokens: m.ContextTokens, MaxOutputTokens: m.MaxOutputTokens, Effort: m.Effort,
		InputPricePerMTok: m.InputPricePerMTok, OutputPricePerMTok: m.OutputPricePerMTok, APIKey: &key,
		CachedInputPricePerMTok: m.CachedInputPricePerMTok, Location: Location(m.Location), PrivateData: &private,
	}
	if err := normalise(&in); err != nil {
		return Provided{}, err
	}
	if identity != nil {
		if in.Protocol != ProtocolAnthropic {
			return Provided{}, invalid("protocol", "a workload identity signs in to Anthropic only, so choose anthropic or remove identity_token_path and the settings that go with it")
		}
		if !llm.AnthropicsOwn(in.BaseURL) {
			return Provided{}, invalid("base_url", "leave it out: a workload identity signs in to Anthropic's own API only, and its token is sent nowhere else")
		}
		in.BaseURL = ""
	}
	c := Connection{
		ID: configID(in.Name), Name: in.Name, Protocol: in.Protocol, BaseURL: in.BaseURL, Model: in.Model,
		ContextTokens: in.ContextTokens, MaxOutputTokens: in.MaxOutputTokens, Effort: in.Effort,
		InputPricePerMTok: in.InputPricePerMTok, OutputPricePerMTok: in.OutputPricePerMTok,
		CachedInputPricePerMTok: in.CachedInputPricePerMTok, Location: in.Location, PrivateData: *in.PrivateData,
		HasAPIKey: *in.APIKey != "", APIKeySource: source, WorkloadIdentity: identity, ReadOnly: true,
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

// The forms of the ids Anthropic gives. They are checked because they are shown, so a secret in the wrong place has to be refused.
var (
	federationRuleID   = regexp.MustCompile(`^fdrl_[A-Za-z0-9]+$`)
	organizationID     = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	serviceAccountID   = regexp.MustCompile(`^svac_[A-Za-z0-9]+$`)
	anthropicWorkspace = regexp.MustCompile(`^(wrkspc_[A-Za-z0-9]+|default)$`)
)

// configIdentity is the workload identity m signs in with, nil when it names none.
func configIdentity(m config.ModelConfig) (*WorkloadIdentity, error) {
	w := WorkloadIdentity{
		FederationRuleID: strings.TrimSpace(m.FederationRuleID), OrganizationID: strings.TrimSpace(m.OrganizationID),
		ServiceAccountID: strings.TrimSpace(m.ServiceAccountID), WorkspaceID: strings.TrimSpace(m.WorkspaceID),
		IdentityTokenPath: strings.TrimSpace(m.IdentityTokenPath),
	}
	if w == (WorkloadIdentity{}) {
		return nil, nil
	}
	for _, key := range []struct{ field, value string }{{"api_key", m.APIKey}, {"api_key_path", m.APIKeyPath}, {"api_key_env", m.APIKeyEnv}} {
		if key.value != "" {
			return nil, invalid(key.field, "set either an API key or a workload identity (identity_token_path and the settings that go with it), not both")
		}
	}
	for _, id := range []struct {
		field, value, form string
		valid              *regexp.Regexp
		optional           bool
	}{
		{"federation_rule_id", w.FederationRuleID, "fdrl_...", federationRuleID, false},
		{"organization_id", w.OrganizationID, "00000000-0000-0000-0000-000000000000", organizationID, false},
		{"service_account_id", w.ServiceAccountID, "svac_...", serviceAccountID, true},
		{"workspace_id", w.WorkspaceID, "wrkspc_...", anthropicWorkspace, true},
	} {
		switch {
		case id.value == "" && id.optional:
		case id.value == "":
			return nil, invalid(id.field, "a workload identity needs it, in the form "+id.form)
		case !id.valid.MatchString(id.value):
			return nil, invalid(id.field, "use the id from the Claude Console, in the form "+id.form)
		}
	}
	if w.IdentityTokenPath == "" {
		return nil, invalid("identity_token_path", "a workload identity needs the file that holds its identity token")
	}
	if _, err := llm.ReadIdentityToken(w.IdentityTokenPath); err != nil {
		var file *llm.FederationError
		if errors.As(err, &file) {
			return nil, invalid("identity_token_path", "the file "+file.File)
		}
		return nil, err
	}
	return &w, nil
}

// UseConfig lists the configuration's connections and applies its defaults and whether it alone may add models. All of it lives only in memory, so a restart with another configuration leaves nothing of this one behind. When a stored connection already has the name of one of them, both stay connected and the log says so.
func (s *Service) UseConfig(ctx context.Context, c ConfigModels) error {
	if err := s.AddProvided(c.provided...); err != nil {
		return err
	}
	s.mu.Lock()
	s.fixed = c.defaults
	s.managed = s.managed || c.managed
	s.finding = c.finding
	s.fixedRule = c.rule
	s.mu.Unlock()
	rule, err := s.sensitiveData(ctx)
	if err != nil {
		return err
	}
	for _, u := range c.undeclared {
		if rule.permitsSensitive(u.connection) {
			continue
		}
		suggested, why := SuggestLocation(u.connection.BaseURL, u.connection.Model)
		log.Warn().Str("model", u.connection.Name).Str("suggested", string(suggested)).Str("reason", why).Str("setting", u.setting).
			Msg("The configuration does not say where this model runs, so Marmot sends it no personal or confidential data, and answers and agents that need it stop unless another model takes over. Set its location to local, private or external")
	}
	c.warnOfIdentities()
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	for _, m := range all {
		if m.NameConflict {
			log.Warn().Str("model", m.Name).Str("id", m.ID).Msg("A model added in Marmot has the same name as one in the configuration. The name now means the one in the configuration, and what already uses the other keeps it; rename or delete the one added in Marmot")
		}
	}
	return s.warnOfRule(ctx)
}

// podToken is where Kubernetes puts a pod's token for the cluster's own API, below /var/run or /run.
const podToken = "/secrets/kubernetes.io/serviceaccount/token" //nolint:gosec // G101: a path, not a credential

// warnOfIdentities logs the workload identities Anthropic is likely to refuse.
func (c ConfigModels) warnOfIdentities() {
	first := map[string]Connection{}
	for _, p := range c.provided {
		w := p.Connection.WorkloadIdentity
		if w == nil {
			continue
		}
		path := filepath.Clean(w.IdentityTokenPath)
		if strings.HasSuffix(path, podToken) {
			log.Warn().Str("model", p.Connection.Name).Msg("This model signs in with the pod's token for the cluster's own API, which Anthropic should never be sent. Project a token of its own with the audience https://api.anthropic.com and set identity_token_path to it")
		}
		other, seen := first[path]
		if !seen {
			first[path] = p.Connection
			continue
		}
		a, b := *w, *other.WorkloadIdentity
		a.IdentityTokenPath, b.IdentityTokenPath = "", ""
		if a != b {
			log.Warn().Str("model", p.Connection.Name).Str("other", other.Name).Msg("These models share an identity token file but sign in with different settings. Anthropic takes each identity token once, so one of them is refused. Give each a token file of its own")
		}
	}
}

// warnOfRule logs what an administrator should know of the rule on sensitive data at start-up.
func (s *Service) warnOfRule(ctx context.Context) error {
	st, err := s.SensitiveDataState(ctx)
	if err != nil {
		return err
	}
	// Only an upgrade leaves a rule nobody chose that lets everything through
	if st.Allowed == AllowedAny && !st.Chosen {
		log.Warn().Msg("Sensitive data may go to every connected model, as before the upgrade. Choose where it may go in Settings > Models, or with " + settingAllowed)
	}
	if st.ContinueOnRemoved || st.ContinueOnNotAllowed {
		log.Warn().Str("id", st.ContinueOn).Bool("removed", st.ContinueOnRemoved).Msg("The model to continue on when another may not receive sensitive data cannot be used, because it is no longer connected or the rule does not let sensitive data go to it")
	}
	return nil
}
