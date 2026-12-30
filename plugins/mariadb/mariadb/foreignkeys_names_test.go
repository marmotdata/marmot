package mariadb_test

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/marmotdata/marmot/plugins/mariadb/mariadb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two key names that differ only in an accent are equal to information_schema's collation, so ordering by name alone mixes their columns.
func TestDiscover_KeysWhoseNamesDifferInAnAccent(t *testing.T) {
	raw, dsn := queryDSNConfig(t)
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	drop := func() { _, _ = db.Exec("DROP TABLE IF EXISTS fk_accent_stock, fk_accent_bins") }
	drop()
	t.Cleanup(drop)
	for _, stmt := range []string{
		"CREATE TABLE fk_accent_bins (a INT, b INT, c INT, d INT, PRIMARY KEY (a, b), UNIQUE KEY cd (c, d))",
		"CREATE TABLE fk_accent_stock (x INT, y INT, CONSTRAINT fk_e FOREIGN KEY (x, y) REFERENCES fk_accent_bins (a, b), CONSTRAINT `fk_é` FOREIGN KEY (y, x) REFERENCES fk_accent_bins (c, d))",
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}

	result, err := (&mariadb.Source{}).Discover(t.Context(), raw)
	require.NoError(t, err)
	for _, a := range result.Assets {
		if *a.Name == "fk_accent_stock" {
			got, err := json.Marshal(a.Metadata["foreign_keys"])
			require.NoError(t, err)
			assert.JSONEq(t, `[
				{"name":"fk_e","columns":["x","y"],"referenced_table":"fk_accent_bins","referenced_columns":["a","b"]},
				{"name":"fk_é","columns":["y","x"],"referenced_table":"fk_accent_bins","referenced_columns":["c","d"]}
			]`, string(got))
			return
		}
	}
	t.Fatal("the table was not discovered")
}
