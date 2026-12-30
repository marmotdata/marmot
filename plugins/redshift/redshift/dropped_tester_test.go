package redshift

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The database goes right before each of the statements that are sent to it, and nothing of it may be left hanging.
func TestDroppedTesterADatabaseGoneAtEachStatement(t *testing.T) {
	markers := []string{"relations", "foreign_keys", "materialized_views", "view_definitions", "late_binding_columns", "external_schemas", "external_tables", "external_columns", "table_lineage"}
	for n, marker := range markers {
		t.Run(marker, func(t *testing.T) {
			f := newFake()
			seedWarehouse(f)
			for _, m := range markers[n:] {
				f.setResult("analytics", m, fakeResult{fail: `ERROR: database "analytics" does not exist`, onRun: func(f *fakeRedshift) {
					f.results["dev/databases"] = fakeResult{columns: colsDatabase, rows: [][]any{{"dev", "local"}, {"sales_share", "shared"}}}
				}})
			}
			res, err := f.source().Discover(context.Background(), clusterConfig(map[string]any{"table_lineage": true}))
			require.NoError(t, err)
			held := map[string]bool{}
			of := 0
			for _, a := range res.Assets {
				held[*a.MRN] = true
				if a.Metadata["database"] == "analytics" {
					of++
				}
			}
			for _, e := range res.Lineage {
				for _, m := range []string{e.Source, e.Target} {
					if strings.Contains(m, "/redshift/") || strings.Contains(m, "/Redshift/") {
						assert.True(t, held[m], "%s has an edge and no asset", m)
					}
				}
			}
			t.Logf("%d assets of the database that went", of)
			// Once everything but the query history was read, the database is catalogued as it was.
			assert.Equal(t, marker == "table_lineage", of > 0)
		})
	}
}

// The list read again fails, or is refused: the run fails as before.
func TestDroppedTesterAListThatCannotBeReadAgainFailsTheRun(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	f.setResult("analytics", "relations", fakeResult{fail: `ERROR: database "analytics" does not exist`, onRun: func(f *fakeRedshift) {
		f.results["dev/databases"] = fakeResult{fail: "ERROR: permission denied"}
	}})
	_, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.Error(t, err)
}
