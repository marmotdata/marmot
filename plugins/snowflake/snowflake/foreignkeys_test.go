package snowflake

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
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

// importedKeys is SHOW IMPORTED KEYS with the columns Snowflake's SQL reference gives it.
func importedKeys(rows ...[]*string) fakeTable {
	return tbl("created_on:timestamp_ltz,pk_database_name,pk_schema_name,pk_table_name,pk_column_name,fk_database_name,fk_schema_name,fk_table_name,fk_column_name,key_sequence:fixed,update_rule,delete_rule,fk_name,pk_name,deferrability,rely,comment", rows...)
}

func importedKey(pk, fk [4]string, position, name string) []*string {
	return r(created, pk[0], pk[1], pk[2], pk[3], fk[0], fk[1], fk[2], fk[3], position, "NO ACTION", "NO ACTION", name, "PK", "NOT DEFERRABLE", "false", null)
}

func TestDiscoverListsForeignKeys(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	orders := func(column string) [4]string { return [4]string{"SHOP", "SALES", "ORDERS", column} }
	f.results["foreign_keys@SHOP"] = importedKeys(
		importedKey([4]string{"CRM", "PUBLIC", "PEOPLE", "EMAIL"}, orders("EMAIL"), "1", "FK_PERSON"),
		importedKey([4]string{"SHOP", "SALES", "ORDERS", "AMOUNT"}, orders("AMOUNT"), "2", "FK_AGAIN"),
		importedKey([4]string{"SHOP", "SALES", "ORDERS", "ID"}, orders("ID"), "1", "FK_AGAIN"),
	)
	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}))
	require.NoError(t, err)
	assets := byMRN(res)
	assert.Equal(t, []tableKey{
		{Name: "FK_AGAIN", Columns: []string{"ID", "AMOUNT"}, ReferencedTable: "SALES.ORDERS", ReferencedColumns: []string{"ID", "AMOUNT"}},
		{Name: "FK_PERSON", Columns: []string{"EMAIL"}, ReferencedTable: "CRM.PUBLIC.PEOPLE", ReferencedColumns: []string{"EMAIL"}},
	}, assets["mrn://asset/table/snowflake/shop.sales.orders"].Metadata["foreign_keys"])
	assert.NotContains(t, assets["mrn://asset/table/snowflake/shop.sales.daily"].Metadata, "foreign_keys")
}

func TestDiscoverGoesOnWithoutForeignKeysAndSaysSoOnce(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	f.results["schemata@SHOP"] = tbl("SCHEMA_NAME,SCHEMA_OWNER,IS_TRANSIENT,IS_MANAGED_ACCESS,CREATED:timestamp_ltz,COMMENT",
		r("SALES", "SYSADMIN", "NO", "NO", created, null), r("STAFF", "SYSADMIN", "NO", "NO", created, null))
	f.errors["foreign_keys"] = http.StatusUnprocessableEntity
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}))
	require.NoError(t, err)
	assert.Contains(t, byMRN(res), "mrn://asset/table/snowflake/shop.sales.orders")
	assert.Equal(t, 1, strings.Count(logged.String(), "foreign keys could not be read"))
}
