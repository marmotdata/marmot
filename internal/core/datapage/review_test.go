package datapage

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// onceClass does something the first time a page is checked.
type onceClass struct{ do func() }

func (c *onceClass) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	if c.do != nil {
		c.do()
		c.do = nil
	}
	return sensitivity.Held{Class: sensitivity.Clean}
}

// A link that is being made while its owner is switched off is over for good, like one that was made before.
func TestReviewALinkMadeWhileItsOwnerLeavesStaysClosed(t *testing.T) {
	w := newWorld(t)
	p := w.make(t)
	require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
	set := func(active bool) {
		_, err := w.db.Exec(t.Context(), `UPDATE users SET active = $2 WHERE id = $1`, w.ana.ID(), active)
		require.NoError(t, err)
	}
	w.deps.Classifier = &onceClass{do: func() { set(false) }}
	token, err := w.MakeLink(t.Context(), w.ana, p.ID, 7)
	set(true)
	if err == nil {
		assert.ErrorIs(t, w.openLink(t, token), ErrNoLink)
	}
}
