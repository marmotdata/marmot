package cockroachdb

import (
	"fmt"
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
	keys.add("orders", "a_bin", "warehouse", "bins", "w")
	keys.add("orders", "a_bin", "code", "bins", "c")
	keys.add("orders", "b_parent", "parent_id", "orders", "id")
	assert.Equal(t, map[string]any{"foreign_keys": []tableKey{
		{Name: "a_bin", Columns: []string{"warehouse", "code"}, ReferencedTable: "bins", ReferencedColumns: []string{"w", "c"}},
		{Name: "b_parent", Columns: []string{"parent_id"}, ReferencedTable: "orders", ReferencedColumns: []string{"id"}},
	}}, attached(keys))

	many := tableKeys{}
	for i := range maxForeignKeys + 3 {
		many.add("orders", fmt.Sprintf("fk_%03d", i), "c", "t", "id")
	}
	assert.Len(t, attached(many)["foreign_keys"], maxForeignKeys)
	assert.Equal(t, maxForeignKeys+3, attached(many)["foreign_key_count"])
	assert.Empty(t, attached(tableKeys{}), "a table without keys says nothing about them")
}
