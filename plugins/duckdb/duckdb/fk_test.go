package duckdb

import (
	"context"
	"database/sql"
	"path/filepath"
	"sort"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiscoverForeignKeys checks each foreign key yields an edge from the referencing table to the referenced one, including a key inside a non-default schema.
func TestDiscoverForeignKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	defer db.Close()

	for _, stmt := range []string{
		`CREATE SCHEMA inventory`,
		`CREATE TABLE main.customers (id INTEGER PRIMARY KEY, email VARCHAR)`,
		`CREATE TABLE main.orders (id INTEGER PRIMARY KEY, customer_id INTEGER REFERENCES main.customers (id))`,
		`CREATE TABLE inventory.products (sku VARCHAR PRIMARY KEY)`,
		`CREATE TABLE inventory.stock (sku VARCHAR REFERENCES inventory.products (sku), warehouse VARCHAR)`,
		`CREATE TABLE inventory.shifts (slot INTEGER, site INTEGER, previous_slot INTEGER, PRIMARY KEY (site, slot), FOREIGN KEY (site, previous_slot) REFERENCES inventory.shifts (site, slot))`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}

	s := &Source{}
	_, err = s.Validate(pluginsdk.RawConfig{"path": path})
	require.NoError(t, err)
	s.database = databaseName(path)
	s.db = db

	edges, keys, err := s.discoverForeignKeys(context.Background())
	require.NoError(t, err)

	var got []string
	for _, e := range edges {
		assert.Equal(t, "FOREIGN_KEY", e.Type)
		got = append(got, e.Source+" -> "+e.Target)
	}
	sort.Strings(got)
	want := []string{
		s.tableMRN("Table", "inventory", "stock") + " -> " + s.tableMRN("Table", "inventory", "products"),
		s.tableMRN("Table", "main", "orders") + " -> " + s.tableMRN("Table", "main", "customers"),
	}
	assert.Equal(t, want, got)

	assert.Equal(t, tableKeys{
		s.tableMRN("Table", "inventory", "stock"): {
			{Name: "stock_sku_sku_fkey", Columns: []string{"sku"}, ReferencedTable: "inventory.products", ReferencedColumns: []string{"sku"}},
		},
		s.tableMRN("Table", "main", "orders"): {
			{Name: "orders_customer_id_id_fkey", Columns: []string{"customer_id"}, ReferencedTable: "main.customers", ReferencedColumns: []string{"id"}},
		},
		s.tableMRN("Table", "inventory", "shifts"): {
			{Name: "shifts_site_previous_slot_site_slot_fkey", Columns: []string{"site", "previous_slot"}, ReferencedTable: "inventory.shifts", ReferencedColumns: []string{"site", "slot"}},
		},
	}, keys)
}
