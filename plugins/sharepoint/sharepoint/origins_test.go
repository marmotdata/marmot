package sharepoint

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSignatureNamesWhatAsked(t *testing.T) {
	for origin, by := range map[string]string{"task_run:42": "Marmot task run task_run:42", "chat_turn:42": "Marmot chat_turn:42", "mcp_call:42": "Marmot mcp_call:42"} {
		assert.Equal(t, "<p>Hi</p><p><em>Sent by "+by+"</em></p>", messageBody("Hi", origin))
	}
}
