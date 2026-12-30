package redshift

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestADatabaseDroppedMeanwhileIsLeftOutAndOneThatCannotBeReadFailsTheRun(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	f.setResult("analytics", "materialized_views", fakeResult{fail: `ERROR: database "analytics" does not exist`})
	_, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.Error(t, err, "Redshift still lists the database")

	f = newFake()
	seedWarehouse(f)
	f.setResult("analytics", "relations", fakeResult{columns: colsRels, onRun: func(f *fakeRedshift) {
		f.results["dev/databases"] = fakeResult{columns: colsDatabase, rows: [][]any{{"dev", "local"}, {"sales_share", "shared"}}}
		f.results["analytics/materialized_views"] = fakeResult{fail: `ERROR: database "analytics" does not exist`}
	}})
	res, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	var names []string
	for _, a := range res.Assets {
		names = append(names, *a.Name)
		assert.NotEqual(t, "analytics", a.Metadata["database"])
	}
	assert.ElementsMatch(t, []string{"analytics-prod", "dev", "sales_share", "products"}, names)
	for _, e := range res.Lineage {
		assert.NotContains(t, e.Target, "/analytics")
	}
}

func TestAViewDroppedMeanwhileIsReadPast(t *testing.T) {
	asked := func(f *fakeRedshift) (n int) {
		for _, m := range f.markers() {
			if m == "analytics/view_definitions" {
				n++
			}
		}
		return n
	}
	f := newFake()
	seedWarehouse(f)
	rest := f.results["analytics/view_definitions"]
	f.setResult("analytics", "view_definitions", fakeResult{fail: "ERROR: could not open relation with OID 100200", onRun: func(f *fakeRedshift) {
		f.results["analytics/view_definitions"] = rest
	}})
	res, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 1+3+7, "everything else is there")
	assert.Equal(t, 2, asked(f))

	for fail, times := range map[string]int{"ERROR: could not open relation with OID 100200": 3, "ERROR: permission denied for relation pg_views": 1} {
		f := newFake()
		seedWarehouse(f)
		f.setResult("analytics", "view_definitions", fakeResult{fail: fail})
		_, err := f.source().Discover(context.Background(), clusterConfig(nil))
		require.Error(t, err, fail)
		assert.Equal(t, times, asked(f), fail)
	}
}
