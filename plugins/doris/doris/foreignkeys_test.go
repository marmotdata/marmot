package doris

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

func TestReferencedName_NamesOnlyAnotherDatabase(t *testing.T) {
	assert.Equal(t, "customers", referencedName(tableRef{Database: "shop", Table: "customers"}, "shop"))
	assert.Equal(t, "crm.customers", referencedName(tableRef{Database: "crm", Table: "customers"}, "shop"))
}
