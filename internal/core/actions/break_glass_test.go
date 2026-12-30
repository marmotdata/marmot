package actions

import (
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

const breakGlassScale = "break_glass_scale"

// newBreakGlass is a harness whose plugin also has a scale that goes round what manages its target.
func newBreakGlass(t *testing.T) *harness {
	h := newHarness(t)
	h.hub.mu.Lock()
	defer h.hub.mu.Unlock()
	spec := h.hub.served.Manifest[1]
	spec.Name, spec.Inverse, spec.Risk = breakGlassScale, breakGlassScale, pluginsdk.RiskDestructive
	h.hub.served.Manifest = append(h.hub.served.Manifest, spec)
	h.hub.served.ManifestDigest = pluginsdk.ManifestDigest(h.hub.served.Manifest)
	h.hub.served.Policy.Tools = append(h.hub.served.Policy.Tools, pluginserve.ToolSummary{Name: breakGlassScale, Approvals: 2})
	h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		params := map[string]any{"namespace": "payments", "name": "api", "replicas": int64(3)}
		return &pluginsdk.ToolResult{Target: target(call.Request), TargetKind: "kubernetes/deployment", Summary: "done", Undo: &pluginsdk.ToolRequest{Tool: call.Request.Tool, Params: params}}, verified(""), nil
	}
	return h
}

func (h *harness) breakGlass(name string) *Proposal {
	h.t.Helper()
	req := h.request(name, breakGlassScale)
	req.Params["replicas"] = float64(4)
	return h.propose(req)
}

func (h *harness) because(name, id, reason string) (*Proposal, error) {
	h.t.Helper()
	return h.ApproveWith(h.t.Context(), h.person(name), id, h.version(id), ApproveOptions{Reason: reason})
}

// broken is a break-glass change that ran.
func (h *harness) broken() *Proposal {
	h.t.Helper()
	p := h.breakGlass("bob")
	_, err := h.because("alice", p.ID, "Checkout is down")
	require.NoError(h.t, err)
	p, err = h.because("admin", p.ID, "")
	require.NoError(h.t, err)
	require.Equal(h.t, StatusSucceeded, p.Status, p.Error)
	return p
}

func TestGoingRoundWhatManagesATargetTakesAReasonAndLeavesAFollowUp(t *testing.T) {
	h := newBreakGlass(t)
	h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "argocd", "name": "payments"}}}, true)
	p := h.breakGlass("bob")
	assert.Equal(t, PathBreakGlass, p.Path)
	card, err := h.Card(t.Context(), h.principal("alice"), p)
	require.NoError(t, err)
	assert.Contains(t, card.How, "may put it back")
	assert.Equal(t, "Goes round what manages it", card.Risk)
	says, _ := WaitingSentence(p)
	assert.Contains(t, says, "Goes round what manages it")
	assert.NotContains(t, says, "destroy")

	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{NeedsReason}, can[p.ID].Approve.Needs)
	assert.False(t, can[p.ID].DontAskAgain.Allowed)
	assert.ErrorIs(t, can[p.ID].FollowUp.Err, ErrNoFollowUp)
	for _, nothing := range []string{"", "  \n ", "\u200b"} {
		_, err = h.because("alice", p.ID, nothing)
		require.ErrorIs(t, err, ErrReasonRequired)
	}
	assert.Empty(t, h.reload(p.ID).Approvals)

	_, err = h.because("alice", p.ID, "Checkout is down\nand nobody can merge")
	require.NoError(t, err)
	can, err = h.Can(t.Context(), h.signIn("admin", time.Minute), p.ID)
	require.NoError(t, err)
	h.clock = h.clock.Add(time.Second)
	assert.Empty(t, can[p.ID].Approve.Needs, "the second person reads the first one's reason")
	p, err = h.because("admin", p.ID, "")
	require.NoError(t, err)
	require.Equal(t, StatusSucceeded, p.Status, p.Error)
	assert.Equal(t, "Checkout is down and nobody can merge", p.Approvals[0].Reason)
	assert.Equal(t, "Checkout is down and nobody can merge", h.detail(p.ID, EventApproved)["reason"])
	assert.Equal(t, FollowUpOpen, p.FollowUp)
	assert.Contains(t, card.Lines(p), "Why alice approved it: Checkout is down and nobody can merge")
	assert.Contains(t, card.Lines(p), "Still to do: make the same change where its target is defined")

	open, n, err := h.List(t.Context(), h.principal("admin"), Filter{FollowUp: true})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	assert.Equal(t, p.ID, open[0].ID)
	_, err = h.FollowedUp(t.Context(), h.person("carol"), p.ID)
	require.ErrorIs(t, err, ErrNotFound, "it is not hers to know of")
	p, err = h.FollowedUp(t.Context(), h.person("bob"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, FollowUpDone, p.FollowUp)
	_, err = h.FollowedUp(t.Context(), h.person("bob"), p.ID)
	require.ErrorIs(t, err, ErrNoFollowUp)
	assert.Equal(t, []string{EventProposed, EventApprovalOpened, EventApproved, EventApproved, EventExecuting, EventSucceeded, EventFollowUpOpened, EventFollowUpDone}, kinds(h.events(p.ID)))
	h.logVerifies()
}

