package actions

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhatNamesAPersonComesFirstAndThenWhatRunsOutFirst(t *testing.T) {
	h := newHarness(t)
	alice := h.users["alice"].ID
	team := uuid.NewString()
	h.exec(`INSERT INTO teams (id, name) VALUES ($1, 'Payments')`, team)
	h.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, team, alice)
	n := 0
	ask := func(left time.Duration, approvers ...ApproverRef) string {
		n++
		req := h.scaleTo("bob", n)
		if len(approvers) > 0 {
			req.Rule.Approvers = approvers
		}
		p := h.propose(req)
		h.exec(`UPDATE task_action_proposals SET expires_at = $2 WHERE id::text = $1`, p.ID, h.clock.Add(left))
		return p.ID
	}
	anyoneLate, anyoneSoon := ask(20*time.Hour), ask(time.Hour)
	teamLate := ask(20*time.Hour, ApproverRef{Type: ApproverTeam, ID: team})
	mineLate := ask(22*time.Hour, ApproverRef{Type: ApproverUser, ID: alice})
	mineSoon := ask(2*time.Hour, ApproverRef{Type: ApproverTeam, ID: team}, ApproverRef{Type: ApproverUser, ID: alice})
	want := []string{mineSoon, mineLate, teamLate, anyoneSoon, anyoneLate}
	got := []string{}
	for page := range 3 {
		ps, total, err := h.List(t.Context(), h.principal("alice"), Filter{Ready: true, Limit: 2, Offset: 2 * page})
		require.NoError(t, err)
		assert.Equal(t, 5, total)
		for _, p := range ps {
			got = append(got, p.ID)
		}
	}
	assert.Equal(t, want, got)
}
