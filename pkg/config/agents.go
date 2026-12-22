package config

import "fmt"

// AgentsConfig is how the agents Marmot runs may work.
type AgentsConfig struct {
	// Enabled lets people create agents and lets agents run. Read it through Config.AgentsEnabled.
	Enabled bool `mapstructure:"enabled"`
	// MaxConcurrentRuns is how many runs may be under way at the same time, over all replicas.
	MaxConcurrentRuns int `mapstructure:"max_concurrent_runs"`
	// RetentionDays is how long finished runs are kept; 0 keeps them.
	RetentionDays int `mapstructure:"retention_days"`
	// TokensPerMonth caps the tokens all runs use in a calendar month, in UTC; 0 is no cap.
	TokensPerMonth int64 `mapstructure:"tokens_per_month"`
	// Defaults are the limits of a run whose agent sets none, and Ceilings the highest an agent may be given.
	Defaults AgentLimitsConfig `mapstructure:"defaults"`
	Ceilings AgentLimitsConfig `mapstructure:"ceilings"`
}

// AgentLimitsConfig bounds one run of an agent.
type AgentLimitsConfig struct {
	MaxSteps       int   `mapstructure:"max_steps"`
	MaxQueries     int   `mapstructure:"max_queries"`
	MaxRows        int   `mapstructure:"max_rows"`
	MaxTokens      int64 `mapstructure:"max_tokens"`
	TimeoutSeconds int   `mapstructure:"timeout_seconds"`
}

// agentSettings are the settings of the agents section with their defaults.
var agentSettings = map[string]any{
	"agents.enabled":                  true,
	"agents.max_concurrent_runs":      2,
	"agents.retention_days":           90,
	"agents.tokens_per_month":         0,
	"agents.defaults.max_steps":       25,
	"agents.defaults.max_queries":     20,
	"agents.defaults.max_rows":        200,
	"agents.defaults.max_tokens":      300000,
	"agents.defaults.timeout_seconds": 600,
	"agents.ceilings.max_steps":       50,
	"agents.ceilings.max_queries":     50,
	"agents.ceilings.max_rows":        1000,
	"agents.ceilings.max_tokens":      2000000,
	"agents.ceilings.timeout_seconds": 1800,
}

// AgentsEnabled reports whether agents run here. They read data only through governed queries, so they are off where queries are.
func (c *Config) AgentsEnabled() bool { return c.Agents.Enabled && c.Query.Enabled }

// check refuses values agents cannot run with, and lowers a default to its ceiling so that lowering a ceiling alone is enough.
func (c *AgentsConfig) check() error {
	if c.MaxConcurrentRuns < 1 {
		return fmt.Errorf("invalid agents.max_concurrent_runs: must be at least 1")
	}
	if c.RetentionDays < 0 {
		return fmt.Errorf("invalid agents.retention_days: must be 0, to keep every run, or more")
	}
	if c.TokensPerMonth < 0 {
		return fmt.Errorf("invalid agents.tokens_per_month: must be 0, for no cap, or more")
	}
	d, l := &c.Defaults, &c.Ceilings
	for _, f := range []struct {
		name         string
		def, ceiling *int
	}{
		{"max_steps", &d.MaxSteps, &l.MaxSteps},
		{"max_queries", &d.MaxQueries, &l.MaxQueries},
		{"max_rows", &d.MaxRows, &l.MaxRows},
		{"timeout_seconds", &d.TimeoutSeconds, &l.TimeoutSeconds},
	} {
		if err := checkLimit(f.name, f.def, f.ceiling); err != nil {
			return err
		}
	}
	return checkLimit("max_tokens", &d.MaxTokens, &l.MaxTokens)
}

func checkLimit[T int | int64](name string, def, ceiling *T) error {
	if *ceiling < 1 {
		return fmt.Errorf("invalid agents.ceilings.%s: must be at least 1", name)
	}
	if *def < 1 {
		return fmt.Errorf("invalid agents.defaults.%s: must be at least 1", name)
	}
	*def = min(*def, *ceiling)
	return nil
}
