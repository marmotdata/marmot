package dremio

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetsByMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestDiscoverCatalog(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	res, err := testSource().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)

	got := assetsByMRN(res)
	assert.Len(t, res.Assets, 8, "the home space is left out by default")

	src := got["mrn://asset/source/dremio@z/shop_pg"]
	assert.Equal(t, "Source", src.Type)
	assert.Equal(t, map[string]any{"source_name": "shop_pg", "source_type": "POSTGRES", "created_at": "2026-12-20T15:32:06.651Z",
		"config": map[string]any{"hostname": "postgres", "port": "5432", "databaseName": "shop"}}, src.Metadata, "credentials and tuning settings stay out")

	space := got["mrn://asset/space/dremio@z/analytics"]
	assert.Equal(t, map[string]any{"space_name": "analytics", "space_type": "SPACE", "created_at": "2026-12-20T15:32:21.594Z"}, space.Metadata)
	assert.Equal(t, map[string]any{"path": "analytics.marts", "root": "analytics", "root_type": "SPACE"}, got["mrn://asset/folder/dremio@z/analytics.marts"].Metadata)

	orders := got["mrn://asset/table/dremio@z/shop_pg.sales.orders"]
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, map[string]any{
		"path": "shop_pg.sales.orders", "qualified_name": `"shop_pg"."sales"."orders"`, "dataset_type": "PHYSICAL_DATASET",
		"root": "shop_pg", "root_type": "SOURCE", "created_at": "2026-12-20T15:32:06.670Z",
		"acceleration_refresh_policy": map[string]any{"activePolicyType": "PERIOD", "refreshPeriodMs": json.Number("3600000"), "gracePeriodMs": json.Number("10800000"), "method": "FULL", "neverExpire": false, "neverRefresh": false},
	}, orders.Metadata, "metadata refresh times drift and stay out")
	assert.JSONEq(t, `[{"column_name":"id","data_type":"INTEGER","is_nullable":true},{"column_name":"amount","data_type":"DECIMAL(10, 2)","is_nullable":true}]`, orders.Schema["columns"])
	assert.JSONEq(t, `[{"column_name":"id","data_type":"INTEGER","is_nullable":true},{"column_name":"tags","data_type":"LIST<VARCHAR>","is_nullable":true}]`,
		got["mrn://asset/table/dremio@z/shop_pg.sales.customers"].Schema["columns"])

	view := got["mrn://asset/view/dremio@z/analytics.orders_enriched"]
	assert.Equal(t, "View", view.Type)
	require.NotNil(t, view.Description)
	assert.Equal(t, "Orders joined to their customers.", *view.Description)
	assert.Equal(t, []string{"finance", "pii"}, view.Tags)
	require.NotNil(t, view.Query)
	assert.Contains(t, *view.Query, "FROM shop_pg.sales.orders")
	assert.Equal(t, []any{map[string]any{"id": "refl-1", "name": "orders_enriched_raw", "type": "RAW", "enabled": true}}, view.Metadata["reflections"], "reflection status drifts and stays out")
	assert.Equal(t, "analytics", got["mrn://asset/view/dremio@z/analytics.marts.revenue_by_country"].Metadata["sql_context"])

	assert.ElementsMatch(t, []string{
		"mrn://asset/source/dremio@z/shop_pg -CONTAINS-> mrn://asset/folder/dremio@z/shop_pg.sales",
		"mrn://asset/folder/dremio@z/shop_pg.sales -CONTAINS-> mrn://asset/table/dremio@z/shop_pg.sales.customers",
		"mrn://asset/folder/dremio@z/shop_pg.sales -CONTAINS-> mrn://asset/table/dremio@z/shop_pg.sales.orders",
		"mrn://asset/space/dremio@z/analytics -CONTAINS-> mrn://asset/folder/dremio@z/analytics.marts",
		"mrn://asset/space/dremio@z/analytics -CONTAINS-> mrn://asset/view/dremio@z/analytics.orders_enriched",
		"mrn://asset/folder/dremio@z/analytics.marts -CONTAINS-> mrn://asset/view/dremio@z/analytics.marts.revenue_by_country",
		"mrn://asset/table/dremio@z/shop_pg.sales.orders -DEPENDS_ON-> mrn://asset/view/dremio@z/analytics.orders_enriched",
		"mrn://asset/table/dremio@z/shop_pg.sales.customers -DEPENDS_ON-> mrn://asset/view/dremio@z/analytics.orders_enriched",
		"mrn://asset/view/dremio@z/analytics.orders_enriched -DEPENDS_ON-> mrn://asset/view/dremio@z/analytics.marts.revenue_by_country",
		"mrn://asset/table/postgresql@host=postgres:5432/shop.sales.orders -FEEDS-> mrn://asset/table/dremio@z/shop_pg.sales.orders",
		"mrn://asset/table/postgresql@host=postgres:5432/shop.sales.customers -FEEDS-> mrn://asset/table/dremio@z/shop_pg.sales.customers",
	}, edgeSet(res))

	require.Len(t, res.ZoneBindings, 1)
	assert.Equal(t, "Dremio", res.ZoneBindings[0].Provider)
	for _, c := range f.calls {
		assert.Equal(t, "Bearer pat-1", c.Auth, c.Path)
	}
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	first, err := testSource().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	second, err := testSource().Discover(context.Background(), f.config(map[string]any{"concurrency": 1}))
	require.NoError(t, err)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	assert.JSONEq(t, string(a), string(b), "parallel reads keep the walk's order")
}

