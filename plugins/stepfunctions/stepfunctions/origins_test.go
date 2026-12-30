package stepfunctions

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExecutionNameTellsCallersApart(t *testing.T) {
	assert.Contains(t, executionName("task_run:42", "{}"), "marmot-42-")
	assert.Contains(t, executionName("chat_turn:42", "{}"), "marmot-chat_turn-42-")
	assert.Contains(t, executionName("mcp_call:42", "{}"), "marmot-mcp_call-42-")
}
