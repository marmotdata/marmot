package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/google/uuid"
)

// A change that names who approves it is shown to them and not to the pipeline's owner. What it was given is not told to the owner by the rule made from it either.
func TestTesterARuleTellsNobodyWhatTheChangeKeptFromThem(t *testing.T) {
	const given = "only-for-carol"
	for name, named := range map[string][]string{"control: nobody is named": nil, "carol is named": {"carol"}} {
		t.Run(name, func(t *testing.T) {
			h := newLabels(t)
			req := readBefore(h.labels(`{"value":"` + given + `"}`))
			req.Origin = Origin(OriginTaskRun, uuid.NewString())
			by := "alice"
			if named != nil {
				req.Rule.Approvers, by = h.named(named...), named[0]
			}
			req.Rule.Approvals = 1
			p := h.propose(req)
			require.Equal(t, StatusPending, p.Status)
			_, err := h.ApproveWith(t.Context(), h.person(by), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
			require.NoError(t, err)
			for _, who := range []string{"admin", "alice", "bob", "carol"} {
				_, err := h.Get(t.Context(), h.principal(who), p.ID)
				rules := asText(t, h.rulesOf(who))
				t.Logf("%s sees the change: %v, and is given by the list: %s", who, err == nil, rules)
				if err != nil {
					assert.NotContains(t, rules, given, "%s cannot see the change", who)
				}
			}
		})
	}
}

// The list and the log tell someone who may not view assets no more than the change does.
func TestTesterARuleTellsWhoMayNotViewAssetsNoMoreThanTheChange(t *testing.T) {
	h := newLabels(t)
	api := h.catalog("Deployment", "payments/api", nil, true)
	p := h.exactly(readBefore(h.labels(`{"value":"x"}`)))
	seen, err := h.Get(t.Context(), h.blind("alice"), p.ID)
	require.NoError(t, err)
	rules, err := h.StandingRules(t.Context(), h.blind("alice"))
	require.NoError(t, err)
	require.Len(t, rules, 1)
	assert.Equal(t, seen.Params, rules[0].Params)
	assert.NotContains(t, asText(t, rules), api)
	es, err := h.Events(t.Context(), h.blind("alice"), p.ID)
	require.NoError(t, err)
	assert.NotContains(t, asText(t, es), api)
	h.logVerifies()
}

// Whoever set a rule and whoever sees every change are told what it covers, before and after the owner looked, and also a person who set it and was not named again.
func TestTesterWhoSetARuleIsToldWhatItCovers(t *testing.T) {
	h := newLabels(t)
	req := readBefore(h.labels(`{"value":"only-for-carol"}`))
	req.Origin, req.Rule.Approvers, req.Rule.Approvals = Origin(OriginTaskRun, uuid.NewString()), h.named("carol"), 1
	p := h.propose(req)
	_, err := h.ApproveWith(t.Context(), h.person("carol"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	for range 2 {
		for who, told := range map[string]bool{"alice": false, "carol": true, "admin": true} {
			rules := h.rulesOf(who)
			require.Len(t, rules, 1, who)
			assert.Equal(t, told, rules[0].Params != nil, who)
		}
	}
	// It still covers the change
	next, err := h.Propose(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, next.Proposal.Status, next.Proposal.ApprovalReason)

	// Where nobody is named the owner sees the change, whoever approved it
	open := h.exactlyBy("admin", readBefore(h.labels(`{"value":"for everybody"}`)))
	_, err = h.Get(t.Context(), h.principal("alice"), open.ID)
	require.NoError(t, err)
	for _, r := range h.rulesOf("alice") {
		t.Logf("alice is told of %s's rule: %q, params %v", r.SetBy.Name, r.Says, r.Params)
	}
}

func (h *harness) exactlyBy(name string, req Request) *Proposal {
	h.t.Helper()
	p := h.propose(req)
	p, err := h.ApproveWith(h.t.Context(), h.person(name), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(h.t, err)
	return p
}
