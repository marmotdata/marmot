package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSuggestionsAreSetInTheFileAndTheEnvironment(t *testing.T) {
	c, err := loadAgents(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.Equal(t, SuggestionsConfig{Enabled: true, ConfirmDays: 14}, c.Knowledge.Suggestions)

	c, err = loadAgents(t, "knowledge:\n  suggestions:\n    enabled: false\n    confirm_days: 30\n")
	require.NoError(t, err)
	assert.Equal(t, SuggestionsConfig{ConfirmDays: 30}, c.Knowledge.Suggestions)

	t.Setenv("MARMOT_KNOWLEDGE_SUGGESTIONS_CONFIRM_DAYS", "7")
	c, err = loadAgents(t, "logging:\n  level: info\n")
	require.NoError(t, err)
	assert.Equal(t, 7, c.Knowledge.Suggestions.ConfirmDays)

	t.Setenv("MARMOT_KNOWLEDGE_SUGGESTIONS_CONFIRM_DAYS", "0")
	_, err = loadAgents(t, "logging:\n  level: info\n")
	assert.ErrorContains(t, err, "knowledge.suggestions.confirm_days")
}
