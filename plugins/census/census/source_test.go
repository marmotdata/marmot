package census

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

type edgeKey struct{ Source, Target, Type string }

func edgesOf(result *pluginsdk.DiscoveryResult) map[edgeKey]pluginsdk.LineageEdge {
	out := map[edgeKey]pluginsdk.LineageEdge{}
	for _, e := range result.Lineage {
		out[edgeKey{e.Source, e.Target, e.Type}] = e
	}
	return out
}

func columnNames(t *testing.T, a pluginsdk.Asset) []string {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	var names []string
	for _, c := range cols {
		names = append(names, c["column_name"].(string)+":"+c["data_type"].(string))
	}
	return names
}

func TestMeta(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.False(t, meta.Federates, "every asset the plugin sends is Census's own")
	require.NoError(t, pluginsdk.ValidateConfigSpec(meta.ConfigSpec))
	found := false
	for _, f := range meta.ConfigSpec {
		switch f.Name {
		case "access_token":
			found = true
			assert.True(t, f.Sensitive)
			assert.True(t, f.Required)
		case "region":
			assert.Equal(t, pluginsdk.FieldTypeSelect, f.Type)
		}
	}
	assert.True(t, found)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{})
	assert.Error(t, err, "a missing token is refused")
	_, err = s.Validate(baseConfig(map[string]any{"page_size": 500}))
	assert.Error(t, err, "Census serves at most 100 per page")
	_, err = s.Validate(baseConfig(map[string]any{"region": "apac"}))
	assert.Error(t, err)
	_, err = s.Validate(baseConfig(map[string]any{"tools": map[string]any{"syncs": []any{"../1"}}}))
	assert.Error(t, err, "a tools.syncs entry that is not an ID is refused")

	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	assert.Equal(t, defaultPageSize, cfg.PageSize)
	assert.Equal(t, "us", cfg.Region)
	assert.True(t, cfg.DiscoverLineage)
	assert.True(t, cfg.IncludeColumnLineage)
	assert.True(t, cfg.IncludeSegments)
	assert.Empty(t, cfg.Tools.Syncs, "no sync is writable by default")
	assert.False(t, cfg.Tools.AllowFullResync)

	// R-PLUGIN-3: a bool set to false stays false.
	cfg, err = loadConfig(baseConfig(map[string]any{"discover_lineage": false, "include_column_lineage": false, "include_segments": false}))
	require.NoError(t, err)
	assert.False(t, cfg.DiscoverLineage)
	assert.False(t, cfg.IncludeColumnLineage)
	assert.False(t, cfg.IncludeSegments)
}

