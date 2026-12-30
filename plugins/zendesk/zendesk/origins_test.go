package zendesk

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"task_run:42", "chat_turn:42", "mcp_call:42"} {
		assert.Equal(t, "\n\n[Posted by Marmot, "+origin+"]", (&engine{origin: origin}).footer())
	}
}
