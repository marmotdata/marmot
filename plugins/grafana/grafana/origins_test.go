package grafana

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAnnotationNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "a Marmot task (run 42)", "chat_turn:42": "Ask Marmot (turn 42)", "mcp_call:42": "a Marmot MCP client (call 42)"} {
		footer := annotationFooter(origin)
		assert.Equal(t, "\n\nAdded by "+by, footer)
		text, ours := withoutFooter("Deployed" + footer)
		assert.True(t, ours, origin)
		assert.Equal(t, "Deployed", text)
	}
}

func TestSilenceNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "Marmot task run 42", "chat_turn:42": "Marmot chat_turn:42", "mcp_call:42": "Marmot mcp_call:42"} {
		assert.Equal(t, by, silencedBy(origin))
	}
}
