package trello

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
		r := req(toolAddComment, map[string]any{"card_id": cardOne, "text": "Root cause found."}, "")
		r.Origin = origin
		plan, err := s.PlanTool(context.Background(), toolsConfig(f), r)
		require.NoError(t, err)
		r.Precondition = plan.Precondition
		_, err = s.ExecuteTool(context.Background(), toolsConfig(f), r)
		require.NoError(t, err)
		assert.Equal(t, []string{"Root cause found.\n\n[Posted by Marmot, " + origin + "]"}, f.comments)
	}
}
