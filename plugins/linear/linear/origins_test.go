package linear

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "task run 42", "chat_turn:42": "chat turn 42", "mcp_call:42": "MCP call 42"} {
		e := &engine{origin: origin}
		assert.Equal(t, "\n\nPosted by Marmot, "+by, e.footer(commentFooterPrefix))
		footer := e.footer(footerPrefix)
		assert.Equal(t, "\n\nCreated by Marmot, "+by, footer)
		text, ours := ownDescription("Body" + footer)
		assert.True(t, ours, origin)
		assert.Equal(t, "Body", text)
	}
	_, ours := ownDescription("Body\n\nCreated by Marmot, ada")
	assert.False(t, ours)
}
