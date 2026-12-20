package fivetran

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetsByMRN(t *testing.T, result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		_, dup := out[*a.MRN]
		require.False(t, dup, "asset %s sent twice", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func TestMeta(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.Federates)
	assert.Equal(t, pluginsdk.IdentityScopeAccount, meta.IdentityScope)
	require.NoError(t, pluginsdk.ValidateConfigSpec(meta.ConfigSpec))
	for _, f := range meta.ConfigSpec {
		if f.Name == "api_key" || f.Name == "api_secret" {
			assert.True(t, f.Sensitive, f.Name)
			assert.True(t, f.Required, f.Name)
		}
	}
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"api_key": testKey})
	assert.Error(t, err, "a missing secret is refused")
	_, err = s.Validate(baseConfig(map[string]any{"page_size": 5000}))
	assert.Error(t, err, "a page size above Fivetran's maximum is refused")

	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	assert.Equal(t, defaultPageSize, cfg.PageSize)
	assert.True(t, cfg.IncludeDestinationTables)
	assert.True(t, cfg.IncludeColumns)
	assert.True(t, cfg.DiscoverLineage)

	// R-PLUGIN-3: a bool set to false stays false.
	cfg, err = loadConfig(baseConfig(map[string]any{"include_columns": false, "discover_lineage": false}))
	require.NoError(t, err)
	assert.False(t, cfg.IncludeColumns)
	assert.False(t, cfg.DiscoverLineage)
	assert.True(t, cfg.IncludeDestinationTables)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"tags": []string{"etl"}}))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)

	wh := assets["mrn://asset/destination/fivetran/group_wh"]
	require.NotNil(t, wh.MRN)
	assert.Equal(t, "warehouse", *wh.Name)
	assert.Equal(t, map[string]any{
		"destination_id": "group_wh", "service": "snowflake", "region": "AWS_EU_WEST_1", "setup_status": "CONNECTED",
		"time_zone_offset": "0", "created_at": "2025-01-01T00:00:00Z", "host": "kelp.snowflakecomputing.com", "database": "analytics",
	}, wh.Metadata)
	assert.Equal(t, []string{"etl"}, wh.Tags)

	lake := assets["mrn://asset/destination/fivetran/group_lake"]
	require.NotNil(t, lake.MRN, "a group without a destination is still catalogued")
	assert.Equal(t, map[string]any{"destination_id": "group_lake", "created_at": "2025-02-01T00:00:00Z"}, lake.Metadata)

	pg := assets["mrn://asset/pipeline/fivetran/conn_pg"]
	require.NotNil(t, pg.MRN)
	assert.Equal(t, "shop_pg", *pg.Name)
	assert.Equal(t, map[string]any{
		"connection_id": "conn_pg", "destination": "warehouse", "destination_id": "group_wh", "paused": false,
		"service": "postgres", "schema": "shop_pg", "setup_state": "connected", "sync_frequency": 360, "schedule_type": "auto",
		"schema_change_handling": "ALLOW_COLUMNS", "created_at": "2025-03-01T00:00:00Z", "source_host": "PG.internal", "source_database": "shop",
	}, pg.Metadata)
	for _, a := range result.Assets {
		for _, v := range a.Metadata {
			assert.NotEqual(t, "******", v, "no source or destination secret reaches metadata")
		}
	}

	orders := assets["mrn://asset/table/snowflake/analytics.shop_pg_public.orders"]
	require.NotNil(t, orders.MRN)
	assert.Equal(t, "orders", *orders.Name)
	assert.Equal(t, []string{"Snowflake"}, orders.Providers)
	assert.Equal(t, map[string]any{"fivetran_connection_id": "conn_pg", "fivetran_sync_mode": "SOFT_DELETE", "source_schema": "public", "source_table": "orders"}, orders.Metadata)
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &cols))
	assert.Equal(t, []map[string]any{
		{"column_name": "email", "data_type": "String", "hashed": true, "source_column": "email"},
		{"column_name": "id", "data_type": "Long", "is_primary_key": true, "source_column": "id"},
	}, cols)

	account := assets["mrn://asset/table/snowflake/analytics.salesforce.account"]
	require.NotNil(t, account.MRN, "a table without column config uses the columns in the schema config")
	var accountCols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(account.Schema["columns"]), &accountCols))
	assert.Equal(t, []map[string]any{{"column_name": "id", "data_type": "unknown", "is_primary_key": true, "source_column": "Id"}}, accountCols)

	assert.Len(t, result.Assets, 6, "disabled schemas and tables are skipped")
	assert.Equal(t, 0, f.calls("GET /v1/connections/conn_sf/schemas/salesforce/tables/account/columns"), "a table without column config is not asked for columns")

	src := "mrn://asset/table/postgresql@host=pg.internal:5432/shop.public.orders"
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/destination/fivetran/group_wh", Target: "mrn://asset/pipeline/fivetran/conn_pg", Type: "CONTAINS"},
		{Source: "mrn://asset/destination/fivetran/group_wh", Target: "mrn://asset/pipeline/fivetran/conn_sf", Type: "CONTAINS"},
		{Source: "mrn://asset/pipeline/fivetran/conn_pg", Target: "mrn://asset/table/snowflake/analytics.shop_pg_public.orders", Type: "PRODUCES"},
		{Source: src, Target: "mrn://asset/pipeline/fivetran/conn_pg", Type: "FEEDS"},
		{Source: src, Target: "mrn://asset/table/snowflake/analytics.shop_pg_public.orders", Type: "DEPENDS_ON", JobMRN: "mrn://asset/pipeline/fivetran/conn_pg",
			ColumnLineage: []pluginsdk.ColumnEdge{{FromColumns: []string{"email"}, ToColumn: "email", Transform: "hashed"}, {FromColumns: []string{"id"}, ToColumn: "id"}}},
		{Source: "mrn://asset/pipeline/fivetran/conn_sf", Target: "mrn://asset/table/snowflake/analytics.salesforce.account", Type: "PRODUCES"},
	}, result.Lineage)

	again, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"tags": []string{"etl"}}))
	require.NoError(t, err)
	assert.Equal(t, result, again, "two runs over an unchanged account give the same result")
}

