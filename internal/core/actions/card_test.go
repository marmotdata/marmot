package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

func (h *harness) card(p *Proposal) *Card {
	h.t.Helper()
	c, err := h.Card(h.t.Context(), h.principal("alice"), p)
	require.NoError(h.t, err)
	return c
}

func TestACardSaysWhatDependsOnTheTargetAndWhoOwnsIt(t *testing.T) {
	h := newHarness(t)
	api := h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "helm", "name": "api"}}}, true)
	for _, name := range []string{"f", "e", "d", "c", "b", "a"} {
		h.link(api, h.catalog("Service", "payments/"+name, nil, false), "DEPENDS_ON")
	}
	h.link(api, h.catalog("Pod", "payments/api-1", nil, true), "CONTAINS")
	h.exec(`INSERT INTO asset_owners (asset_id, user_id) SELECT id, $2 FROM assets WHERE mrn = $1`, api, h.users["carol"].ID)
	p := h.propose(h.request("bob", "scale"))

	c := h.card(p)
	assert.Equal(t, 6, c.Dependents.Count, "what it contains is a part of it and does not depend on it")
	assert.Equal(t, []string{
		"How: Directly, and whatever manages it may undo this.",
		"Known from the catalog: Helm (api) manages it",
		`Depends on it: 6 in all, "payments/a", "payments/b", "payments/c", "payments/d", "payments/e" and 1 more`,
		`Owner: "carol"`,
		"Risk: Can cost money or interrupt work",
		"Undo: Can be undone afterwards.",
	}, c.Lines(p))

	blind := auth.NewUserPrincipal(&user.User{ID: h.users["bob"].ID, Username: "bob", Active: true, Roles: []user.Role{{Name: "x", Permissions: []user.Permission{{ResourceType: "tool", Action: "use"}}}}})
	c, err := h.Card(t.Context(), blind, p)
	require.NoError(t, err)
	assert.Nil(t, c.Dependents)
	assert.Empty(t, c.Owners)
}

func TestACardDoesNotCallAnUnknownTargetFree(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	c := h.card(p)
	assert.Nil(t, c.Dependents)
	assert.Contains(t, c.How, "Marmot cannot tell which asset this is")
	for _, line := range c.Lines(p) {
		assert.NotContains(t, line, "nothing that Marmot knows of")
	}

	h.catalog("Deployment", "payments/api", nil, true)
	p = h.propose(h.request("bob", "scale"))
	c = h.card(p)
	assert.Equal(t, "Directly. The catalog names nothing that manages it.", c.How)
	assert.Contains(t, c.Lines(p), "Depends on it: nothing that Marmot knows of")
}

func TestACardSaysWhetherAChangeCanBePutBack(t *testing.T) {
	h := newHarness(t)
	assert.Equal(t, "Nothing to undo: it recovers by itself.", h.card(h.propose(h.request("bob", "rollout_restart"))).Undo)
	assert.Equal(t, "Cannot be undone.", h.card(h.propose(h.request("bob", "delete_deployment"))).Undo)

	p := h.propose(h.request("bob", "scale"))
	h.switches.set("scale", false)
	assert.Equal(t, "Can only be undone once scale is switched on for this pipeline.", h.card(p).Undo)
	h.switches.set("scale", true)
	done, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, "Can be undone afterwards.", h.card(done).Undo)
	_, err = h.Undo(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, "This change cannot be undone: an undo of it is already waiting.", h.card(h.reload(p.ID)).Undo)
}

func TestACardSaysWhatIsNotKnown(t *testing.T) {
	direct := &Proposal{Status: StatusPending, Path: PathDirect}
	c := &Card{How: howOf(direct), Risk: "Small change"}
	assert.Equal(t, []string{"How: " + howOf(direct), "Risk: Small change"}, c.Lines(direct), "How says it already")
	assert.Contains(t, howOf(direct), "Marmot cannot tell")

	round := &Proposal{Status: StatusPending, Path: PathBreakGlass}
	assert.Contains(t, (&Card{How: howOf(round)}).Lines(round), "Depends on it: Marmot cannot tell")

	var unread *Card
	assert.Equal(t, []string{"What manages it, what depends on it and whether it can be undone: Marmot cannot tell just now", "Risk: Can destroy data"}, unread.Lines(&Proposal{Status: StatusPending, Risk: 3}))

	of := &Proposal{Status: StatusSucceeded, ApprovalReason: "Read customers.email", Path: PathDirect, TargetMRN: "a", PathEvidence: []Evidence{{Says: "Flux manages it", About: "a"}, {Says: "Acme defines it", About: "b"}, {Says: "Helm manages it", About: "a"}}}
	lines := (&Card{Dependents: &Dependents{}}).Lines(of)
	assert.Contains(t, lines, "Known from the catalog: Flux manages it; Helm manages it")
	assert.Contains(t, lines, "Known from the catalog of b: Acme defines it")
	assert.NotContains(t, lines, "Needs approval because: Read customers.email", "nobody is asked any more")
	of.Status = StatusApproving
	assert.Contains(t, (&Card{}).Lines(of), "Needs approval because: Read customers.email")
}

func TestACardDoesNotNameAnOwnerWhoseAccountIsClosed(t *testing.T) {
	h := newHarness(t)
	api := h.catalog("Deployment", "payments/api", nil, true)
	h.exec(`INSERT INTO asset_owners (asset_id, user_id) SELECT id, $2 FROM assets WHERE mrn = $1`, api, h.users["carol"].ID)
	p := h.propose(h.request("bob", "scale"))
	h.exec(`UPDATE users SET active = false WHERE id = $1`, h.users["carol"].ID)
	assert.Empty(t, h.card(p).Owners)

	h.exec(`INSERT INTO asset_owners (asset_id, user_id) SELECT id, $2 FROM assets WHERE mrn = $1`, api, h.users["bob"].ID)
	assert.Contains(t, h.card(p).Lines(p), `Owner: "bob"`)
}
