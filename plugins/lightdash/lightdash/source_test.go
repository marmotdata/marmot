package lightdash

import (
	"context"
	"encoding/json"
	"sort"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	orgMRN       = "mrn://asset/organization/lightdash@prod/" + orgUUID
	projMRN      = "mrn://asset/project/lightdash@prod/" + projUUID
	ordersMRN    = "mrn://asset/explore/lightdash@prod/" + projUUID + ".orders"
	customersMRN = "mrn://asset/explore/lightdash@prod/" + projUUID + ".customers"
	brokenMRN    = "mrn://asset/explore/lightdash@prod/" + projUUID + ".broken"
	sharedMRN    = "mrn://asset/space/lightdash@prod/" + sharedUUID
	financeMRN   = "mrn://asset/space/lightdash@prod/" + financeUUID
	ordersChMRN  = "mrn://asset/chart/lightdash@prod/" + ordersChart
	custChMRN    = "mrn://asset/chart/lightdash@prod/" + custChart
	tileChMRN    = "mrn://asset/chart/lightdash@prod/" + tileChart
	dashMRN      = "mrn://asset/dashboard/lightdash@prod/" + dashUUID
	pgHost       = "@host=pg.e2e.internal:5432"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return res
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, nil)
	assets := byMRN(res)

	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	sort.Strings(mrns)
	want := []string{brokenMRN, customersMRN, ordersMRN, ordersChMRN, custChMRN, tileChMRN, dashMRN, orgMRN, projMRN, sharedMRN, financeMRN}
	sort.Strings(want)
	assert.Equal(t, want, mrns, "the preview project and the SQL chart are left out")

	p := assets[projMRN]
	assert.Equal(t, "Jaffle shop", *p.Name)
	assert.Equal(t, map[string]any{
		"project_uuid": projUUID, "project_type": "DEFAULT", "created_by": "Ada Lovelace",
		"warehouse_type": "postgres", "warehouse_host": "PG.e2e.internal", "warehouse_port": "5432", "warehouse_database": "jaffle", "warehouse_schema": "public",
		"dbt_connection_type": "github", "dbt_repository": "jaffle-co/analytics", "dbt_branch": "main", "dbt_project_sub_path": "/dbt", "dbt_target": "prod", "dbt_version": "v1.9",
	}, p.Metadata)
	assert.Equal(t, []string{"bi"}, []string(p.Tags))

	o := assets[ordersMRN]
	assert.Equal(t, "Orders", *o.Name)
	assert.Equal(t, "One row per order", *o.Description)
	assert.Equal(t, map[string]any{
		"explore_name": "orders", "project_uuid": projUUID, "explore_type": "default", "base_table": "orders", "joined_tables": []string{"customers"},
		"database": "jaffle", "schema": "marts", "sql_table": `"jaffle"."marts"."fct_orders"`, "dbt_model": "model.jaffle.orders", "target_database": "postgres",
		"group_label": "Sales", "yml_path": "models/marts/orders.yml", "sql_path": "models/marts/orders.sql",
	}, o.Metadata)
	var cols []fieldColumn
	rawCols := o.Schema["columns"]
	require.NoError(t, json.Unmarshal([]byte(rawCols), &cols))
	assert.Equal(t, []fieldColumn{
		{Name: "orders_order_id", DataType: "number", PrimaryKey: true, FieldKind: "dimension", Label: "Order ID", Table: "orders"},
		{Name: "orders_ordered_at", DataType: "timestamp", FieldKind: "dimension", Label: "Ordered at", Table: "orders"},
		{Name: "orders_status", DataType: "string", Description: "Order status", FieldKind: "dimension", Label: "Status", Table: "orders"},
		{Name: "orders_total_revenue", DataType: "sum", FieldKind: "metric", Label: "Total revenue", Table: "orders"},
		{Name: "customers_customer_name", DataType: "string", FieldKind: "dimension", Label: "Name", Table: "customers", Hidden: true},
	}, cols)

	b := assets[brokenMRN]
	assert.Equal(t, []string{"Dimension amount references a missing column"}, b.Metadata["errors"])
	assert.Empty(t, b.Schema)

	c := assets[ordersChMRN]
	assert.Equal(t, map[string]any{
		"chart_uuid": ordersChart, "project_uuid": projUUID, "space_uuid": financeUUID, "slug": "orders-by-status", "explore": "orders",
		"dimensions": []string{"orders_status"}, "metrics": []string{"orders_total_revenue"}, "chart_kind": "vertical_bar", "chart_type": "cartesian",
		"created_at": "2026-02-01T10:00:00.000Z", "updated_at": "2026-03-01T10:00:00.000Z", "updated_by": "Ada Lovelace",
	}, c.Metadata)
	assert.Equal(t, f.srv.URL+"/projects/"+projUUID+"/saved/"+ordersChart, c.ExternalLinks[0].URL)

	d := assets[dashMRN]
	assert.Equal(t, map[string]any{
		"dashboard_uuid": dashUUID, "project_uuid": projUUID, "space_uuid": sharedUUID, "slug": "overview", "tile_count": 2,
		"created_at": "2026-02-02T10:00:00.000Z", "updated_at": "2026-03-04T10:00:00.000Z", "updated_by": "Grace Hopper", "owner": "grace@example.com",
	}, d.Metadata)
	assert.Equal(t, dashUUID, assets[tileChMRN].Metadata["dashboard_uuid"])

	wantEdges := []string{
		orgMRN + " -CONTAINS-> " + projMRN,
		projMRN + " -CONTAINS-> " + brokenMRN,
		projMRN + " -CONTAINS-> " + customersMRN,
		projMRN + " -CONTAINS-> " + ordersMRN,
		"mrn://asset/model/dbt/jaffle.marts.customers -FEEDS-> " + customersMRN,
		"mrn://asset/table/postgresql" + pgHost + "/jaffle.marts.customers -FEEDS-> " + customersMRN,
		"mrn://asset/model/dbt/jaffle.marts.fct_orders -FEEDS-> " + ordersMRN,
		"mrn://asset/table/postgresql" + pgHost + "/jaffle.marts.fct_orders -FEEDS-> " + ordersMRN,
		"mrn://asset/model/dbt/jaffle.marts.customers -FEEDS-> " + ordersMRN,
		"mrn://asset/table/postgresql" + pgHost + "/jaffle.marts.customers -FEEDS-> " + ordersMRN,
		projMRN + " -CONTAINS-> " + sharedMRN,
		sharedMRN + " -CONTAINS-> " + financeMRN,
		financeMRN + " -CONTAINS-> " + ordersChMRN,
		ordersMRN + " -FEEDS-> " + ordersChMRN,
		sharedMRN + " -CONTAINS-> " + custChMRN,
		customersMRN + " -FEEDS-> " + custChMRN,
		sharedMRN + " -CONTAINS-> " + dashMRN,
		ordersChMRN + " -FEEDS-> " + dashMRN,
		ordersMRN + " -FEEDS-> " + tileChMRN,
		tileChMRN + " -FEEDS-> " + dashMRN,
	}
	sort.Strings(wantEdges)
	assert.Equal(t, wantEdges, edges(res))
}

