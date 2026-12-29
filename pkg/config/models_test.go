package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fakeModelKey = "sk-not-a-real-key-7d1e"

func loadModels(t *testing.T, yaml string) (ModelsConfig, error) {
	t.Helper()
	previous := config
	t.Cleanup(func() { config = previous })
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	if err := loadConfig(path); err != nil {
		return ModelsConfig{}, err
	}
	return config.Models, nil
}

func TestModelsFromFile(t *testing.T) {
	m, err := loadModels(t, `
models:
  connections:
    - name: Local
      protocol: openai
      base_url: http://localhost:11434/v1
      model: gpt-oss:20b
      context_tokens: 32768
    - name: Claude
      protocol: anthropic
      model: claude-haiku-5-5
      context_tokens: 200000
      max_output_tokens: 4000
      effort: high
      input_price_per_mtok: 0
      output_price_per_mtok: 5.5
      cached_input_price_per_mtok: 0
      location: external
      api_key_env: ANTHROPIC_API_KEY
  defaults:
    chat: Claude
    agents: Local
    planning: Claude
  sensitive_data:
    allowed: any
    untraced: allowed
    continue_on: Local
`)
	require.NoError(t, err)
	zero, out := 0.0, 5.5
	assert.Equal(t, []ModelConfig{
		{Name: "Local", Protocol: "openai", BaseURL: "http://localhost:11434/v1", Model: "gpt-oss:20b", ContextTokens: 32768},
		{Name: "Claude", Protocol: "anthropic", Model: "claude-haiku-5-5", ContextTokens: 200000, MaxOutputTokens: 4000, Effort: "high", InputPricePerMTok: &zero, OutputPricePerMTok: &out, CachedInputPricePerMTok: &zero, Location: "external", APIKeyEnv: "ANTHROPIC_API_KEY"},
	}, m.Connections)
	assert.Equal(t, ModelConfig{}, m.ModelConfig)
	assert.Equal(t, "Claude", m.Defaults.Chat)
	assert.Equal(t, "Local", m.Defaults.Agents)
	assert.Equal(t, "Claude", m.Defaults.Planning)
	assert.Equal(t, SensitiveDataConfig{Allowed: "any", Untraced: "allowed", ContinueOn: "Local"}, m.SensitiveData)
}

