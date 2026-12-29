package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

func factOf(t *testing.T, c *Card, p *Proposal, label string) string {
	t.Helper()
	for _, f := range c.Facts(p) {
		if f.Label == label {
			return f.Text
		}
	}
	t.Fatalf("no fact %q in %v", label, c.Lines(p))
	return ""
}

// The console gets a list and a count, so an asset called like Marmot's own words is still one asset there. The words have to tell them apart too.
func TestTesterAnAssetsNameIsNotReadAsNothingDependingOnIt(t *testing.T) {
	for _, name := range []string{"nothing that Marmot knows of", "Marmot cannot tell"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			api := h.catalog("Deployment", "payments/api", nil, true)
			p := h.propose(h.request("bob", "scale"))
			none := factOf(t, h.card(p), p, "Depends on it")
			require.Equal(t, "nothing that Marmot knows of", none)
			h.link(api, h.catalog("Service", name, nil, false), "DEPENDS_ON")
			c := h.card(p)
			require.Equal(t, 1, c.Dependents.Count)
			got := factOf(t, c, p, "Depends on it")
			assert.NotEqual(t, none, got, "one asset depends on it")
			assert.NotEqual(t, "Marmot cannot tell", got, "one asset depends on it")
		})
	}
}

// One asset called "b and 40 more" is one asset.
func TestTesterAnAssetsNameIsNotReadAsACount(t *testing.T) {
	p := &Proposal{Status: StatusPending, Path: PathDirect, TargetMRN: "a"}
	one := &Card{Dependents: &Dependents{Count: 1, Assets: []CardAsset{{Name: "b, c and 40 more"}}}}
	many := &Card{Dependents: &Dependents{Count: 42, Assets: []CardAsset{{Name: "b"}, {Name: "c"}}}}
	assert.NotEqual(t, factOf(t, many, p, "Depends on it"), factOf(t, one, p, "Depends on it"))
}

// What is kept from someone is not what Marmot cannot tell: of a direct change it says so, and of the other ways it has to as well.
func TestTesterWhatIsKeptBackIsNotCalledUnknown(t *testing.T) {
	h := newBreakGlass(t)
	api := h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "argocd", "name": "payments"}}}, true)
	h.link(api, h.catalog("Service", "payments/checkout", nil, false), "DEPENDS_ON")
	p := h.breakGlass("bob")
	require.Equal(t, PathBreakGlass, p.Path)
	assert.Contains(t, factOf(t, h.card(p), p, "Depends on it"), "payments/checkout", "Marmot can tell")

	blind := auth.NewUserPrincipal(&user.User{ID: h.users["bob"].ID, Username: "bob", Active: true, Roles: []user.Role{{Name: "x", Permissions: []user.Permission{{ResourceType: "tool", Action: "use"}}}}})
	seen, err := h.Get(t.Context(), blind, p.ID)
	require.NoError(t, err)
	c, err := h.Card(t.Context(), blind, seen)
	require.NoError(t, err)
	for _, line := range c.Lines(seen) {
		assert.NotContains(t, line, "checkout")
		assert.NotContains(t, line, "Marmot cannot tell", "it can, and does not say so to them")
	}
}
