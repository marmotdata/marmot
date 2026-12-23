package hive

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

func TestTableKeys_GroupsColumnsByKeyInTheirOrder(t *testing.T) {
	assert.Equal(t, []tableKey{
		{Name: "fk_bin", Columns: []string{"warehouse", "bin"}, ReferencedTable: "bins", ReferencedColumns: []string{"w", "code"}},
		{Name: "fk_rate", Columns: []string{"rate"}, ReferencedTable: "finance.rates", ReferencedColumns: []string{"id"}},
	}, tableKeys([]foreignKey{
		{Name: "fk_rate", Column: "rate", ParentTable: "finance.rates", ParentColumn: "id", Position: 1},
		{Name: "fk_bin", Column: "bin", ParentTable: "sales.bins", ParentColumn: "code", Position: 2},
		{Name: "fk_bin", Column: "warehouse", ParentTable: "sales.bins", ParentColumn: "w", Position: 1},
	}, "sales"))
}

func TestObjectAsset_ListsTheKeysHiveDescribes(t *testing.T) {
	s := &Source{config: &Config{}}
	asset := s.objectAsset("sales", "orders", parseDescribeFormatted(loadDescribe(t, "orders")), nil, false, "")
	assert.Equal(t, []tableKey{{Name: "fk_orders_customer", Columns: []string{"customer_id"}, ReferencedTable: "customers", ReferencedColumns: []string{"id"}}}, asset.Metadata["foreign_keys"])
}