func TestDiscoverZonesAndFilters(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{"dbt_zone": "dbt-prod", "warehouse_zone": "pg-prod", "include_charts": false, "include_spaces": false, "include_dashboards": false, "include_fields": false})
	assets := byMRN(res)
	assert.Len(t, assets, 5)
	assert.Empty(t, assets[ordersMRN].Schema)
	assert.Contains(t, edges(res), "mrn://asset/model/dbt@dbt-prod/jaffle.marts.fct_orders -FEEDS-> "+ordersMRN)
	assert.Contains(t, edges(res), "mrn://asset/table/postgresql@pg-prod/jaffle.marts.fct_orders -FEEDS-> "+ordersMRN)

	none := discover(t, newFake(t), map[string]any{"projects": []any{"nope"}})
	assert.Len(t, none.Assets, 1, "only the organization")

	byName := discover(t, newFake(t), map[string]any{"projects": []any{"jaffle shop"}, "include_preview_projects": true, "discover_lineage": false})
	for _, e := range byName.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
}

func TestDiscoverIncludesPreviewProjectsOnRequest(t *testing.T) {
	f := newFake(t)
	// The preview project's own reads answer 404, which fails the run: it was asked for.
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_preview_projects": true}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Jaffle shop preview")
}

func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	for _, key := range []string{
		"GET /api/v1/projects/" + projUUID + "/explores/orders",
		"GET /api/v2/projects/" + projUUID + "/saved/" + ordersChart,
		"GET /api/v2/projects/" + projUUID + "/dashboards/" + dashUUID,
		"GET /api/v1/projects/" + projUUID + "/spaces",
	} {
		f := newFake(t)
		f.failWith(key, 403)
		_, err := f.source().Discover(context.Background(), f.config(nil))
		assert.Error(t, err, key)
	}
}

