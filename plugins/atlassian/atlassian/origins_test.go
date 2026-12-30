package atlassian

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "task run 42", "chat_turn:42": "chat turn 42", "mcp_call:42": "MCP call 42"} {
		e := &engine{origin: origin}
		assert.Equal(t, "Posted by Marmot, "+by, e.issueFooter())
		assert.Equal(t, "Drafted by Marmot, "+by, e.draftFooter())
		assert.Equal(t, "Text", withoutFooter(adfStringToMarkdown(adfJSON(textToADF("Text", e.issueFooter()))), issueFooterPrefix))
	}
	assert.Equal(t, "Posted by Marmot, ada", withoutFooter("Posted by Marmot, ada", issueFooterPrefix), "a line nobody's tool wrote stays")
}
