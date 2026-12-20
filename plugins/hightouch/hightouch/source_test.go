package hightouch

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

func TestMeta(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.False(t, meta.Federates, "every asset the plugin sends is Hightouch's own")
	require.NoError(t, pluginsdk.ValidateConfigSpec(meta.ConfigSpec))
	found := false
	for _, f := range meta.ConfigSpec {
		if f.Name == "api_key" {
			found = true
			assert.True(t, f.Sensitive)
			assert.True(t, f.Required)
		}
	}
	assert.True(t, found)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{})
	assert.Error(t, err, "a missing API key is refused")
	_, err = s.Validate(baseConfig(map[string]any{"page_size": 5000}))
	assert.Error(t, err)
	_, err = s.Validate(baseConfig(map[string]any{"tools": map[string]any{"syncs": []any{"../1"}}}))
	assert.Error(t, err, "a tools.syncs entry that is not an ID is refused")

	cfg, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	assert.Equal(t, defaultPageSize, cfg.PageSize)
	assert.True(t, cfg.DiscoverLineage)
	assert.True(t, cfg.IncludeColumnLineage)
	assert.Empty(t, cfg.Tools.Syncs, "no sync is writable by default")
	assert.False(t, cfg.Tools.AllowFullResync)

	// R-PLUGIN-3: a bool set to false stays false.
	cfg, err = loadConfig(baseConfig(map[string]any{"discover_lineage": false, "include_column_lineage": false}))
	require.NoError(t, err)
	assert.False(t, cfg.DiscoverLineage)
	assert.False(t, cfg.IncludeColumnLineage)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), baseConfig(map[string]any{
		"source_zones": map[string]any{"warehouse": "sf-prod"},
		"dbt_zone":     "dbt-prod",
		"tags":         []any{"hightouch"},
	}))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)

	wantTypes := map[string]string{
		"mrn://asset/source/hightouch/1":          "Source",
		"mrn://asset/source/hightouch/2":          "Source",
		"mrn://asset/model/hightouch/10":          "Model",
		"mrn://asset/model/hightouch/11":          "Model",
		"mrn://asset/model/hightouch/12":          "Model",
		"mrn://asset/destination/hightouch/20":    "Destination",
		"mrn://asset/destination/hightouch/21":    "Destination",
		"mrn://asset/pipeline/hightouch/30":       "Pipeline",
		"mrn://asset/pipeline/hightouch/31":       "Pipeline",
		"mrn://asset/pipeline/hightouch/32":       "Pipeline",
		"mrn://asset/object/hightouch/20.contact": "Object",
		"mrn://asset/object/hightouch/20.account": "Object",
	}
	require.Len(t, assets, len(wantTypes))
	for m, typ := range wantTypes {
		a, ok := assets[m]
		require.True(t, ok, m)
		assert.Equal(t, typ, a.Type, m)
		assert.Equal(t, []string{"Hightouch"}, a.Providers, m)
		assert.Equal(t, []string{"hightouch"}, []string(a.Tags), m)
	}

	src := assets["mrn://asset/source/hightouch/1"]
	assert.Equal(t, "warehouse", *src.Name)
	assert.Equal(t, map[string]any{"source_id": "1", "slug": "warehouse", "source_type": "snowflake", "created_at": "2025-01-01T00:00:00.000Z", "account": "kelp", "database": "ANALYTICS"}, src.Metadata)
	assert.Equal(t, "PG.internal", assets["mrn://asset/source/hightouch/2"].Metadata["host"])

	model := assets["mrn://asset/model/hightouch/10"]
	assert.Equal(t, "Every CRM contact", *model.Description)
	assert.Equal(t, "CRM.CONTACTS", model.Metadata["table_name"])
	assert.Equal(t, "table", model.Metadata["query_type"])
	assert.Equal(t, "warehouse", model.Metadata["source"])
	assert.Equal(t, map[string]string{"team": "growth"}, model.Metadata["hightouch_tags"])
	assert.NotContains(t, model.Metadata, "last_run_size", "row counts drift between runs")
	assert.Nil(t, assets["mrn://asset/model/hightouch/12"].Description, "an empty description is not sent")
	assert.Equal(t, "select user_id, email from users where spend > 100", assets["mrn://asset/model/hightouch/12"].Metadata["sql"])

	sync := assets["mrn://asset/pipeline/hightouch/30"]
	assert.Equal(t, "contacts-to-salesforce", *sync.Name)
	assert.Equal(t, map[string]any{
		"sync_id": "30", "slug": "contacts-to-salesforce", "model_id": "10", "model": "Contacts", "destination_id": "20", "destination": "Salesforce prod",
		"destination_type": "salesforce", "object": "Contact", "mode": "upsert", "schedule_type": "interval", "schedule": "every 1 day", "disabled": false,
		"primary_key": "ID", "created_at": "2025-05-01T00:00:00.000Z", "hightouch_tags": map[string]string{"team": "growth"},
	}, sync.Metadata)
	assert.Equal(t, "cron", assets["mrn://asset/pipeline/hightouch/31"].Metadata["schedule_type"])
	assert.Equal(t, "0 6 * * *", assets["mrn://asset/pipeline/hightouch/31"].Metadata["schedule"])
	assert.Equal(t, "manual", assets["mrn://asset/pipeline/hightouch/32"].Metadata["schedule_type"])
	assert.Equal(t, true, assets["mrn://asset/pipeline/hightouch/32"].Metadata["disabled"])

	contact := assets["mrn://asset/object/hightouch/20.contact"]
	assert.Equal(t, "Contact", *contact.Name)
	assert.Equal(t, map[string]any{"destination_id": "20", "destination": "Salesforce prod", "destination_type": "salesforce", "object": "Contact"}, contact.Metadata)
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(contact.Schema["columns"]), &cols))
	var names []string
	for _, c := range cols {
		names = append(names, c["column_name"].(string))
	}
	assert.Equal(t, []string{"Email", "External_Id__c", "FirstName"}, names, "static mappings write no model column")

	edges := edgesOf(result)
	for _, k := range []edgeKey{
		{"mrn://asset/source/hightouch/1", "mrn://asset/model/hightouch/10", "CONTAINS"},
		{"mrn://asset/source/hightouch/1", "mrn://asset/model/hightouch/11", "CONTAINS"},
		{"mrn://asset/source/hightouch/2", "mrn://asset/model/hightouch/12", "CONTAINS"},
		{"mrn://asset/table/snowflake@sf-prod/analytics.crm.contacts", "mrn://asset/model/hightouch/10", "FEEDS"},
		{"mrn://asset/model/dbt@dbt-prod/analytics.marts.dim_accounts", "mrn://asset/model/hightouch/11", "FEEDS"},
		{"mrn://asset/model/hightouch/10", "mrn://asset/pipeline/hightouch/30", "FEEDS"},
		{"mrn://asset/model/hightouch/11", "mrn://asset/pipeline/hightouch/31", "FEEDS"},
		{"mrn://asset/model/hightouch/12", "mrn://asset/pipeline/hightouch/32", "FEEDS"},
		{"mrn://asset/destination/hightouch/20", "mrn://asset/object/hightouch/20.contact", "CONTAINS"},
		{"mrn://asset/destination/hightouch/20", "mrn://asset/object/hightouch/20.account", "CONTAINS"},
		{"mrn://asset/pipeline/hightouch/30", "mrn://asset/object/hightouch/20.contact", "PRODUCES"},
		{"mrn://asset/pipeline/hightouch/31", "mrn://asset/object/hightouch/20.account", "PRODUCES"},
		{"mrn://asset/pipeline/hightouch/32", "mrn://asset/destination/hightouch/21", "PRODUCES"},
		{"mrn://asset/model/hightouch/10", "mrn://asset/object/hightouch/20.contact", "DEPENDS_ON"},
		{"mrn://asset/model/hightouch/11", "mrn://asset/object/hightouch/20.account", "DEPENDS_ON"},
	} {
		_, ok := edges[k]
		assert.True(t, ok, "missing edge %v", k)
	}
	assert.Len(t, result.Lineage, 15, "a SQL model gets no table lineage")

	dep := edges[edgeKey{"mrn://asset/model/hightouch/10", "mrn://asset/object/hightouch/20.contact", "DEPENDS_ON"}]
	assert.Equal(t, "mrn://asset/pipeline/hightouch/30", dep.JobMRN)
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"ID"}, ToColumn: "External_Id__c"},
		{FromColumns: []string{"EMAIL"}, ToColumn: "Email"},
		{FromColumns: []string{"FIRST_NAME"}, ToColumn: "FirstName"},
	}, dep.ColumnLineage)

	// Nothing from a configuration beyond the named settings is sent.
	data, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "BEGIN")
	assert.NotContains(t, string(data), "HT_WH")
}

