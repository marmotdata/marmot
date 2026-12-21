package glue

import (
	"context"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/glue/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func crawledTable(classification, location string) types.Table {
	return types.Table{
		Name:              strPtr("t"),
		Parameters:        map[string]string{"classification": classification, "connectionName": "warehouse", "typeOfData": "table"},
		StorageDescriptor: &types.StorageDescriptor{Location: strPtr(location)},
	}
}

// Each expected MRN is the one the native plugin's end-to-end expected.json gives that table, without its zone, because the Glue catalog does not say which pipeline catalogues the source.
func TestSourceTableMRNMatchesNativePlugins(t *testing.T) {
	cases := []struct {
		name  string
		table types.Table
		want  string // test/e2e/plugins/<native>/expected.json
	}{
		{"postgresql", crawledTable("postgresql", "pgshop.inventory.products"), "mrn://asset/table/postgresql/pgshop.inventory.products"},
		{"mysql", crawledTable("mysql", "shop.customers"), "mrn://asset/table/mysql/shop.customers"},
		{"mariadb", crawledTable("mariadb", "shop.customers"), "mrn://asset/table/mariadb/shop.customers"},
		{"sqlserver", crawledTable("sqlserver", "shop.dbo.customers"), "mrn://asset/table/sql-server/shop.dbo.customers"},
		{"oracle", crawledTable("oracle", "freepdb1.shop.customers"), "mrn://asset/table/oracle/freepdb1.shop.customers"},
		{"redshift", crawledTable("redshift", "analytics.public.orders"), "mrn://asset/table/redshift/analytics.public.orders"},
		{"snowflake", crawledTable("snowflake", "analytics.raw.orders"), "mrn://asset/table/snowflake/analytics.raw.orders"},
		{"mongodb", crawledTable("mongodb", "shop.customers"), "mrn://asset/collection/mongodb/shop.customers"},
		{"dynamodb", types.Table{Parameters: map[string]string{"classification": "dynamodb"}, StorageDescriptor: &types.StorageDescriptor{Location: strPtr("arn:aws:dynamodb:us-east-1:123456789012:table/e2e-orders")}}, "mrn://asset/table/dynamodb/e2e-orders"},
		{"federated redshift", types.Table{FederatedTable: &types.FederatedTable{ConnectionType: strPtr("REDSHIFT"), DatabaseIdentifier: strPtr("analytics.public"), Identifier: strPtr("orders")}}, "mrn://asset/table/redshift/analytics.public.orders"},
		{"federated dynamodb", types.Table{FederatedTable: &types.FederatedTable{ConnectionType: strPtr("DYNAMODB"), Identifier: strPtr("arn:aws:dynamodb:us-east-1:123456789012:table/e2e-sessions")}}, "mrn://asset/table/dynamodb/e2e-sessions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := sourceTableMRN(tc.table)
			require.True(t, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A table whose data Glue keeps in files, or a technology Marmot has no MRN form for, draws no source edge.
func TestSourceTableMRNSkipsFilesAndUnknownTechnologies(t *testing.T) {
	for name, table := range map[string]types.Table{
		"parquet in s3":    {Parameters: map[string]string{"classification": "parquet"}, StorageDescriptor: &types.StorageDescriptor{Location: strPtr("s3://lake/orders/")}},
		"no connection":    {Parameters: map[string]string{"classification": "postgresql"}, StorageDescriptor: &types.StorageDescriptor{Location: strPtr("shop.public.orders")}},
		"unknown engine":   crawledTable("mysterydb", "a.b.c"),
		"too many levels":  crawledTable("postgresql", "a.b.c.d"),
		"empty level":      crawledTable("postgresql", "shop..orders"),
		"no location":      crawledTable("postgresql", ""),
		"federated glue":   {FederatedTable: &types.FederatedTable{ConnectionType: strPtr("glue"), Identifier: strPtr("db.t")}},
		"federated vendor": {FederatedTable: &types.FederatedTable{ConnectionType: strPtr("MYSTERY"), Identifier: strPtr("db.t")}},
	} {
		_, ok := sourceTableMRN(table)
		assert.False(t, ok, name)
	}
}

func TestS3Bucket(t *testing.T) {
	assert.Equal(t, "lake", s3Bucket("s3://lake/orders/"))
	assert.Equal(t, "lake", s3Bucket("s3a://lake"))
	assert.Equal(t, "", s3Bucket("shop.public.orders"))
	assert.Equal(t, "", s3Bucket("https://lake.s3.amazonaws.com/x"))
}

func TestTableLineage(t *testing.T) {
	s := newMRNSource("prod")
	s.config.DiscoverDatabases = true
	table := types.Table{Name: strPtr("orders"), StorageDescriptor: &types.StorageDescriptor{Location: strPtr("s3://e2e-lake/orders/")}}
	edges := s.tableLineage("lake", "mrn://asset/table/glue@prod/lake.orders", table)
	assert.Equal(t, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/database/glue@prod/lake", Target: "mrn://asset/table/glue@prod/lake.orders", Type: "CONTAINS"},
		// The S3 plugin's bucket, without a zone, as the Glue Pipelines and Athena plugins name it.
		{Source: "mrn://asset/bucket/s3/e2e-lake", Target: "mrn://asset/table/glue@prod/lake.orders", Type: "FEEDS"},
	}, edges)

	// Without database discovery there is no Database asset to contain the table.
	s.config.DiscoverDatabases = false
	jdbc := crawledTable("postgresql", "shop.public.orders")
	assert.Equal(t, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/table/postgresql/shop.public.orders", Target: "mrn://asset/table/glue@prod/raw.shop_public_orders", Type: "FEEDS"},
	}, s.tableLineage("raw", "mrn://asset/table/glue@prod/raw.shop_public_orders", jdbc))
}

func discoveryFake(t *testing.T) *fakeGlue {
	f := newFakeGlue(t)
	f.answer("GetJobs", map[string]any{"Jobs": []any{}})
	f.answer("GetCrawlers", map[string]any{"Crawlers": []any{}})
	f.answer("GetDatabases", map[string]any{"DatabaseList": []any{map[string]any{"Name": "lake"}, map[string]any{"Name": "raw"}}})
	return f
}

func TestDiscoverEmitsLineage(t *testing.T) {
	f := discoveryFake(t)
	f.on("GetTables", func(in map[string]any) (int, any) {
		if in["DatabaseName"] == "lake" {
			return http.StatusOK, map[string]any{"TableList": []any{map[string]any{"Name": "orders", "StorageDescriptor": map[string]any{"Location": "s3://e2e-lake/orders/"}}}}
		}
		return http.StatusOK, map[string]any{"TableList": []any{map[string]any{"Name": "shop_public_orders", "Parameters": map[string]any{"classification": "postgresql", "connectionName": "pg"}, "StorageDescriptor": map[string]any{"Location": "shop.public.orders"}}}}
	})
	res, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/database/glue/lake", Target: "mrn://asset/table/glue/lake.orders", Type: "CONTAINS"},
		{Source: "mrn://asset/bucket/s3/e2e-lake", Target: "mrn://asset/table/glue/lake.orders", Type: "FEEDS"},
		{Source: "mrn://asset/database/glue/raw", Target: "mrn://asset/table/glue/raw.shop_public_orders", Type: "CONTAINS"},
		{Source: "mrn://asset/table/postgresql/shop.public.orders", Target: "mrn://asset/table/glue/raw.shop_public_orders", Type: "FEEDS"},
	}, res.Lineage)
}

// A database whose tables cannot be read fails the run, rather than sending the catalog without them (R-PLUGIN-8).
func TestDiscoverFailsWhenTablesCannotBeRead(t *testing.T) {
	f := discoveryFake(t)
	f.on("GetTables", func(in map[string]any) (int, any) {
		if in["DatabaseName"] == "raw" {
			return awsError("AccessDeniedException", "not allowed")
		}
		return http.StatusOK, map[string]any{"TableList": []any{}}
	})
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	assert.ErrorContains(t, err, "listing tables in database raw")
}
