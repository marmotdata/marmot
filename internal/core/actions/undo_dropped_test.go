package actions

import (
	"fmt"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// An undo dropped for a credential must say so, however much the plugin says besides, and when someone asks for it.
func TestADroppedUndoIsReportedFirstAndWhenAskedFor(t *testing.T) {
	const why = pluginserve.UndoDroppedWarning
	h := newHarness(t)
	h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		res, r, err := h.hub.done(call)
		res.Undo = nil
		for i := range 20 {
			res.Warnings = append(res.Warnings, fmt.Sprint("warning ", i))
		}
		res.Warnings = append(res.Warnings, why)
		return res, r, err
	}
	p := h.propose(h.request("bob", "scale"))
	got, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	require.Equal(t, StatusSucceeded, got.Status)
	assert.Equal(t, why, got.Result.Warnings[0])
	assert.Contains(t, got.Result.Warnings[20], "1 more warnings")
	_, err = h.Undo(t.Context(), h.person("alice"), p.ID)
	require.ErrorIs(t, err, ErrNotUndoable)
	assert.ErrorContains(t, err, why)
}
