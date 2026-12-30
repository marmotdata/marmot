package slack

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "a Marmot task (run 42)", "chat_turn:42": "Ask Marmot (turn 42)", "mcp_call:42": "a Marmot MCP client (call 42)"} {
		elements := (&engine{origin: origin}).footer("")["elements"].([]any)
		assert.Equal(t, "Sent by "+by, elements[0].(map[string]any)["text"])
	}
}
