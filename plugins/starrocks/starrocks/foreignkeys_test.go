package starrocks

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSetForeignKeys_BoundsWhatOneTableLists(t *testing.T) {
	var keys []tableKey
	for i := range maxForeignKeys + 3 {
		keys = append(keys, tableKey{Columns: []string{"c"}, ReferencedTable: fmt.Sprintf("t%02d", i), ReferencedColumns: []string{"id"}})
	}
	metadata := map[string]any{}
	setForeignKeys(metadata, keys)
	assert.Len(t, metadata["foreign_keys"], maxForeignKeys)
	assert.Equal(t, maxForeignKeys+3, metadata["foreign_key_count"])

	metadata = map[string]any{}
	setForeignKeys(metadata, keys[:1])
	assert.Equal(t, map[string]any{"foreign_keys": keys[:1]}, metadata)
	metadata = map[string]any{}
	setForeignKeys(metadata, nil)
	assert.Empty(t, metadata, "a table without keys says nothing about them")
}

func TestTableKey_NamesADatabaseOrCatalogOnlyWhenItIsAnother(t *testing.T) {
	keys := parseForeignKeys("(a, b) REFERENCES default_catalog.shop.bins(x, y); (c) REFERENCES crm.people(id); (d) REFERENCES lake.crm.people(id); (e) REFERENCES bins(id)")
	var got []tableKey
	for _, k := range keys {
		got = append(got, k.tableKey("default_catalog", "shop"))
	}
	assert.Equal(t, []tableKey{
		{Columns: []string{"a", "b"}, ReferencedTable: "bins", ReferencedColumns: []string{"x", "y"}},
		{Columns: []string{"c"}, ReferencedTable: "crm.people", ReferencedColumns: []string{"id"}},
		{Columns: []string{"d"}, ReferencedTable: "lake.crm.people", ReferencedColumns: []string{"id"}},
		{Columns: []string{"e"}, ReferencedTable: "bins", ReferencedColumns: []string{"id"}},
	}, got)
}
