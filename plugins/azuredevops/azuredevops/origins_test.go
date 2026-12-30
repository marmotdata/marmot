package azuredevops

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterCallsNoOtherCallerATaskRun(t *testing.T) {
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	for origin, isRun := range map[string]bool{"task_run:" + id: true, "chat_turn:" + id: false, "mcp_call:" + id: false} {
		assert.Equal(t, isRun, strings.Contains(footer("Posted", "https://marmot.example.com", origin), "task run"), origin)
	}
}
