package pagerduty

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
		assert.Equal(t, "Upgrade", withoutWindowSuffix("Upgrade"+windowSuffix(origin)))
	}
	assert.Equal(t, "Upgrade (Marmot team)", withoutWindowSuffix("Upgrade (Marmot team)"))
	_, ours := ownText("Rolled back.\n\n[Posted by Marmot, ada]")
	assert.False(t, ours)
}
