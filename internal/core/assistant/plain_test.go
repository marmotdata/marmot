package assistant

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/marmotdocs"
)

// The clients take a chat template's markers out of all they send, which must leave Marmot's own prompt and tools byte for byte as they are.
func TestThePromptAndToolsHoldNoMarker(t *testing.T) {
	_, ops, err := Operations()
	require.NoError(t, err)
	docs, err := marmotdocs.Bundled()
	require.NoError(t, err)
	for _, d := range []*marmotdocs.Docs{nil, docs} {
		prompt := systemPrompt(ops, d, "https://marmot.example.com", "")
		assert.Equal(t, prompt, llm.PlainMarkers(prompt))
	}
	var tools bytes.Buffer
	enc := json.NewEncoder(&tools)
	enc.SetEscapeHTML(false)
	require.NoError(t, enc.Encode(ownTools(ops)))
	assert.Equal(t, tools.String(), llm.PlainMarkers(tools.String()))
}
