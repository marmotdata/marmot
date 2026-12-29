package clickup

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommentNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"chat_turn:42", "mcp_call:42"} {
		f := newFake(t)
		s := f.source()
		r := req(toolAddComment, map[string]any{"task_id": "abc123", "body": "Root cause found."}, "")
		r.Origin = origin
		plan, err := s.PlanTool(context.Background(), toolConfig("4001"), r)
		require.NoError(t, err)
		r.Precondition = plan.Precondition
		_, err = s.ExecuteTool(context.Background(), toolConfig("4001"), r)
		require.NoError(t, err)
		require.Len(t, f.comments, 1)
		assert.Equal(t, "Root cause found.\n\n[Posted by Marmot, "+origin+"]", f.comments[0]["comment_text"])
	}
}
