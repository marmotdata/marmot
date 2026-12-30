package sqlite

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestTableKeys_GroupsColumnsAndBoundsWhatOneTableLists(t *testing.T) {
	attached := func(keys tableKeys) map[string]any {
		mrn := "orders"
		a := pluginsdk.Asset{MRN: &mrn, Metadata: map[string]any{}}
		keys.attach([]pluginsdk.Asset{a})
		return a.Metadata
	}

	keys := tableKeys{}
	keys.add("orders", 0, "warehouse", "bins", "w")
	keys.add("orders", 1, "code", "bins", "c")
	keys.add("orders", 0, "parent_id", "orders", "id")
	assert.Equal(t, map[string]any{"foreign_keys": []tableKey{
		{Columns: []string{"warehouse", "code"}, ReferencedTable: "bins", ReferencedColumns: []string{"w", "c"}},
		{Columns: []string{"parent_id"}, ReferencedTable: "orders", ReferencedColumns: []string{"id"}},
	}}, attached(keys))

	many := tableKeys{}
	for range maxForeignKeys + 3 {
		many.add("orders", 0, "c", "t", "id")
	}
	assert.Len(t, attached(many)["foreign_keys"], maxForeignKeys)
	assert.Equal(t, maxForeignKeys+3, attached(many)["foreign_key_count"])
	assert.Empty(t, attached(tableKeys{}), "a table without keys says nothing about them")
}
