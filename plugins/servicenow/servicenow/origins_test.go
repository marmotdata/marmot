package servicenow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"task_run:42", "chat_turn:42", "mcp_call:42"} {
		footer := (&engine{origin: origin}).footer()
		assert.Equal(t, "\n\n[Posted by Marmot, "+origin+"]", footer)
	}
}