func TestAReasonCountsOnlyWhileItsPersonMayApprove(t *testing.T) {
	h := newBreakGlass(t)
	h.addUser("dora", "admin")
	p := h.breakGlass("bob")
	_, err := h.because("alice", p.ID, "Checkout is down")
	require.NoError(t, err)
	h.deactivate("alice")
	_, err = h.because("dora", p.ID, "")
	require.ErrorIs(t, err, ErrReasonRequired)
	_, err = h.because("dora", p.ID, "Still down")
	require.NoError(t, err)

	// Planned again, it is a new question
	p, err = h.Replan(t.Context(), h.person("admin"), p.ID)
	require.NoError(t, err)
	_, err = h.because("admin", p.ID, "")
	require.ErrorIs(t, err, ErrReasonRequired)
}

func TestAnUndoFollowsUpOnWhatItUndoes(t *testing.T) {
	undo := func(h *harness, id string) *Proposal {
		u, err := h.Undo(h.t.Context(), h.person("alice"), id)
		require.NoError(h.t, err)
		assert.Equal(h.t, PathBreakGlass, u.Path)
		_, err = h.because("alice", u.ID, "")
		require.ErrorIs(h.t, err, ErrReasonRequired)
		_, err = h.because("alice", u.ID, "It is over")
		require.NoError(h.t, err)
		u, err = h.because("admin", u.ID, "")
		require.NoError(h.t, err)
		require.Equal(h.t, StatusSucceeded, u.Status, u.Error)
		return u
	}
	t.Run("before anyone did", func(t *testing.T) {
		h := newBreakGlass(t)
		p := h.broken()
		assert.Empty(t, undo(h, p.ID).FollowUp, "the target is as it is defined again")
		assert.Equal(t, FollowUpDone, h.reload(p.ID).FollowUp)
		h.logVerifies()
	})
	t.Run("after somebody did", func(t *testing.T) {
		h := newBreakGlass(t)
		p := h.broken()
		_, err := h.FollowedUp(t.Context(), h.person("alice"), p.ID)
		require.NoError(t, err)
		assert.Equal(t, FollowUpOpen, undo(h, p.ID).FollowUp, "what defines the target has the change the undo took back")
		h.logVerifies()
	})
}

// The name alone makes nothing of a tool of a lower risk.
func TestAnOrdinaryToolIsNotBreakGlass(t *testing.T) {
	h := newBreakGlass(t)
	h.hub.respecify(breakGlassScale, func(s *pluginsdk.ToolSpec) { s.Risk = pluginsdk.RiskCostly })
	h.hub.policy(breakGlassScale, func(s *pluginserve.ToolSummary) { s.Approvals = 1 })
	assert.Equal(t, PathDirect, h.breakGlass("bob").Path)
	del := h.propose(h.request("bob", "delete_deployment"))
	assert.Equal(t, PathDirect, del.Path)
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), del.ID)
	require.NoError(t, err)
	assert.Empty(t, can[del.ID].Approve.Needs)
}