// Someone running the container sets variables and has no file, so one model must need nothing else.
func TestOneModelFromTheEnvironmentAlone(t *testing.T) {
	for name, value := range map[string]string{
		"NAME": "Hosted", "PROTOCOL": "openai", "BASE_URL": "https://models.example.com/v1", "MODEL": "gpt-oss:120b",
		"CONTEXT_TOKENS": "131072", "MAX_OUTPUT_TOKENS": "4000", "EFFORT": "low", "INPUT_PRICE_PER_MTOK": "0.25", "OUTPUT_PRICE_PER_MTOK": "1",
		"API_KEY": fakeModelKey, "DEFAULTS_CHAT": "Hosted", "DEFAULTS_AGENTS": "hosted", "DEFAULTS_PLANNING": "HOSTED",
		"LOCATION": "private", "CACHED_INPUT_PRICE_PER_MTOK": "0.05",
		"SENSITIVE_DATA_ALLOWED": "local", "SENSITIVE_DATA_UNTRACED": "allowed", "SENSITIVE_DATA_CONTINUE_ON": "Hosted",
	} {
		t.Setenv("MARMOT_MODELS_"+name, value)
	}
	m, err := loadModels(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	in, out, cached := 0.25, 1.0, 0.05
	assert.Equal(t, ModelConfig{
		Name: "Hosted", Protocol: "openai", BaseURL: "https://models.example.com/v1", Model: "gpt-oss:120b", APIKey: fakeModelKey,
		ContextTokens: 131072, MaxOutputTokens: 4000, Effort: "low", InputPricePerMTok: &in, OutputPricePerMTok: &out,
		CachedInputPricePerMTok: &cached, Location: "private",
	}, m.ModelConfig)
	assert.Empty(t, m.Connections)
	assert.Equal(t, "Hosted", m.Defaults.Chat)
	assert.Equal(t, "hosted", m.Defaults.Agents)
	assert.Equal(t, "HOSTED", m.Defaults.Planning)
	assert.Equal(t, SensitiveDataConfig{Allowed: "local", Untraced: "allowed", ContinueOn: "Hosted"}, m.SensitiveData)
}

func TestTheEnvironmentAddsAModelToThoseInTheFile(t *testing.T) {
	t.Setenv("MARMOT_MODELS_NAME", "Hosted")
	t.Setenv("MARMOT_MODELS_API_KEY_PATH", "/run/secrets/model-key")
	t.Setenv("MARMOT_MODELS_API_KEY_ENV", "")
	m, err := loadModels(t, "models:\n  connections:\n    - name: Local\n")
	require.NoError(t, err)
	assert.Equal(t, ModelConfig{Name: "Hosted", APIKeyPath: "/run/secrets/model-key"}, m.ModelConfig)
	require.Len(t, m.Connections, 1)
	assert.Equal(t, "Local", m.Connections[0].Name)
}

// The decoder prints a value it cannot use, so a key nested by mistake must be caught before it.
func TestAMisplacedModelKeyIsNotPrinted(t *testing.T) {
	for yaml, want := range map[string]string{
		"models:\n  connections:\n    - name: Local\n    - name: Hosted\n      api_key:\n        value: " + fakeModelKey: "models.connections[1]: api_key",
		"models:\n  connections:\n    - name: Hosted\n      api_key: [" + fakeModelKey + "]\n":                           "models.connections[0]: api_key",
		"models:\n  connections:\n    - " + fakeModelKey + "\n":                                                          "models.connections[0]",
		"models:\n  connections: " + fakeModelKey + "\n":                                                                 "models.connections",
		"models:\n  connections:\n    api_key: " + fakeModelKey + "\n":                                                   "models.connections",
		"models:\n  api_key:\n    value: " + fakeModelKey + "\n":                                                         "models: api_key",
		"models:\n  defaults:\n    chat: [" + fakeModelKey + "]\n":                                                       "models.defaults: chat",
		"models:\n  sensitive_data:\n    continue_on: [" + fakeModelKey + "]\n":                                          "models.sensitive_data: continue_on",
		"models: [" + fakeModelKey + "]\n":                                                                               "models",
	} {
		_, err := loadModels(t, yaml)
		require.Error(t, err, yaml)
		assert.Contains(t, err.Error(), want)
		assert.NotContains(t, err.Error(), fakeModelKey)
	}
	for _, empty := range []string{"models:\n", "models:\n  connections:\n  defaults:\n", "models:\n  connections: []\n"} {
		m, err := loadModels(t, empty)
		require.NoError(t, err, empty)
		assert.Equal(t, ModelsConfig{FindLocal: true, Connections: m.Connections}, m)
		assert.Empty(t, m.Connections)
	}
}

func TestABadNumberNamesTheEntryAndField(t *testing.T) {
	_, err := loadModels(t, "models:\n  connections:\n    - name: Local\n      context_tokens: lots\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "models.connections[0].context_tokens")
}

// Helm renders a large number in the chart's values in exponent form.
func TestAContextWindowMayBeWrittenAsAnExponent(t *testing.T) {
	m, err := loadModels(t, "models:\n  connections:\n    - name: Claude\n      context_tokens: 1e+06\n")
	require.NoError(t, err)
	assert.Equal(t, 1000000, m.Connections[0].ContextTokens)
}

func TestAPIKeyEnvNamesIncludeEntriesThatAreNotValid(t *testing.T) {
	t.Setenv("MARMOT_MODELS_API_KEY_ENV", "FLAT_KEY")
	m, err := loadModels(t, "models:\n  connections:\n    - api_key_env: NOTHING_ELSE_SET\n    - name: Both\n      api_key_path: /key\n      api_key_env: BESIDE_A_PATH\n    - name: Again\n      api_key_env: FLAT_KEY\n    - name: None\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"FLAT_KEY", "NOTHING_ELSE_SET", "BESIDE_A_PATH"}, m.APIKeyEnvNames())
}

func TestModelsAreManagedFromTheFileOrTheEnvironment(t *testing.T) {
	m, err := loadModels(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.False(t, m.Managed)
	m, err = loadModels(t, "models:\n  managed: true\n")
	require.NoError(t, err)
	assert.True(t, m.Managed)
	assert.Equal(t, ModelConfig{}, m.ModelConfig)
	t.Setenv("MARMOT_MODELS_MANAGED", "true")
	m, err = loadModels(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.True(t, m.Managed)
}

func TestLookingForLocalModelsCanBeTurnedOff(t *testing.T) {
	m, err := loadModels(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.True(t, m.FindLocal)
	m, err = loadModels(t, "models:\n  find_local: false\n")
	require.NoError(t, err)
	assert.False(t, m.FindLocal)
	t.Setenv("MARMOT_MODELS_FIND_LOCAL", "false")
	m, err = loadModels(t, "models:\n  managed: false\n")
	require.NoError(t, err)
	assert.False(t, m.FindLocal)
}

func TestAWorkloadIdentityFromTheEnvironment(t *testing.T) {
	for name, value := range map[string]string{
		"IDENTITY_TOKEN_PATH": "/var/run/secrets/anthropic.com/token", "FEDERATION_RULE_ID": "fdrl_01abc", "ORGANIZATION_ID": "9b43825e-0000-0000-0000-000000000000",
		"SERVICE_ACCOUNT_ID": "svac_01abc", "WORKSPACE_ID": "wrkspc_01abc",
	} {
		t.Setenv("MARMOT_MODELS_"+name, value)
	}
	m, err := loadModels(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.Equal(t, ModelConfig{
		IdentityTokenPath: "/var/run/secrets/anthropic.com/token", FederationRuleID: "fdrl_01abc", OrganizationID: "9b43825e-0000-0000-0000-000000000000",
		ServiceAccountID: "svac_01abc", WorkspaceID: "wrkspc_01abc",
	}, m.ModelConfig)
}
