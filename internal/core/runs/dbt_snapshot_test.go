package runs

import (
	"testing"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dbt files a snapshot as the warehouse's table, which the warehouse's own plugin files as well, under names as the warehouse stores them. The two are one asset whichever comes first.
func TestADbtSnapshotIsTheWarehousesTable(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		provider    string
		dbt, stored []string
	}{
		{"PostgreSQL", []string{"wh", "Snapshots", "Customers_Snap"}, []string{"wh", "Snapshots", "Customers_Snap"}},
		{"Snowflake", []string{"analytics", "snapshots", "customers_snap"}, []string{"ANALYTICS", "SNAPSHOTS", "CUSTOMERS_SNAP"}},
		{"BigQuery", []string{"my-project-1", "Snapshots", "Customers_Snap"}, []string{"my-project-1", "Snapshots", "Customers_Snap"}},
	} {
		for _, first := range []string{"dbt", "warehouse"} {
			t.Run(c.provider+" "+first+" first", func(t *testing.T) {
				env, db := newWrittenEnv(t)
				table := func(names []string, metadata map[string]any) []CreateAssetInput {
					at := mrn.Asset("Table", c.provider, names...).String()
					return []CreateAssetInput{{Name: names[2], MRN: &at, Type: "Table", Providers: []string{c.provider}, Metadata: metadata}}
				}
				dbt := func() { env.run(t, "shop", table(c.dbt, map[string]any{"resource_type": "snapshot"}), nil) }
				warehouse := func() { env.run(t, "warehouse", table(c.stored, map[string]any{"rows": "7"}), nil) }
				if first == "dbt" {
					dbt()
					warehouse()
				} else {
					warehouse()
					dbt()
				}
				var assets int
				require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM assets WHERE type = 'Table'`).Scan(&assets))
				assert.Equal(t, 1, assets)
				one := env.find(t, mrn.Asset("Table", c.provider, c.stored...).String())
				require.NotNil(t, one)
				assert.Equal(t, "snapshot", one.Metadata["resource_type"])
				assert.Equal(t, "7", one.Metadata["rows"])
				assert.Len(t, env.writers(t, one), 2)
			})
		}
	}
}
