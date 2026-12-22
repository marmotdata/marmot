package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadAgents(t *testing.T, yaml string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	if err := loadConfig(path); err != nil {
		return nil, err
	}
	return config, nil
}

var agentDefaults = AgentsConfig{
	Enabled: true, MaxConcurrentRuns: 2, RetentionDays: 90,
	Defaults: AgentLimitsConfig{MaxSteps: 25, MaxQueries: 20, MaxRows: 200, MaxTokens: 300000, TimeoutSeconds: 600},
	Ceilings: AgentLimitsConfig{MaxSteps: 50, MaxQueries: 50, MaxRows: 1000, MaxTokens: 2000000, TimeoutSeconds: 1800},
}

func TestAgentsHaveTheDocumentedDefaults(t *testing.T) {
	c, err := loadAgents(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.Equal(t, agentDefaults, c.Agents)
	assert.True(t, c.AgentsEnabled())

	c, err = loadAgents(t, "query:\n  enabled: false\n")
	require.NoError(t, err, "an instance without queries starts as it did before")
	assert.False(t, c.AgentsEnabled())
}

func TestAgentsAreSetInTheFileAndTheEnvironment(t *testing.T) {
	c, err := loadAgents(t, `
agents:
  max_concurrent_runs: 1
  tokens_per_month: 5000000
  defaults:
    max_tokens: 100000
  ceilings:
    max_tokens: 200000
    max_steps: 10
`)
	require.NoError(t, err)
	want := agentDefaults
	want.MaxConcurrentRuns, want.TokensPerMonth = 1, 5000000
	want.Defaults.MaxTokens, want.Ceilings.MaxTokens = 100000, 200000
	want.Defaults.MaxSteps, want.Ceilings.MaxSteps = 10, 10 // The default follows a ceiling lowered below it
	assert.Equal(t, want, c.Agents)

	for name, value := range map[string]string{
		"ENABLED": "false", "MAX_CONCURRENT_RUNS": "3", "RETENTION_DAYS": "0", "TOKENS_PER_MONTH": "7",
		"DEFAULTS_MAX_STEPS": "1", "DEFAULTS_MAX_QUERIES": "2", "DEFAULTS_MAX_ROWS": "3", "DEFAULTS_MAX_TOKENS": "4", "DEFAULTS_TIMEOUT_SECONDS": "5",
		"CEILINGS_MAX_STEPS": "11", "CEILINGS_MAX_QUERIES": "12", "CEILINGS_MAX_ROWS": "13", "CEILINGS_MAX_TOKENS": "14", "CEILINGS_TIMEOUT_SECONDS": "15",
	} {
		t.Setenv("MARMOT_AGENTS_"+name, value)
	}
	c, err = loadAgents(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.Equal(t, AgentsConfig{
		MaxConcurrentRuns: 3, TokensPerMonth: 7,
		Defaults: AgentLimitsConfig{MaxSteps: 1, MaxQueries: 2, MaxRows: 3, MaxTokens: 4, TimeoutSeconds: 5},
		Ceilings: AgentLimitsConfig{MaxSteps: 11, MaxQueries: 12, MaxRows: 13, MaxTokens: 14, TimeoutSeconds: 15},
	}, c.Agents)
	assert.False(t, c.AgentsEnabled())
}

func TestAgentsRefuseValuesTheyCannotRunWith(t *testing.T) {
	for yaml, names := range map[string]string{
		"max_concurrent_runs: 0":          "agents.max_concurrent_runs",
		"retention_days: -1":              "agents.retention_days",
		"tokens_per_month: -1":            "agents.tokens_per_month",
		"defaults: {max_steps: 0}":        "agents.defaults.max_steps",
		"defaults: {max_queries: -1}":     "agents.defaults.max_queries",
		"ceilings: {max_rows: 0}":         "agents.ceilings.max_rows",
		"ceilings: {max_tokens: 0}":       "agents.ceilings.max_tokens",
		"ceilings: {timeout_seconds: -5}": "agents.ceilings.timeout_seconds",
		"tokens_per_month: lots":          "agents.tokens_per_month",
	} {
		_, err := loadAgents(t, "agents:\n  "+yaml+"\n")
		assert.ErrorContains(t, err, names, yaml)
	}
}
