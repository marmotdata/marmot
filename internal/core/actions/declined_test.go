package actions

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// conversation returns an origin for each of n turns of one conversation.
func (h *harness) conversation(n int) []string {
	h.t.Helper()
	var conv string
	require.NoError(h.t, h.db.QueryRow(h.t.Context(), `INSERT INTO assistant_conversations (user_id, nonce) VALUES ($1, 'x') RETURNING id::text`, h.principal("alice").ID()).Scan(&conv))
	out := make([]string, n)
	for i := range out {
		var id string
		require.NoError(h.t, h.db.QueryRow(h.t.Context(), `INSERT INTO assistant_turns (conversation_id, user_id, model) VALUES ($1::uuid, $2, 'm') RETURNING id::text`, conv, h.principal("alice").ID()).Scan(&id))
		out[i] = Origin(OriginChatTurn, id)
	}
	return out
}

func TestADeclinedChangeIsNotAskedAboutAgainInItsConversation(t *testing.T) {
	h := newHarness(t)
	h.hub.plan = func(p *pluginsdk.ToolPlan) {
		p.Before, p.After = json.RawMessage(`{"replicas":3}`), json.RawMessage(`{"replicas":5}`)
	}
	turns := h.conversation(2)
	req := h.request("alice", "scale")
	req.Origin = turns[0]
	p := h.propose(req)
	_, err := h.Reject(t.Context(), h.person("admin"), p.ID, "Wait for the sale to end, ask jane@corp.example")
	require.NoError(t, err)

	req.Origin = turns[1]
	_, err = h.Propose(t.Context(), req)
	require.True(t, IsDeclined(err), "%v", err)
	assert.Contains(t, err.Error(), "Admin User declined this same change on ")
	assert.Contains(t, err.Error(), `"Wait for the sale to end, ask jane"`)

	other := req
	other.Origin = h.conversation(1)[0]
	assert.Equal(t, StatusPending, h.propose(other).Status, "another conversation is another request")

	// Something about the target is different
	h.hub.plan = func(p *pluginsdk.ToolPlan) {
		p.Before, p.After = json.RawMessage(`{"replicas":2}`), json.RawMessage(`{"replicas":5}`)
	}
	assert.Equal(t, StatusPending, h.propose(req).Status)
}

func TestWhatThePersonTookBackThemselvesCanBeAskedForAgainInChat(t *testing.T) {
	h := newHarness(t)
	turns := h.conversation(2)
	req := h.request("alice", "scale")
	req.Origin = turns[0]
	_, err := h.Reject(t.Context(), h.person("alice"), h.propose(req).ID, "")
	require.NoError(t, err)
	req.Origin = turns[1]
	assert.Equal(t, StatusPending, h.propose(req).Status)
}

func TestADeclineIsTakenBackByPlanningAgain(t *testing.T) {
	h := newHarness(t)
	turns := h.conversation(2)
	req := h.request("alice", "scale")
	req.Origin = turns[0]
	p := h.propose(req)
	_, err := h.Reject(t.Context(), h.person("admin"), p.ID, "no")
	require.NoError(t, err)
	p, err = h.Replan(t.Context(), h.person("admin"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusPending, p.Status)
	assert.Empty(t, p.Error)
	p, err = h.approve("admin", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, p.Status)
	req.Origin = turns[1]
	assert.Equal(t, StatusPending, h.propose(req).Status)

	// Whoever asked and may not decide it cannot take somebody else's no back
	bobs := h.propose(h.request("bob", "rollout_restart"))
	_, err = h.Reject(t.Context(), h.person("alice"), bobs.ID, "no")
	require.NoError(t, err)
	_, err = h.Replan(t.Context(), h.person("bob"), bobs.ID)
	require.ErrorIs(t, err, ErrNotAllowed)

	// What its asker took back is theirs to ask for again, and nobody else's to bring back
	mine := h.propose(h.request("alice", "rollout_restart"))
	_, err = h.Reject(t.Context(), h.person("alice"), mine.ID, "")
	require.NoError(t, err)
	_, err = h.Replan(t.Context(), h.person("admin"), mine.ID)
	require.ErrorIs(t, err, ErrNotPlannable)
}

func TestWhatAModelIsToldOfADecline(t *testing.T) {
	at := time.Now()
	by, why := WhoDeclined(&Proposal{DecidedByName: "jane@corp.example", Error: strings.Repeat("é", 400), DecidedAt: &at})
	assert.Equal(t, "jane", by)
	assert.Equal(t, strings.Repeat("é", 150)+" (cut short)", why)
	by, why = WhoDeclined(&Proposal{DecidedAt: &at})
	assert.Equal(t, "Someone", by)
	assert.Empty(t, why)
}

// The Kubernetes plugin writes the time of its plan on what it restarts.
func TestADeclinedRestartIsNotAskedAboutAgain(t *testing.T) {
	h := newHarness(t)
	n := 0
	h.hub.plan = func(p *pluginsdk.ToolPlan) {
		n++
		at := time.Date(2026, 12, 24, 9, n, 0, 0, time.UTC).Format(time.RFC3339)
		p.Before = json.RawMessage(`{}`)
		p.After = json.RawMessage(`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":"` + at + `"}}}}}`)
		p.Diff = `+ spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]: "` + at + "\"\n"
	}
	turns := h.conversation(2)
	a := h.request("alice", "rollout_restart")
	a.Origin = turns[0]
	b := a
	b.Origin = turns[1]
	_, err := h.Reject(t.Context(), h.person("admin"), h.propose(a).ID, "Not during the sale")
	require.NoError(t, err)
	_, err = h.Propose(t.Context(), b)
	assert.True(t, IsDeclined(err), "%v", err)
}

// Someone declines a change while whoever asked for it has it planned again.
func TestPlanAgainDoesNotOverturnADeclineThatCameMeanwhile(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "rollout_restart"))
	bob := h.person("bob")
	admin := h.person("admin")
	var once sync.Once
	h.hub.plan = func(*pluginsdk.ToolPlan) {
		once.Do(func() {
			_, err := h.Reject(t.Context(), admin, p.ID, "No, never this one")
			assert.NoError(t, err)
		})
	}
	_, err := h.Replan(t.Context(), bob, p.ID)
	now := h.reload(p.ID)
	require.ErrorIs(t, err, ErrClosed)
	assert.Equal(t, StatusRejected, now.Status, "bob, who may not approve, took back an administrator's no")
}
