package redshift

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForeignKeys_OfOneNameStayApart(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	f.set("analytics", "foreign_keys", colsKeys,
		[]any{"public", "orders", "fk", "customer_id", "crm", "people", "id", int64(1)},
		[]any{"public", "orders", "fk", "amount", "crm", "places", "id", int64(2)},
		[]any{"public", "dropped", "fk", "a", "crm", "places", "id", int64(3)},
	)
	res, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	assets := assetsByMRN(t, res)
	assert.NotContains(t, assets, "mrn://asset/table/redshift/analytics.public.dropped")
	assert.ElementsMatch(t, []tableKey{
		{Name: "fk", Columns: []string{"customer_id"}, ReferencedTable: "crm.people", ReferencedColumns: []string{"id"}},
		{Name: "fk", Columns: []string{"amount"}, ReferencedTable: "crm.places", ReferencedColumns: []string{"id"}},
	}, assets["mrn://asset/table/redshift/analytics.public.orders"].Metadata["foreign_keys"])
}

func TestForeignKeys_ACancelledRunFails(t *testing.T) {
	f := newFake()
	f.pendingPolls = 1
	seedWarehouse(f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.setResult("analytics", "foreign_keys", fakeResult{columns: colsKeys, onRun: func(*fakeRedshift) { cancel() }})
	_, err := f.source().Discover(ctx, clusterConfig(nil))
	require.ErrorIs(t, err, context.Canceled)
}

func TestForeignKeys_AskOncePerLocalDatabase(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	_, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	seen := map[string]int{}
	for _, m := range f.markers() {
		seen[m]++
	}
	assert.Equal(t, 1, seen["analytics/foreign_keys"])
}
