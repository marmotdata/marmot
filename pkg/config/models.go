package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/viper"
)

// ModelConfig is one language model connection set in the configuration, with the same fields as the API's.
type ModelConfig struct {
	Name     string `mapstructure:"name"`
	Protocol string `mapstructure:"protocol"`
	BaseURL  string `mapstructure:"base_url"`
	Model    string `mapstructure:"model"`
	// APIKey is the key itself; at most one of APIKey, APIKeyPath and APIKeyEnv may be set.
	APIKey string `mapstructure:"api_key"`
	// APIKeyPath is a file that holds the key, such as a mounted secret, read once at startup.
	APIKeyPath string `mapstructure:"api_key_path"`
	// APIKeyEnv is the name of an environment variable that holds the key.
	APIKeyEnv string `mapstructure:"api_key_env"`
	// IdentityTokenPath, FederationRuleID and OrganizationID sign in to Anthropic with a workload identity instead of a key: all three or none. The file is read again for each sign-in.
	IdentityTokenPath string `mapstructure:"identity_token_path"`
	FederationRuleID  string `mapstructure:"federation_rule_id"`
	OrganizationID    string `mapstructure:"organization_id"`
	// ServiceAccountID and WorkspaceID go with them and may be left out when the federation rule settles them.
	ServiceAccountID   string   `mapstructure:"service_account_id"`
	WorkspaceID        string   `mapstructure:"workspace_id"`
	ContextTokens      int      `mapstructure:"context_tokens"`
	MaxOutputTokens    int      `mapstructure:"max_output_tokens"`
	Effort             string   `mapstructure:"effort"`
	InputPricePerMTok  *float64 `mapstructure:"input_price_per_mtok"`
	OutputPricePerMTok *float64 `mapstructure:"output_price_per_mtok"`
	// CachedInputPricePerMTok is what input tokens read from the prompt cache cost; without it they cost the input price.
	CachedInputPricePerMTok *float64 `mapstructure:"cached_input_price_per_mtok"`
	// Location is where the model runs: local, private or external. Left out it is not declared, which counts as external.
	Location string `mapstructure:"location"`
	// PrivateData says whether the model may be sent personal and confidential data: allowed or withheld. Left out, the location decides.
	PrivateData string `mapstructure:"private_data"`
}

// SensitiveDataConfig is where sensitive data may go. Each field that is set wins over the choice made in the console.
type SensitiveDataConfig struct {
	// Allowed is per_model, local_private, local or any.
	Allowed string `mapstructure:"allowed"`
	// Untraced says whether what cannot be traced to the catalog counts as sensitive: sensitive or allowed.
	Untraced string `mapstructure:"untraced"`
	// ContinueOn names the connection to go on with when the one in use may not receive something.
	ContinueOn string `mapstructure:"continue_on"`
}

// ModelsConfig is the language models set in the configuration rather than in the console. The fields of one connection may sit directly in the section, because an environment variable cannot name an entry of a list: MARMOT_MODELS_BASE_URL, MARMOT_MODELS_MODEL and so on set up one model with no file. The internal/core/modelconn package checks the values.
type ModelsConfig struct {
	ModelConfig `mapstructure:",squash"`
	Connections []ModelConfig `mapstructure:"connections"`
	// Managed lets only the configuration add models: the console and the API list them and refuse to add, change or delete any.
	Managed bool `mapstructure:"managed"`
	// FindLocal lets the console look for a model that already runs on Marmot's own machine while none is connected.
	FindLocal bool `mapstructure:"find_local"`
	// Defaults name connections of this section; one that is set wins over the choice made in the console.
	Defaults struct {
		Chat   string `mapstructure:"chat"`
		Agents string `mapstructure:"agents"`
		// Planning is the model that decides on changes in an agent's run; without it the run's own model does.
		Planning string `mapstructure:"planning"`
	} `mapstructure:"defaults"`
	SensitiveData SensitiveDataConfig `mapstructure:"sensitive_data"`
}

// APIKeyEnvNames are the environment variables the section names as holding an API key, whether or not the rest of an entry is valid or the variable is set.
func (c ModelsConfig) APIKeyEnvNames() []string {
	var names []string
	for _, m := range append([]ModelConfig{c.ModelConfig}, c.Connections...) {
		if m.APIKeyEnv != "" && !slices.Contains(names, m.APIKeyEnv) {
			names = append(names, m.APIKeyEnv)
		}
	}
	return names
}

// bindModelsEnv lets every field of the models section that is not part of the list come from the environment.
func bindModelsEnv(v *viper.Viper) {
	t := reflect.TypeFor[ModelConfig]()
	for i := range t.NumField() {
		_ = v.BindEnv("models." + t.Field(i).Tag.Get("mapstructure"))
	}
	_ = v.BindEnv("models.managed")
	_ = v.BindEnv("models.find_local")
	v.SetDefault("models.find_local", true)
	_ = v.BindEnv("models.defaults.chat")
	_ = v.BindEnv("models.defaults.agents")
	_ = v.BindEnv("models.defaults.planning")
	_ = v.BindEnv("models.sensitive_data.allowed")
	_ = v.BindEnv("models.sensitive_data.untraced")
	_ = v.BindEnv("models.sensitive_data.continue_on")
}

// checkModelsShape refuses a list or a section where the models section wants a single value, because the decoder's own error would print what it found there, which may be an API key.
func checkModelsShape(v *viper.Viper) error {
	return checkConnectionsShape(v, "models", "defaults", "sensitive_data")
}

// checkConnectionsShape is checkModelsShape for the section named root, which holds single values, a list named connections and the named groups of single values.
func checkConnectionsShape(v *viper.Viper, root string, groups ...string) error {
	section, err := fieldsOf(root, v.Get(root))
	if err != nil {
		return err
	}
	for key, value := range section {
		switch key := strings.ToLower(key); {
		case key == "connections":
			entries, ok := value.([]any)
			if !ok && value != nil {
				return fmt.Errorf("%s.connections: must be a list of connections", root)
			}
			for i, entry := range entries {
				where := fmt.Sprintf("%s.connections[%d]", root, i)
				fields, err := fieldsOf(where, entry)
				if err != nil {
					return err
				}
				if err := singleValues(where, fields); err != nil {
					return err
				}
			}
		case slices.Contains(groups, key):
			fields, err := fieldsOf(root+"."+key, value)
			if err != nil {
				return err
			}
			if err := singleValues(root+"."+key, fields); err != nil {
				return err
			}
		default:
			if err := singleValues(root, map[string]any{key: value}); err != nil {
				return err
			}
		}
	}
	return nil
}

func fieldsOf(where string, value any) (map[string]any, error) {
	if value == nil {
		return nil, nil
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: must be a section of named fields", where)
	}
	return fields, nil
}

func singleValues(where string, fields map[string]any) error {
	for key, value := range fields {
		switch reflect.ValueOf(value).Kind() {
		case reflect.Map, reflect.Slice:
			return fmt.Errorf("%s: %s: must be a single value", where, strings.ToLower(key))
		default:
		}
	}
	return nil
}
