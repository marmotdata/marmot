package mediawiki

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSummaryNamesWhatAsked(t *testing.T) {
	for origin, want := range map[string]string{"task_run:42": "Tidy up (Marmot task run task_run:42)", "chat_turn:42": "Tidy up (Marmot chat_turn:42)", "mcp_call:42": "Tidy up (Marmot mcp_call:42)"} {
		assert.Equal(t, want, (&engine{origin: origin}).summary("Tidy up", "Edit"))
	}
}
