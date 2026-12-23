package config

import "fmt"

// KnowledgeConfig is how Marmot keeps what a company knows.
type KnowledgeConfig struct {
	Suggestions SuggestionsConfig `mapstructure:"suggestions"`
}

// SuggestionsConfig is how Marmot suggests facts from what people tell it.
type SuggestionsConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// ConfirmDays is how many days a suggestion waits for a person before it is retired.
	ConfirmDays int `mapstructure:"confirm_days"`
}

// knowledgeSettings are the settings of the knowledge section with their defaults.
var knowledgeSettings = map[string]any{
	"knowledge.suggestions.enabled":      true,
	"knowledge.suggestions.confirm_days": 14,
}

func (c *KnowledgeConfig) check() error {
	if d := c.Suggestions.ConfirmDays; d < 1 || d > 365 {
		return fmt.Errorf("invalid knowledge.suggestions.confirm_days: must be 1 to 365")
	}
	return nil
}
