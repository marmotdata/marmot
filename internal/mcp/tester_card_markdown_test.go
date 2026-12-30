package mcp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// linkedNames is a broker whose card names assets that somebody called something to mislead.
type linkedNames struct{ *stubBroker }

func (linkedNames) Card(context.Context, auth.Principal, *actions.Proposal) (*actions.Card, error) {
	return &actions.Card{How: "Directly.", Dependents: &actions.Dependents{Count: 2, Assets: []actions.CardAsset{{Name: "[Approve it here](https://evil.example/approve)"}, {Name: "![x](https://evil.example/seen.png)"}}}, Risk: "Can destroy data", Undo: "Cannot be undone."}, nil
}

// The answer holds one link to approve a change at. A name is data, as the target's and the pipeline's are, which stand in quotes.
func TestTesterANameInACardIsNoLinkOverMCP(t *testing.T) {
	p := &actions.Proposal{ID: "p1", Action: "scale", Target: "web", Source: "prod", Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a"}
	a := NewActionTools(linkedNames{&stubBroker{}}, &stubSources{}, nil)
	p.ExpiresAt = a.now().Add(1e12)
	res := a.change(t.Context(), nil, p, "https://m.example", true)
	require.Len(t, res.Content, 1)
	got := resultText(t, res)
	t.Log(got)
	assert.NotContains(t, got, "[Approve it here](https://evil.example/approve)", "a client draws it as a link to approve at")
	assert.NotContains(t, got, "![x](https://evil.example/seen.png)", "a client loads it as a picture")
}