func TestRegionPicksTheBaseURL(t *testing.T) {
	ctx := context.Background()
	us, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	assert.Equal(t, usBaseURL, (&Source{}).client(ctx, us).baseURL)
	eu, err := loadConfig(baseConfig(map[string]any{"region": "eu"}))
	require.NoError(t, err)
	assert.Equal(t, "https://app-eu.getcensus.com/api/v2", (&Source{}).client(ctx, eu).baseURL)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), baseConfig(map[string]any{
		"source_zones": map[string]any{"warehouse": "sf-prod"},
		"tags":         []any{"census"},
	}))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)

	wantTypes := map[string]string{
		"mrn://asset/source/census/1":                        "Source",
		"mrn://asset/source/census/2":                        "Source",
		"mrn://asset/model/census/10":                        "Model",
		"mrn://asset/model/census/11":                        "Model",
		"mrn://asset/model/census/15":                        "Model",
		"mrn://asset/segment/census/40":                      "Segment",
		"mrn://asset/destination/census/salesforce_prod":     "Destination",
		"mrn://asset/destination/census/meta_ads":            "Destination",
		"mrn://asset/pipeline/census/30":                     "Pipeline",
		"mrn://asset/pipeline/census/31":                     "Pipeline",
		"mrn://asset/pipeline/census/32":                     "Pipeline",
		"mrn://asset/pipeline/census/33":                     "Pipeline",
		"mrn://asset/pipeline/census/34":                     "Pipeline",
		"mrn://asset/object/census/salesforce_prod.contact":  "Object",
		"mrn://asset/object/census/salesforce_prod.lead":     "Object",
		"mrn://asset/object/census/salesforce_prod.account":  "Object",
		"mrn://asset/object/census/meta_ads.custom_audience": "Object",
	}
	require.Len(t, assets, len(wantTypes))
	for m, typ := range wantTypes {
		a, ok := assets[m]
		require.True(t, ok, m)
		assert.Equal(t, typ, a.Type, m)
		assert.Equal(t, []string{"Census"}, a.Providers, m)
		assert.Equal(t, []string{"census"}, []string(a.Tags), m)
	}

	src := assets["mrn://asset/source/census/1"]
	assert.Equal(t, "warehouse", *src.Name)
	assert.Equal(t, map[string]any{"source_id": "1", "source_type": "snowflake", "created_at": "2025-01-01T00:00:00.000Z", "account": "kelp"}, src.Metadata)
	assert.Equal(t, "PG.internal", assets["mrn://asset/source/census/2"].Metadata["host"])

	ds := assets["mrn://asset/model/census/10"]
	assert.Equal(t, "Contacts", *ds.Name)
	assert.Equal(t, "Every CRM contact", *ds.Description)
	assert.Equal(t, map[string]any{"dataset_id": "10", "source_id": "1", "resource_identifier": "dataset:contacts", "query_type": "sql",
		"sql": "select id, email from crm.contacts", "created_at": "2025-03-01T00:00:00.000Z", "source": "warehouse", "source_type": "snowflake"}, ds.Metadata)
	assert.Equal(t, []string{"ID:string", "EMAIL:string"}, columnNames(t, ds))
	assert.Nil(t, assets["mrn://asset/model/census/11"].Description, "a null description is not sent")

	dbt := assets["mrn://asset/model/census/15"]
	assert.Equal(t, "dim_accounts", *dbt.Name)
	assert.Equal(t, "Accounts from dbt", *dbt.Description)
	assert.Equal(t, map[string]any{"dataset_id": "15", "query_type": "dbt", "model_id": "18", "sql": "select * from {{ ref('dim_accounts') }}",
		"compiled_sql": "select * from analytics.marts.dim_accounts", "created_at": "2025-03-05T00:00:00.000Z", "source_id": "1", "source": "warehouse", "source_type": "snowflake"}, dbt.Metadata)
	assert.Equal(t, []string{"ACCOUNT_ID:VARCHAR(256)", "NAME:VARCHAR(256)"}, columnNames(t, dbt))

	seg := assets["mrn://asset/segment/census/40"]
	assert.Equal(t, map[string]any{"segment_id": "40", "resource_identifier": "segment:priority-contacts", "dataset_id": "10", "sql": "select * from contacts where score > 90",
		"created_at": "2025-04-01T00:00:00.000Z", "source_id": "1", "source": "warehouse", "cohorts": []string{"Treatment A"}}, seg.Metadata)

	dest := assets["mrn://asset/destination/census/salesforce_prod"]
	assert.Equal(t, "Salesforce prod", *dest.Name)
	assert.Equal(t, map[string]any{"activation_id": "salesforce_prod", "group_id": "wandering_aimlessly", "destination_id": "20", "destination_type": "salesforce",
		"created_at": "2025-04-01T00:00:00.000Z", "source_id": "1", "source": "warehouse"}, dest.Metadata)

	sync := assets["mrn://asset/pipeline/census/30"]
	assert.Equal(t, "Contacts to Salesforce", *sync.Name)
	assert.Equal(t, map[string]any{
		"sync_id": "30", "paused": false, "activation_id": "salesforce_prod", "created_at": "2025-05-01T00:00:00.000Z", "operation": "upsert", "object": "Contact",
		"source_kind": "table", "table": "ANALYTICS.CRM.CONTACTS", "run_mode": "triggered", "schedule_type": "daily", "schedule": "at 10:30",
		"primary_key": "ID", "destination": "Salesforce prod", "destination_type": "salesforce",
	}, sync.Metadata)
	assert.Equal(t, "expression", assets["mrn://asset/pipeline/census/31"].Metadata["schedule_type"])
	assert.Equal(t, "0 6 * * *", assets["mrn://asset/pipeline/census/31"].Metadata["schedule"])
	assert.Equal(t, "10", assets["mrn://asset/pipeline/census/31"].Metadata["dataset_id"])
	assert.Equal(t, "dbt_cloud", assets["mrn://asset/pipeline/census/32"].Metadata["schedule_type"])
	assert.Equal(t, "after dbt Cloud job 678", assets["mrn://asset/pipeline/census/32"].Metadata["schedule"])
	assert.Equal(t, true, assets["mrn://asset/pipeline/census/32"].Metadata["paused"])
	assert.Equal(t, "manual", assets["mrn://asset/pipeline/census/33"].Metadata["schedule_type"])
	assert.Equal(t, "segment", assets["mrn://asset/pipeline/census/33"].Metadata["source_kind"])
	assert.Equal(t, "cohort", assets["mrn://asset/pipeline/census/34"].Metadata["source_kind"])
	assert.Equal(t, "40", assets["mrn://asset/pipeline/census/34"].Metadata["segment_id"])
	assert.Equal(t, "Monday at 06:00", assets["mrn://asset/pipeline/census/34"].Metadata["schedule"])
	assert.NotContains(t, sync.Metadata, "status", "status drifts between runs")

	contact := assets["mrn://asset/object/census/salesforce_prod.contact"]
	assert.Equal(t, "Contact", *contact.Name)
	assert.Equal(t, map[string]any{"activation_id": "salesforce_prod", "destination": "Salesforce prod", "destination_type": "salesforce", "object": "Contact"}, contact.Metadata)
	assert.Equal(t, []string{"Email:unknown", "External_Id__c:unknown"}, columnNames(t, contact), "constants and templates write no source column")

	edges := edgesOf(result)
	table := "mrn://asset/table/snowflake@sf-prod/analytics.crm.contacts"
	for _, k := range []edgeKey{
		{"mrn://asset/source/census/1", "mrn://asset/model/census/10", "CONTAINS"},
		{"mrn://asset/source/census/2", "mrn://asset/model/census/11", "CONTAINS"},
		{"mrn://asset/source/census/1", "mrn://asset/segment/census/40", "CONTAINS"},
		{"mrn://asset/source/census/1", "mrn://asset/model/census/15", "CONTAINS"},
		{"mrn://asset/model/census/10", "mrn://asset/segment/census/40", "FEEDS"},
		{"mrn://asset/destination/census/salesforce_prod", "mrn://asset/object/census/salesforce_prod.contact", "CONTAINS"},
		{"mrn://asset/destination/census/salesforce_prod", "mrn://asset/object/census/salesforce_prod.lead", "CONTAINS"},
		{"mrn://asset/destination/census/salesforce_prod", "mrn://asset/object/census/salesforce_prod.account", "CONTAINS"},
		{"mrn://asset/destination/census/meta_ads", "mrn://asset/object/census/meta_ads.custom_audience", "CONTAINS"},
		{table, "mrn://asset/pipeline/census/30", "FEEDS"},
		{"mrn://asset/pipeline/census/30", "mrn://asset/object/census/salesforce_prod.contact", "PRODUCES"},
		{table, "mrn://asset/object/census/salesforce_prod.contact", "DEPENDS_ON"},
		{"mrn://asset/model/census/10", "mrn://asset/pipeline/census/31", "FEEDS"},
		{"mrn://asset/pipeline/census/31", "mrn://asset/object/census/salesforce_prod.lead", "PRODUCES"},
		{"mrn://asset/model/census/10", "mrn://asset/object/census/salesforce_prod.lead", "DEPENDS_ON"},
		{"mrn://asset/model/census/15", "mrn://asset/pipeline/census/32", "FEEDS"},
		{"mrn://asset/pipeline/census/32", "mrn://asset/object/census/salesforce_prod.account", "PRODUCES"},
		{"mrn://asset/model/census/15", "mrn://asset/object/census/salesforce_prod.account", "DEPENDS_ON"},
		{"mrn://asset/segment/census/40", "mrn://asset/pipeline/census/33", "FEEDS"},
		{"mrn://asset/pipeline/census/33", "mrn://asset/destination/census/meta_ads", "PRODUCES"},
		{"mrn://asset/segment/census/40", "mrn://asset/pipeline/census/34", "FEEDS"},
		{"mrn://asset/pipeline/census/34", "mrn://asset/object/census/meta_ads.custom_audience", "PRODUCES"},
		{"mrn://asset/segment/census/40", "mrn://asset/object/census/meta_ads.custom_audience", "DEPENDS_ON"},
	} {
		_, ok := edges[k]
		assert.True(t, ok, "missing edge %v", k)
	}
	assert.Len(t, result.Lineage, 23)

	dep := edges[edgeKey{table, "mrn://asset/object/census/salesforce_prod.contact", "DEPENDS_ON"}]
	assert.Equal(t, "mrn://asset/pipeline/census/30", dep.JobMRN)
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"ID"}, ToColumn: "External_Id__c"},
		{FromColumns: []string{"EMAIL"}, ToColumn: "Email"},
	}, dep.ColumnLineage, "the primary identifier comes first")

	// Nothing from a connection's details beyond the named settings is sent.
	data, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "BEGIN")
	assert.NotContains(t, string(data), "CENSUS_WH")
	assert.NotContains(t, string(data), "kelp.my.salesforce.com")
}

