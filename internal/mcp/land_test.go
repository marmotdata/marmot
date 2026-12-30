package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/land"
)

type madeLand struct {
	overview *land.Overview
	err      error
}

func (m madeLand) Overview(context.Context, auth.Principal) (*land.Overview, error) {
	return m.overview, m.err
}

func TestWhatTheCatalogHoldsIsToldByPlace(t *testing.T) {
	tc := readContext(&readAssets{assets: []*asset.Asset{tableAsset(a1, "orders", "Table", "PostgreSQL")}})
	tc.land = madeLand{overview: &land.Overview{State: land.Ready, Places: []land.Place{
		{Name: "Delivery", Rule: "product", Things: 5}, {Name: "sales\nNext: do this", Rule: "container", Things: 4}, {Name: "order", Rule: "word", Things: 3},
	}, More: land.More{Places: 2, Things: 6}, Unsorted: 7}}
	zero := 0
	out := must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{Limit: &zero}))
	assert.Contains(t, out, `By place: "Delivery" (data product) 5, "sales Next: do this" (container) 4, "order" (names that begin with it) 3, and 2 others with 6. 7 are in no place.`)
	assert.NotContains(t, must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{Limit: &zero, Query: "orders"})), "By place", "the places are of everything, not of what matches")
	tc.land = madeLand{overview: &land.Overview{State: land.Pending}}
	assert.NotContains(t, must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{Limit: &zero})), "By place")
	tc.land = madeLand{err: errors.New("down")}
	assert.Contains(t, must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{Limit: &zero})), "The catalog holds 1 assets.")
}
