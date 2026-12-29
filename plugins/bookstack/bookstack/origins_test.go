package bookstack

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "a Marmot task (run 42)", "chat_turn:42": "Ask Marmot (turn 42)", "mcp_call:42": "a Marmot MCP client (call 42)"} {
		assert.Equal(t, "_Created by "+by+"_", (&engine{origin: origin}).footer())
	}
}

func TestChangelogNamesWhatAsked(t *testing.T) {
	for origin, want := range map[string]string{"task_run:42": "Marmot task run 42", "chat_turn:42": "Ask Marmot (turn 42)", "mcp_call:42": "a Marmot MCP client (call 42)"} {
		assert.Equal(t, want, (&engine{origin: origin}).changelog())
	}
}