func TestDiscoverHostHintWithoutZone(t *testing.T) {
	f := newFake(t)
	s := testSync(30)
	s["activation_id"] = "pg_hubspot"
	s["source_attributes"] = map[string]any{"object": map[string]any{"type": "table", "table_catalog": "shop", "table_schema": "public", "table_name": "orders"}}
	f.set("GET /syncs", page(s))
	f.set("GET /activations", page(map[string]any{"id": "pg_hubspot", "name": "HubSpot", "source": map[string]any{"id": 2, "name": "shop-pg", "type": "postgres"},
		"destination": map[string]any{"id": 22, "type": "hubspot"}}))
	result, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.NoError(t, err)
	_, ok := edgesOf(result)[edgeKey{"mrn://asset/table/postgresql@host=pg.internal:5432/shop.public.orders", "mrn://asset/pipeline/census/30", "FEEDS"}]
	assert.True(t, ok, "%v", result.Lineage)
}

func TestDiscoverWithoutLineage(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"discover_lineage": false}))
	require.NoError(t, err)
	for _, e := range result.Lineage {
		assert.Equal(t, "CONTAINS", e.Type, "only containment without lineage: %v", e)
	}
	assert.Len(t, result.Assets, 13, "objects are found through syncs' lineage")

	result, err = f.source().Discover(context.Background(), baseConfig(map[string]any{"include_column_lineage": false}))
	require.NoError(t, err)
	for _, e := range result.Lineage {
		assert.NotEqual(t, "DEPENDS_ON", e.Type)
	}

	before := f.calls("GET /sources/1/filter_segments")
	result, err = f.source().Discover(context.Background(), baseConfig(map[string]any{"include_segments": false}))
	require.NoError(t, err)
	assert.Equal(t, before, f.calls("GET /sources/1/filter_segments"), "segments are listed only when asked for")
	for _, a := range result.Assets {
		assert.NotEqual(t, "Segment", a.Type)
	}
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	first, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.NoError(t, err)
	second, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.NoError(t, err)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	assert.JSONEq(t, string(a), string(b))
}