func TestDiscoverZones(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), baseConfig(map[string]any{
		"zone":            "fivetran-eu",
		"destination_map": map[string]any{"Warehouse": "snow-prod"},
		"connection_map":  map[string]any{"shop_pg": map[string]any{"postgresql": "shop-eu"}},
	}))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)
	assert.Contains(t, assets, "mrn://asset/pipeline/fivetran@fivetran-eu/conn_pg")
	assert.Contains(t, assets, "mrn://asset/table/snowflake@snow-prod/analytics.shop_pg_public.orders")
	assert.Contains(t, result.Lineage, pluginsdk.LineageEdge{Source: "mrn://asset/table/postgresql@shop-eu/shop.public.orders", Target: "mrn://asset/pipeline/fivetran@fivetran-eu/conn_pg", Type: "FEEDS"})
}

func TestDiscoverFilterAndToggles(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), baseConfig(map[string]any{
		"destinations": []string{"group_lake"}, "include_destination_tables": false,
	}))
	require.NoError(t, err)
	require.Len(t, result.Assets, 1)
	assert.Equal(t, "mrn://asset/destination/fivetran/group_lake", *result.Assets[0].MRN)
	assert.Equal(t, 0, f.calls("GET /v1/groups/group_wh/connections"))

	result, err = f.source().Discover(context.Background(), baseConfig(map[string]any{"include_destination_tables": false, "include_columns": false}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 4)
	assert.Equal(t, 0, f.calls("GET /v1/connections/conn_pg/schemas/public/tables/orders/columns"))
	for _, e := range result.Lineage {
		assert.NotEqual(t, "DEPENDS_ON", e.Type, "with no columns read there is no column lineage")
	}

	result, err = f.source().Discover(context.Background(), baseConfig(map[string]any{"discover_lineage": false}))
	require.NoError(t, err)
	for _, e := range result.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
}

// R-PLUGIN-8: a read that fails for one object fails the run rather than sending the object with fields missing.
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, route := range []string{
		"GET /v1/connections/conn_pg/schemas/public/tables/orders/columns",
		"GET /v1/connections/conn_pg/schemas",
		"GET /v1/connections/conn_sf",
		"GET /v1/destinations/group_wh",
		"GET /v1/groups/group_wh/connections",
	} {
		t.Run(route, func(t *testing.T) {
			f := newFake(t)
			f.failWith(route, 403)
			_, err := f.source().Discover(context.Background(), baseConfig(nil))
			require.Error(t, err)
			assert.NotContains(t, err.Error(), testSecret)
		})
	}
}

func TestDiscoverSchemaNotCaptured(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/connections/conn_pg/schemas", notFound{})
	result, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)
	assert.Contains(t, assets, "mrn://asset/pipeline/fivetran/conn_pg")
	assert.NotContains(t, assets, "mrn://asset/table/snowflake/analytics.shop_pg_public.orders")
}

func TestDiscoverRepeatedCursor(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/groups", map[string]any{"items": []any{map[string]any{"id": "group_wh", "name": "warehouse"}}, "next_cursor": "c2"})
	// The fake ignores the query, so the second page answers with the same cursor and the loop guard must stop it.
	_, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cursor")
}

func TestDiscoverBadCredentials(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"api_key": testKey, "api_secret": "wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "wrong")
}
