package redshift

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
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

func TestDiscoverListsForeignKeys(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	f.set("analytics", "foreign_keys", colsKeys,
		[]any{"public", "orders", "again", "order_id", "public", "orders", "order_id", int64(2)},
		[]any{"public", "orders", "again", "amount", "public", "orders", "amount", int64(2)},
		[]any{"public", "orders", "orders_customer", "customer_id", "crm", "people", "id", int64(1)},
	)
	res, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	assets := assetsByMRN(t, res)
	assert.Equal(t, []tableKey{
		{Name: "again", Columns: []string{"order_id", "amount"}, ReferencedTable: "public.orders", ReferencedColumns: []string{"order_id", "amount"}},
		{Name: "orders_customer", Columns: []string{"customer_id"}, ReferencedTable: "crm.people", ReferencedColumns: []string{"id"}},
	}, assets["mrn://asset/table/redshift/analytics.public.orders"].Metadata["foreign_keys"])
	assert.NotContains(t, assets["mrn://asset/table/redshift/analytics.public.customers"].Metadata, "foreign_keys")
}

func TestDiscoverGoesOnWithoutForeignKeysAndSaysSoOnce(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	for _, db := range []string{"analytics", "dev"} {
		f.setResult(db, "foreign_keys", fakeResult{fail: "ERROR: permission denied for relation pg_constraint"})
	}
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	res, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	assert.Contains(t, assetsByMRN(t, res), "mrn://asset/table/redshift/analytics.public.orders")
	assert.Equal(t, 1, strings.Count(logged.String(), "foreign keys could not be read"))
}
