package agent

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// The clients take a chat template's markers out of all they send, which must leave Marmot's own prompt and tools byte for byte as they are.
func TestThePromptAndToolsHoldNoMarker(t *testing.T) {
	cfg := actingConfig()
	for _, actions := range []*ActionsConfig{nil, cfg.Actions} {
		prompt := systemPrompt(actions)
		assert.Equal(t, prompt, llm.PlainMarkers(prompt))
	}
	opening := openingMessage(cfg, "ab12", "a map")
	assert.Equal(t, opening, llm.PlainMarkers(opening))
	var tools bytes.Buffer
	enc := json.NewEncoder(&tools)
	enc.SetEscapeHTML(false)
	require.NoError(t, enc.Encode(append(toolDefs(), actionToolDefs(cfg.Actions)...)))
	assert.Equal(t, tools.String(), llm.PlainMarkers(tools.String()))
}