func TestDiscoverHostHintWithoutZone(t *testing.T) {
	f := newFake(t)
	f.set("GET /models", map[string]any{"hasMore": false, "data": []any{
		map[string]any{"id": 13, "name": "Orders", "slug": "orders", "sourceId": 2, "queryType": "table", "table": map[string]any{"name": "orders"}},
	}})
	result, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.NoError(t, err)
	_, ok := edgesOf(result)[edgeKey{"mrn://asset/table/postgresql@host=pg.internal:5432/shop.public.orders", "mrn://asset/model/hightouch/13", "FEEDS"}]
	assert.True(t, ok, "%v", result.Lineage)
}

func TestDiscoverWithoutLineage(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"discover_lineage": false}))
	require.NoError(t, err)
	for _, e := range result.Lineage {
		assert.Equal(t, "CONTAINS", e.Type, "only containment without lineage: %v", e)
	}
	assert.Len(t, result.Assets, 10, "objects are found through syncs' lineage")

	result, err = f.source().Discover(context.Background(), baseConfig(map[string]any{"include_column_lineage": false}))
	require.NoError(t, err)
	for _, e := range result.Lineage {
		assert.NotEqual(t, "DEPENDS_ON", e.Type)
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
	for _, route := range []string{"GET /sources", "GET /models", "GET /destinations", "GET /syncs"} {
		f := newFake(t)
		f.failWith(route, http.StatusForbidden)
		_, err := f.source().Discover(context.Background(), baseConfig(nil))
		assert.Error(t, err, route)
	}
}

