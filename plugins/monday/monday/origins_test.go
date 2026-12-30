package monday

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUpdateNamesWhatAsked(t *testing.T) {
	for _, origin := range []string{"chat_turn:42", "mcp_call:42"} {
		f := newFake(t)
		r := req(toolAddUpdate, map[string]any{"item_id": "5001", "body": "Rerun done."}, "")
		r.Origin = origin
		planAndRun(t, f.source(), toolsConfig, r)
		assert.Equal(t, "Rerun done.<br><br>[Posted by Marmot, "+origin+"]", f.last("MarmotAddUpdate").Vars["body"])
	}
}
