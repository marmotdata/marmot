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
