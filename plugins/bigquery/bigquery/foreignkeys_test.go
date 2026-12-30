package bigquery

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestDiscoverTables_ListsForeignKeysFromTheTableItself(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on("GET", "/projects/shop/datasets", 200, `{"datasets":[]}`)
	f.on("GET", "/projects/shop/datasets/sales/tables", 200, `{"tables":[{"tableReference":{"projectId":"shop","datasetId":"sales","tableId":"orders"}}]}`)
	f.on("GET", "/projects/shop/datasets/sales/tables/orders", 200, `{"type":"TABLE","tableReference":{"projectId":"shop","datasetId":"sales","tableId":"orders"},"tableConstraints":{"foreignKeys":[
		{"name":"fk_rate","referencedTable":{"projectId":"finance","datasetId":"ref","tableId":"rates"},"columnReferences":[{"referencingColumn":"currency","referencedColumn":"code"},{"referencingColumn":"day","referencedColumn":"date"}]},
		{"name":"fk_parent","referencedTable":{"projectId":"shop","datasetId":"sales","tableId":"orders"},"columnReferences":[{"referencingColumn":"parent_id","referencedColumn":"id"}]}]}}`)
	s := &Source{config: &Config{ProjectID: "shop"}}
	require.NoError(t, s.initClient(t.Context()))
	defer s.closeClient()

	assets, _, err := s.discoverTables(t.Context(), "sales")
	require.NoError(t, err)
	require.Len(t, assets, 1)
	assert.Equal(t, []tableKey{
		{Name: "fk_parent", Columns: []string{"parent_id"}, ReferencedTable: "sales.orders", ReferencedColumns: []string{"id"}},
		{Name: "fk_rate", Columns: []string{"currency", "day"}, ReferencedTable: "finance.ref.rates", ReferencedColumns: []string{"code", "date"}},
	}, assets[0].Metadata["foreign_keys"])
}
