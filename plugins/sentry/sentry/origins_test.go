package sentry

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"task_run:42", "chat_turn:42", "mcp_call:42"} {
		footer := (&engine{origin: origin}).footer()
		assert.Equal(t, "\n\n[Posted by Marmot, "+origin+"]", footer)
		text, ours := ownText("Rolled back." + footer)
		assert.True(t, ours, origin)
		assert.Equal(t, "Rolled back.", text)
	}
	for _, footer := range []string{"\n\n[Posted by Marmot, ada]", "\n\n[Posted by Marmot, chat_turn:]", "\n\n[Posted by Marmot, task_run:1 or so]"} {
		_, ours := ownText("Rolled back." + footer)
		assert.False(t, ours, footer)
	}
}
