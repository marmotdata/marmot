package datadog

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"task_run:42", "chat_turn:42", "mcp_call:42"} {
		footer := (&engine{origin: origin}).footer()
		assert.Equal(t, "\n\n[Set by Marmot, "+origin+"]", footer)
		text, ours := ownText("Rolled back." + footer)
		assert.True(t, ours, origin)
		assert.Equal(t, "Rolled back.", text)
	}
	for _, footer := range []string{"\n\n[Set by Marmot, ada]", "\n\n[Set by Marmot, chat_turn:]", "\n\n[Set by Marmot, task_run:1 or so]"} {
		_, ours := ownText("Rolled back." + footer)
		assert.False(t, ours, footer)
	}
}