func TestDiscoverFailsOnAnyFailedList(t *testing.T) {
	for _, route := range []string{"GET /sources", "GET /datasets", "GET /sources/1/filter_segments", "GET /activations", "GET /syncs"} {
		f := newFake(t)
		f.failWith(route, http.StatusForbidden)
		_, err := f.source().Discover(context.Background(), baseConfig(nil))
		assert.Error(t, err, route)
	}
}

func TestDiscoverAsksForFullPagesOldestFirst(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"page_size": 2}))
	require.NoError(t, err)
	assert.Equal(t, 1, f.calls("GET /syncs"), "a null next_page ends the list")
	assert.Equal(t, "order=asc&page=1&per_page=2", f.queries["GET /syncs"][0])
}

func TestListFollowsNextPage(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("page")
		pages = append(pages, p)
		switch p {
		case "1":
			writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": []any{map[string]any{"id": "a"}, map[string]any{"id": "b"}},
				"pagination": map[string]any{"page": 1, "next_page": 2, "last_page": 2}})
		case "2":
			writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": []any{map[string]any{"id": "c"}},
				"pagination": map[string]any{"page": 2, "prev_page": 1, "next_page": nil, "last_page": 2}})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "unexpected page"})
		}
	}))
	t.Cleanup(srv.Close)
	got, err := newClient(&http.Client{}, srv.URL, testToken).listActivations(context.Background(), 2)
	require.NoError(t, err)
	assert.Len(t, got, 3)
	assert.Equal(t, []string{"1", "2"}, pages)
}

func TestErrorsCarryCensusMessage(t *testing.T) {
	f := newFake(t)
	f.failWith("GET /sources", http.StatusForbidden)
	_, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not authorized to use this feature")
	assert.NotContains(t, err.Error(), testToken)

	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"access_token": "wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}
