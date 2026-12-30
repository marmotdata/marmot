package asana

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"task_run:42", "chat_turn:42", "mcp_call:42"} {
		e := &engine{origin: origin}
		assert.Equal(t, "\n\n[Posted by Marmot, "+origin+"]", e.footer(commentFooterPrefix))
		footer := e.footer(createdFooterPrefix)
		assert.Equal(t, "\n\n[Created by Marmot, "+origin+"]", footer)
		notes, ours := ownNotes("Look into it." + footer)
		assert.True(t, ours, origin)
		assert.Equal(t, "Look into it.", notes)
	}
	for _, footer := range []string{"\n\n[Created by Marmot, ada]", "\n\n[Created by Marmot, chat_turn:]", "\n\n[Created by Marmot, task_run:1 or so]"} {
		_, ours := ownNotes("Look into it." + footer)
		assert.False(t, ours, footer)
	}
}