func TestDiscoverPaginates(t *testing.T) {
	f := newFake(t)
	f.set("GET /destinations", map[string]any{"hasMore": false, "data": []any{}})
	_, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"page_size": 2}))
	require.NoError(t, err)
	assert.Equal(t, 1, f.calls("GET /models"), "hasMore false ends the list")
	assert.Contains(t, f.queries["GET /models"][0], "limit=2")
	assert.Contains(t, f.queries["GET /models"][0], "offset=0")
	assert.Contains(t, f.queries["GET /models"][0], "orderBy=id")
}

func TestListFollowsHasMore(t *testing.T) {
	var offsets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		off := r.URL.Query().Get("offset")
		offsets = append(offsets, off)
		switch off {
		case "0":
			writeJSON(w, http.StatusOK, map[string]any{"hasMore": true, "data": []any{map[string]any{"id": 1}, map[string]any{"id": 2}}})
		case "2":
			writeJSON(w, http.StatusOK, map[string]any{"hasMore": false, "data": []any{map[string]any{"id": 3}}})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "unexpected offset"})
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient(&http.Client{}, srv.URL, testKey)
	got, err := c.listDestinations(context.Background(), 2)
	require.NoError(t, err)
	assert.Len(t, got, 3)
	assert.Equal(t, []string{"0", "2"}, offsets)

	// A list without hasMore stops at a short page.
	offsets = nil
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offsets = append(offsets, r.URL.Query().Get("offset"))
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{map[string]any{"id": 1}}})
	}))
	t.Cleanup(srv2.Close)
	got2, err := newClient(&http.Client{}, srv2.URL, testKey).listSources(context.Background(), 2)
	require.NoError(t, err)
	assert.Len(t, got2, 1)
	assert.Equal(t, []string{"0"}, offsets)
}

func TestErrorsCarryHightouchMessage(t *testing.T) {
	f := newFake(t)
	f.failWith("GET /sources", http.StatusForbidden)
	_, err := f.source().Discover(context.Background(), baseConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "User is not permitted to access resource.")
	assert.NotContains(t, err.Error(), testKey)

	_, err = (&Source{baseURL: f.srv.URL + "/api/v1"}).Discover(context.Background(), pluginsdk.RawConfig{"api_key": "wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}
