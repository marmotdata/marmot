package smartsheet

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommentNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"chat_turn:42", "mcp_call:42"} {
		f := newFake(t)
		s := f.source()
		r := req(toolAddComment, map[string]any{"sheet_id": "3001", "body": "Root cause found."}, "")
		r.Origin = origin
		plan, err := s.PlanTool(context.Background(), toolConfig("3001"), r)
		require.NoError(t, err)
		r.Precondition = plan.Precondition
		_, err = s.ExecuteTool(context.Background(), toolConfig("3001"), r)
		require.NoError(t, err)
		require.Len(t, f.discussion, 1)
		assert.Contains(t, fmt.Sprint(f.discussion[0].Body), "Root cause found.\n\n[Posted by Marmot, "+origin+"]")
	}
}