func TestDiscoverRetriesReads(t *testing.T) {
	f := newFake(t)
	f.failWith("GET /api/v1/org", 500)
	src := f.source()
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c := src.client(context.Background(), config)
	c.sleep = func(context.Context, time.Duration) error { return nil }
	_, err = c.getOrganization(context.Background())
	assert.Error(t, err)
	assert.Equal(t, maxRetries+1, f.count("GET /api/v1/org"))
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	a, err := json.Marshal(discover(t, f, nil))
	require.NoError(t, err)
	b, err := json.Marshal(discover(t, f, nil))
	require.NoError(t, err)
	assert.JSONEq(t, string(a), string(b))
}

func TestServiceAccountToken(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{"token_type": "service_account"})
	assert.NotEmpty(t, res.Assets)
}

func TestLoadConfig(t *testing.T) {
	ok := []string{"https://app.lightdash.cloud", "https://bi.example.com/lightdash/", "http://localhost:8080", "http://127.0.0.1:8080/api/v1"}
	for _, u := range ok {
		c, err := loadConfig(pluginsdk.RawConfig{"base_url": u, "api_token": "t"})
		require.NoError(t, err, u)
		assert.True(t, c.IncludeCharts && c.IncludeDashboards && c.IncludeSpaces && c.IncludeFields && c.DiscoverLineage)
		assert.False(t, c.IncludePreviewProjects)
		assert.Equal(t, tokenPersonal, c.TokenType)
	}
	c, err := loadConfig(pluginsdk.RawConfig{"base_url": "http://127.0.0.1:8080/api/v1/", "api_token": "t"})
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:8080", c.BaseURL)
	for _, bad := range []pluginsdk.RawConfig{
		{"base_url": "http://lightdash.example.com", "api_token": "t"},
		{"base_url": "https://user:pw@lightdash.example.com", "api_token": "t"},
		{"base_url": "https://lightdash.example.com?x=1", "api_token": "t"},
		{"base_url": "https://lightdash.example.com"},
		{"base_url": "https://lightdash.example.com", "api_token": "t", "token_type": "password"},
		{"base_url": "https://lightdash.example.com", "api_token": "t", "tools": map[string]any{"allowed_writes": []any{"delete_everything"}}},
	} {
		_, err := loadConfig(bad)
		assert.Error(t, err, bad)
	}
	c, err = loadConfig(pluginsdk.RawConfig{"base_url": "https://x.example.com", "api_token": "t", "include_charts": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeCharts)
}

func TestStripCredentials(t *testing.T) {
	assert.Equal(t, "https://github.com/a/b.git", stripCredentials("https://bot:s3cret@github.com/a/b.git"))
	assert.Equal(t, "jaffle-co/analytics", stripCredentials("jaffle-co/analytics"))
}
