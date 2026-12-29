package discord

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "a Marmot task (run 42)", "chat_turn:42": "Ask Marmot (turn 42)", "mcp_call:42": "a Marmot MCP client (call 42)"} {
		footer := (&engine{origin: origin}).footer()
		assert.Equal(t, "Sent by "+by+"", footer)
		assert.Equal(t, "Ping @ada", stripFooter(noMentions("Ping @ada")+"\n-# "+footer), origin)
	}
}
