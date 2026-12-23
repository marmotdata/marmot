package tasks

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// The clients take a chat template's markers out of all they send, which must leave Marmot's own prompt and tool byte for byte as they are.
func TestTheDraftPromptAndToolHoldNoMarker(t *testing.T) {
	assert.Equal(t, draftSystemPrompt, llm.PlainMarkers(draftSystemPrompt))
	assert.Equal(t, draftNudge, llm.PlainMarkers(draftNudge))
	var tool bytes.Buffer
	enc := json.NewEncoder(&tool)
	enc.SetEscapeHTML(false)
	require.NoError(t, enc.Encode(draftToolDef()))
	assert.Equal(t, tool.String(), llm.PlainMarkers(tool.String()))
}
