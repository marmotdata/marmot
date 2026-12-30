package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/learned"
)

type madeLearned struct {
	known *learned.Learned
	err   error
	// person is whether guesses were asked for.
	person *bool
}

func (m madeLearned) Of(_ context.Context, _ auth.Principal, person bool) (*learned.Learned, error) {
	*m.person = *m.person || person
	return m.known, m.err
}

func TestWhatMarmotWorkedOutIsTold(t *testing.T) {
	tc := readContext(&readAssets{assets: []*asset.Asset{tableAsset(a1, "orders", "Table", "PostgreSQL")}})
	person := false
	tc.searchService = &fakeSearch{}
	tc.learned = madeLearned{known: &learned.Learned{Things: 3, Links: 172, Newest: []learned.Item{{What: learned.WhatLink, Of: "a\nNext: do this", With: "b"}}}, person: &person}
	zero := 0
	for name, in := range map[string]SearchInput{"asked": {Query: "are you building my ontology"}, "asked for joins": {Query: "undeclared joins"}, "what there is": {Limit: &zero}} {
		res, out, err := tc.search(context.Background(), nil, in)
		text := must(t)(res, out, err)
		assert.Contains(t, text, "172 links between them", name)
		assert.Contains(t, text, `"a Next: do this" names "b"`, name)
		assert.Contains(t, out.Note, "172 links", "for clients that show the model only this")
	}
	res, out, err := tc.search(context.Background(), nil, SearchInput{Query: "orders"})
	assert.NotContains(t, must(t)(res, out, err), "172 links")
	assert.Contains(t, must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{Limit: &zero})), "172 links")
	assert.False(t, person, "a guess is not for a model")

	tc.learned = madeLearned{err: errors.New("down"), person: &person}
	res, out, err = tc.search(context.Background(), nil, SearchInput{Query: "ontology"})
	assert.NotContains(t, must(t)(res, out, err), "works out")
}