func TestDiscoverSourceZoneOverridesHost(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"source_zones": map[string]any{"shop_pg": "prod-pg"}}))
	require.NoError(t, err)
	assert.Contains(t, edgeSet(res), "mrn://asset/table/postgresql@prod-pg/shop.sales.orders -FEEDS-> mrn://asset/table/dremio@z/shop_pg.sales.orders")
}

func TestDiscoverScope(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"spaces": []any{"analytics"}, "include_sources": false}))
	require.NoError(t, err)
	for _, a := range res.Assets {
		assert.True(t, strings.Contains(*a.MRN, "analytics"), *a.MRN)
	}
	assert.Empty(t, f.callsTo(http.MethodGet, "/api/v3/catalog/src"), "a source out of scope is never read")
	// The view's parents in the source are not catalogued, so they get no edge.
	assert.NotContains(t, strings.Join(edgeSet(res), "\n"), "shop_pg.sales")
}

func TestDiscoverOptionalReadsOff(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"include_wikis": false, "include_tags": false, "include_reflections": false, "include_lineage": false}))
	require.NoError(t, err)
	for _, c := range f.calls {
		assert.NotContains(t, c.Path, "/collaboration/")
		assert.NotContains(t, c.Path, "/reflection")
		assert.NotContains(t, c.Path, "/parents")
	}
	for _, e := range res.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
}

func TestDiscoverHomeSpaces(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	f.json("GET", "/api/v3/catalog/home", 200, `{"entityType":"home","id":"home","name":"@marmot","children":[]}`)
	f.json("GET", "/api/v3/catalog/home/collaboration/wiki", 200, `{"text":""}`)
	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"include_home_spaces": true}))
	require.NoError(t, err)
	home := assetsByMRN(res)["mrn://asset/space/dremio@z/@marmot"]
	assert.Equal(t, "HOME", home.Metadata["space_type"])
}

// Lineage comes from the lineage graph where Dremio serves it, without the console's endpoint.
func TestDiscoverUsesGraph(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	f.json("GET", "/api/v3/catalog/enriched/graph", 200, `{"parents":[{"id":"orders","path":["shop_pg","sales","orders"],"type":"DATASET","datasetType":"PROMOTED"}],"children":[]}`)
	f.json("GET", "/api/v3/catalog/revenue/graph", 200, `{"parents":[{"id":"enriched","path":["analytics","orders_enriched"],"type":"DATASET","datasetType":"VIRTUAL"}],"children":[]}`)
	res, err := testSource().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	edges := strings.Join(edgeSet(res), "\n")
	assert.Contains(t, edges, "shop_pg.sales.orders -DEPENDS_ON-> mrn://asset/view/dremio@z/analytics.orders_enriched")
	assert.NotContains(t, edges, "shop_pg.sales.customers -DEPENDS_ON->")
	for _, c := range f.calls {
		assert.NotContains(t, c.Path, "/apiv2/")
	}
}

