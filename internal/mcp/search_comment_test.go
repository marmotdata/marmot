package mcp

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/search"
)

func TestAHitFoundByItsCommentShowsIt(t *testing.T) {
	about := "PostgreSQL table public.inv_hdr"
	tc := &ToolContext{}
	found := func(comment string, description *string) string {
		return tc.hit(&search.Result{Type: search.ResultTypeAsset, ID: "a1", Name: "inv_hdr", Description: description, MatchedComment: comment}).Snippet
	}
	assert.Equal(t, "Invoices, one row each. PostgreSQL table public.inv_hdr", found("Invoices, one row each.", &about))
	assert.Equal(t, "Invoices, one row each", found("Invoices, one row each", nil))
	assert.Equal(t, about, found("", &about))
}
