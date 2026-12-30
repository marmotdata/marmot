package duckdb

import (
	"database/sql"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DuckDB names a key itself, from the table's name and both columns' names, so two keys can share a name: each must still say its own table, with each column once.
func TestDiscover_KeysWhoseGeneratedNamesAreEqual(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	for _, stmt := range []string{
		`CREATE TABLE people (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE staff (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE badges (holder INTEGER, FOREIGN KEY (holder) REFERENCES people (id), FOREIGN KEY (holder) REFERENCES staff (id))`,
		`CREATE TABLE ord (cust_id INTEGER REFERENCES people (id))`,
		`CREATE TABLE ord_cust (id INTEGER REFERENCES staff (id))`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}
	require.NoError(t, db.Close())

	result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"path": path})
	require.NoError(t, err)
	points := func(table string) []string {
		var out []string
		for _, a := range result.Assets {
			if *a.Name != table {
				continue
			}
			keys, _ := a.Metadata["foreign_keys"].([]tableKey)
			for _, k := range keys {
				for i := range k.Columns {
					out = append(out, k.Columns[i]+" -> "+k.ReferencedTable+"."+k.ReferencedColumns[i])
				}
			}
		}
		return out
	}
	t.Run("two keys on one column", func(t *testing.T) {
		assert.ElementsMatch(t, []string{"holder -> main.people.id", "holder -> main.staff.id"}, points("badges"))
	})
	t.Run("keys of two tables", func(t *testing.T) {
		assert.Equal(t, []string{"cust_id -> main.people.id"}, points("ord"))
		assert.Equal(t, []string{"id -> main.staff.id"}, points("ord_cust"))
	})
}