// A read that fails for one object fails the run, so an empty field never wipes what the catalog holds.
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, path := range []string{
		"/api/v3/catalog/enriched/collaboration/wiki",
		"/api/v3/catalog/enriched/collaboration/tag",
		"/api/v3/dataset/enriched/reflection",
		"/apiv2/dataset/analytics.orders_enriched/version/v-enriched/parents",
		"/api/v3/catalog/marts",
	} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.seedCatalog()
			f.json("GET", path, 403, `{"errorMessage":"User does not have permission"}`)
			_, err := testSource().Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverPagesChildren(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	pages := 0
	f.route("GET", "/api/v3/catalog/sales", func([]byte) (int, any) {
		pages++
		if pages == 1 {
			return 200, json.RawMessage(`{"entityType":"folder","id":"sales","path":["shop_pg","sales"],"children":[{"id":"customers","path":["shop_pg","sales","customers"],"type":"DATASET"}],"nextPageToken":"p2"}`)
		}
		return 200, json.RawMessage(`{"entityType":"folder","id":"sales","path":["shop_pg","sales"],"children":[{"id":"orders","path":["shop_pg","sales","orders"],"type":"DATASET"}]}`)
	})
	res, err := testSource().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 8)
	calls := f.callsTo("GET", "/api/v3/catalog/sales")
	require.Len(t, calls, 2)
	assert.Equal(t, "maxChildren=500", calls[0].Query)
	assert.Equal(t, "maxChildren=500&pageToken=p2", calls[1].Query)
}

func TestDiscoverWithPasswordSignsInAgainOnExpiry(t *testing.T) {
	f := newFake(t)
	f.seedCatalog()
	expired := true
	f.route("GET", "/api/v3/catalog", func([]byte) (int, any) {
		if expired {
			expired = false
			f.session = "s2"
			return 401, json.RawMessage(`{"errorMessage":"Unauthorized"}`)
		}
		return 200, json.RawMessage(`{"data":[]}`)
	})
	_, err := testSource().Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL, "username": "marmot", "password": "pw"})
	require.NoError(t, err)
	assert.Len(t, f.callsTo("POST", "/apiv2/login"), 2)
	calls := f.callsTo("GET", "/api/v3/catalog")
	require.Len(t, calls, 2)
	assert.Equal(t, "_dremios1", calls[0].Auth)
	assert.Equal(t, "_dremios2", calls[1].Auth)
}

func TestDiscoverErrorNeverCarriesTheToken(t *testing.T) {
	f := newFake(t)
	f.json("GET", "/api/v3/catalog", 401, `{"errorMessage":"Unauthorized"}`)
	_, err := testSource().Discover(context.Background(), f.config(map[string]any{"token": "secret-pat"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "secret-pat")
}

func TestDiscoverRetriesThrottling(t *testing.T) {
	f := newFake(t)
	n := 0
	f.route("GET", "/api/v3/catalog", func([]byte) (int, any) {
		n++
		if n == 1 {
			return 429, json.RawMessage(`{"errorMessage":"slow down"}`)
		}
		return 200, json.RawMessage(`{"data":[]}`)
	})
	_, err := testSource().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestCloudPaths(t *testing.T) {
	f := newFake(t)
	f.json("GET", "/v0/projects/p-1/catalog", 200, `{"data":[]}`)
	_, err := testSource().Discover(context.Background(), f.config(map[string]any{"project_id": "p-1"}))
	require.NoError(t, err)
	assert.Len(t, f.callsTo("GET", "/v0/projects/p-1/catalog"), 1)
}
