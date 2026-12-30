package converse

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

func TestABareOutcomeNamesNobody(t *testing.T) {
	for _, status := range []string{actions.StatusExecuting, actions.StatusSucceeded, actions.StatusUndone, actions.StatusRejected, actions.StatusExpired, actions.StatusStale, actions.StatusRefused, actions.StatusFailed} {
		for _, flag := range []bool{false, true} {
			p := &actions.Proposal{Status: status, Cancelled: flag, OutcomeUnknown: flag, DecidedBy: "user:zelda", DecidedByName: "Zelda", UndoAskedBy: "Zelda", UndoAskedByID: "z", Error: "Zelda's disk", ExpiresAt: time.Now().Add(time.Hour)}
			p.Approvals = []actions.Approval{{Name: "Zelda", Username: "zelda"}}
			said := bareOutcome(p, time.Now())
			assert.NotEmpty(t, said, status)
			assert.NotContains(t, strings.ToLower(said), "zelda", status)
		}
	}
}

// The runner's answer to an undo can come after it was closed as unknown, and then says more. The message says so too.
func TestAnUndoAnsweredLateReplacesThatItMayHaveBeenMade(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol"))
	require.Empty(t, a.presses("carol", "Approve"))
	undo := a.proposes("bob", "scale")
	pass := func() {
		for range 2 {
			require.NoError(t, chatops.ReopenUndone(a.ctx, a.db, a.svc.now()))
			a.svc.refresh(a.ctx, "")
		}
	}
	says := func() string {
		var said []string
		for _, o := range a.platform.Screen() {
			if o.Card != nil {
				said = append(said, o.Card.Body)
			}
		}
		return strings.Join(said, "\n")
	}
	a.exec(`UPDATE task_action_proposals SET undo_of = $2, status = 'failed', error_code = 'outcome_unknown', updated_at = NOW() WHERE id = $1`, undo.ID, p.ID)
	pass()
	require.Contains(t, says(), actions.MayBeUndone)
	// What finish writes when the answer comes
	a.exec(`UPDATE task_action_proposals SET status = 'succeeded', error_code = '', updated_at = NOW() WHERE id = $1`, undo.ID)
	a.exec(`UPDATE task_action_proposals SET status = 'undone', undone_by = $2, updated_at = NOW() WHERE id = $1`, p.ID, undo.ID)
	pass()
	assert.Contains(t, says(), actions.WasUndone)
	assert.NotContains(t, says(), actions.MayBeUndone)
}
