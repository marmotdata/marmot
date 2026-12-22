package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

// part is the text of one heading of a lineage answer, up to the next heading.
func part(t *testing.T, text, heading string) string {
	t.Helper()
	_, after, ok := strings.Cut(text, heading)
	require.True(t, ok, "no %q in:\n%s", heading, text)
	for _, next := range []string{"\nUPSTREAM", "\nDOWNSTREAM", "\nLINKED", "\nNext:"} {
		after, _, _ = strings.Cut(after, next)
	}
	return after
}

func TestLineageNamesEachRelation(t *testing.T) {
	orders := tableAsset(a1, "orders", "Table", "PostgreSQL")
	shop := tableAsset("db", "shop", "Database", "PostgreSQL")
	customers := tableAsset("c", "customers", "Table", "PostgreSQL")
	refunds := tableAsset("r", "refunds", "Table", "PostgreSQL")
	events := tableAsset("e", "order_events", "Topic", "Kafka")
	daily := tableAsset("d", "gmv_daily", "View", "PostgreSQL")
	board := tableAsset("b", "Sales", "Dashboard", "Metabase")
	tile := tableAsset("t", "Sales tile", "Tile", "Metabase")
	edge := func(from, to *asset.Asset, kind string) lineage.LineageEdge {
		return lineage.LineageEdge{Source: *from.MRN, Target: *to.MRN, Type: kind}
	}
	tc := readContext(&readAssets{assets: []*asset.Asset{orders}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{
			{Asset: shop, Depth: -1}, {Asset: refunds, Depth: -1}, {Asset: events, Depth: -1},
			{Asset: customers, Depth: 1}, {Asset: daily, Depth: 1}, {Asset: board, Depth: 2}, {Asset: tile, Depth: 3},
		}},
		edges: []lineage.LineageEdge{
			edge(shop, orders, "CONTAINS"), edge(shop, customers, "CONTAINS"), edge(refunds, orders, "FOREIGN_KEY"), edge(events, orders, "DIRECT"),
			edge(orders, customers, "FOREIGN_KEY"), edge(orders, daily, "VIEW_OF"), edge(daily, board, "FEEDS"), edge(board, tile, "CONTAINS"),
		},
	}

	text, out := must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: a1}))
	up := part(t, text, "UPSTREAM: these feed orders (1):")
	assert.Contains(t, up, "; order_events feeds orders")
	down := part(t, text, "DOWNSTREAM: orders feeds these (2):")
	assert.Contains(t, down, "; gmv_daily is a view of orders")
	assert.Contains(t, down, "2 hops: Sales (Dashboard)")
	assert.Contains(t, down, "; gmv_daily feeds Sales")
	assert.NotContains(t, down, "customers", "a table orders has a key to is not fed by orders")
	linked := part(t, text, "LINKED WITHOUT DATA FLOW: these neither feed orders nor are fed by it (4):")
	assert.Contains(t, linked, "; shop contains orders")
	assert.Contains(t, linked, "; orders has a foreign key to customers")
	assert.Contains(t, linked, "; refunds has a foreign key to orders")
	assert.Contains(t, linked, "; Sales contains Sales tile")

	flows := map[string]bool{}
	for _, n := range out.Nodes {
		flows[n.Name] = n.Flow
	}
	assert.Equal(t, map[string]bool{"shop": false, "refunds": false, "order_events": true, "customers": false, "gmv_daily": true, "Sales": true, "Sales tile": false}, flows)
}

func TestLineageSaysWhenLinksCarryNoData(t *testing.T) {
	orders := tableAsset(a1, "orders", "Table", "PostgreSQL")
	customers := tableAsset("c", "customers", "Table", "PostgreSQL")
	tc := readContext(&readAssets{assets: []*asset.Asset{orders}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: customers, Depth: 1}}},
		edges:       []lineage.LineageEdge{{Source: *orders.MRN, Target: *customers.MRN, Type: "FOREIGN_KEY"}},
	}
	text, _ := must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: a1, Direction: "downstream"}))
	assert.Contains(t, text, "DOWNSTREAM: orders is not recorded as feeding anything.")
	assert.NotContains(t, text, "UPSTREAM", "a side that was not asked for is not answered")
	assert.Contains(t, text, "; orders has a foreign key to customers")
}
