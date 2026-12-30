package looker

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		_, dup := out[*a.MRN]
		require.False(t, dup, "asset %s sent twice", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func columns(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"tags": []string{"bi"}}))
	require.NoError(t, err)
	assets := byMRN(t, res)

	want := []string{
		"mrn://asset/connection/looker/snowflake_prod",
		"mrn://asset/connection/looker/pg_shop",
		"mrn://asset/lookml-project/looker/ecommerce",
		"mrn://asset/lookml-model/looker/ecommerce",
		"mrn://asset/lookml-model/looker/shop",
		"mrn://asset/explore/looker/ecommerce.orders",
		"mrn://asset/explore/looker/shop.accounts",
		"mrn://asset/lookml-view/looker/ecommerce.orders",
		"mrn://asset/lookml-view/looker/ecommerce.customers",
		"mrn://asset/lookml-view/looker/ecommerce.users",
		"mrn://asset/lookml-view/looker/ecommerce.accounts",
		"mrn://asset/folder/looker/1",
		"mrn://asset/folder/looker/5",
		"mrn://asset/folder/looker/6",
		"mrn://asset/look/looker/11",
		"mrn://asset/dashboard/looker/31",
		"mrn://asset/chart/looker/31.101",
		"mrn://asset/chart/looker/31.102",
	}
	got := make([]string, 0, len(assets))
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, want, got)

	// Connections carry no credentials.
	conn := assets["mrn://asset/connection/looker/snowflake_prod"]
	assert.Equal(t, map[string]any{"connection_name": "snowflake_prod", "dialect": "snowflake", "host": "kelp.snowflakecomputing.com", "port": "443", "database": "ANALYTICS", "schema": "PUBLIC"}, conn.Metadata)
	assert.Equal(t, []string{"bi"}, []string(conn.Tags))

	proj := assets["mrn://asset/lookml-project/looker/ecommerce"]
	assert.Equal(t, "https://github.com/kelp/looker.git", proj.Metadata["git_remote_url"])

	shop := assets["mrn://asset/lookml-model/looker/shop"]
	assert.Equal(t, []string{"pg_shop"}, shop.Metadata["allowed_connections"])
	assert.NotContains(t, assets["mrn://asset/lookml-model/looker/ecommerce"].Metadata, "allowed_connections")

	ex := assets["mrn://asset/explore/looker/ecommerce.orders"]
	assert.Equal(t, "Orders", *ex.Name)
	assert.Equal(t, "Every order", *ex.Description)
	assert.Equal(t, map[string]any{
		"model_name": "ecommerce", "explore_name": "orders", "project_name": "ecommerce", "base_view": "orders", "sql_table_name": "MARTS.ORDERS",
		"connection": "snowflake_prod", "dialect": "snowflake", "hidden": false, "group_label": "Sales", "source_file": "ecommerce.model.lkml",
		"joined_views": []string{"customers", "users"},
	}, ex.Metadata)
	cols := columns(t, ex)
	require.Len(t, cols, 5)
	assert.Equal(t, map[string]any{"column_name": "orders.id", "data_type": "number", "is_primary_key": true, "field_kind": "dimension", "label": "ID", "view": "orders"}, cols[0])
	assert.Equal(t, map[string]any{"column_name": "buyer.email", "data_type": "string", "field_kind": "dimension", "label": "Email", "view": "users", "hidden": true}, cols[3])
	assert.Equal(t, "measure", cols[4]["field_kind"])
	assert.Equal(t, "https://"+f.srv.Listener.Addr().String()+"/explore/ecommerce/orders", ex.ExternalLinks[0].URL)
	// An explore with no label is named by its LookML name.
	assert.Equal(t, "accounts", *assets["mrn://asset/explore/looker/shop.accounts"].Name)

	users := assets["mrn://asset/lookml-view/looker/ecommerce.users"]
	assert.Equal(t, []map[string]any{{"column_name": "users.email", "data_type": "string", "field_kind": "dimension", "label": "Email", "hidden": true}}, columns(t, users))
	assert.Equal(t, "{{ _user_attributes['schema'] }}.users", users.Metadata["sql_table_name"])
	orders := assets["mrn://asset/lookml-view/looker/ecommerce.orders"]
	oc := columns(t, orders)
	require.Len(t, oc, 3)
	assert.Equal(t, []any{"orders.count", "orders.id", "orders.status"}, []any{oc[0]["column_name"], oc[1]["column_name"], oc[2]["column_name"]})

	look := assets["mrn://asset/look/looker/11"]
	assert.Equal(t, map[string]any{
		"look_id": "11", "folder_id": "5", "public": false, "created_at": "2024-03-01T00:00:00.000+00:00",
		"model": "ecommerce", "explore": "orders", "fields": []string{"orders.status", "orders.count"}, "owner": "ada@example.com",
	}, look.Metadata, "usage counts and update times drift and stay out of metadata")

	dash := assets["mrn://asset/dashboard/looker/31"]
	assert.Equal(t, map[string]any{"dashboard_id": "31", "folder_id": "5", "hidden": false, "tile_count": 2, "created_at": "2024-04-01T00:00:00.000+00:00"}, dash.Metadata, "a deleted owner leaves no owner")
	assert.Equal(t, "Weekly orders", *assets["mrn://asset/chart/looker/31.102"].Name)
	assert.Equal(t, map[string]any{"element_id": "101", "dashboard_id": "31", "element_type": "vis", "model": "ecommerce", "explore": "orders", "fields": []string{"orders.status", "orders.count"}}, assets["mrn://asset/chart/looker/31.101"].Metadata)

	folder := assets["mrn://asset/folder/looker/5"]
	assert.Equal(t, map[string]any{"folder_id": "5", "parent_id": "1", "is_personal": false, "created_at": "2024-02-01T00:00:00.000+00:00", "owner": "ada@example.com"}, folder.Metadata)

	assert.Equal(t, []string{
		"mrn://asset/chart/looker/31.101 -FEEDS-> mrn://asset/dashboard/looker/31",
		"mrn://asset/chart/looker/31.102 -FEEDS-> mrn://asset/dashboard/looker/31",
		"mrn://asset/explore/looker/ecommerce.orders -FEEDS-> mrn://asset/chart/looker/31.101",
		"mrn://asset/explore/looker/ecommerce.orders -FEEDS-> mrn://asset/look/looker/11",
		"mrn://asset/folder/looker/1 -CONTAINS-> mrn://asset/folder/looker/5",
		"mrn://asset/folder/looker/1 -CONTAINS-> mrn://asset/folder/looker/6",
		"mrn://asset/folder/looker/5 -CONTAINS-> mrn://asset/dashboard/looker/31",
		"mrn://asset/folder/looker/5 -CONTAINS-> mrn://asset/look/looker/11",
		"mrn://asset/look/looker/11 -FEEDS-> mrn://asset/chart/looker/31.102",
		"mrn://asset/lookml-model/looker/ecommerce -CONTAINS-> mrn://asset/explore/looker/ecommerce.orders",
		"mrn://asset/lookml-model/looker/shop -CONTAINS-> mrn://asset/explore/looker/shop.accounts",
		"mrn://asset/lookml-project/looker/ecommerce -CONTAINS-> mrn://asset/lookml-model/looker/ecommerce",
		"mrn://asset/lookml-project/looker/ecommerce -CONTAINS-> mrn://asset/lookml-model/looker/shop",
		"mrn://asset/lookml-project/looker/ecommerce -CONTAINS-> mrn://asset/lookml-view/looker/ecommerce.accounts",
		"mrn://asset/lookml-project/looker/ecommerce -CONTAINS-> mrn://asset/lookml-view/looker/ecommerce.customers",
		"mrn://asset/lookml-project/looker/ecommerce -CONTAINS-> mrn://asset/lookml-view/looker/ecommerce.orders",
		"mrn://asset/lookml-project/looker/ecommerce -CONTAINS-> mrn://asset/lookml-view/looker/ecommerce.users",
		"mrn://asset/lookml-view/looker/ecommerce.accounts -FEEDS-> mrn://asset/explore/looker/shop.accounts",
		"mrn://asset/lookml-view/looker/ecommerce.customers -FEEDS-> mrn://asset/explore/looker/ecommerce.orders",
		"mrn://asset/lookml-view/looker/ecommerce.orders -FEEDS-> mrn://asset/explore/looker/ecommerce.orders",
		"mrn://asset/lookml-view/looker/ecommerce.users -FEEDS-> mrn://asset/explore/looker/ecommerce.orders",
		"mrn://asset/table/postgresql@host=pg.internal:5432/shop.public.accounts -FEEDS-> mrn://asset/lookml-view/looker/ecommerce.accounts",
		"mrn://asset/table/snowflake/analytics.marts.customers -FEEDS-> mrn://asset/lookml-view/looker/ecommerce.customers",
		"mrn://asset/table/snowflake/analytics.marts.orders -FEEDS-> mrn://asset/lookml-view/looker/ecommerce.orders",
	}, edgeSet(res))

	// The secret goes in the login body, never the URL.
	assert.Equal(t, 1, f.count("POST /login?"))
	assert.Contains(t, f.bodies["POST /login"], "client_secret="+testClientSecret)
	assert.Equal(t, 1, f.count("GET /users/21?fields=id%2Cemail%2Cdisplay_name"), "each owner is read once")
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	first, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	again, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(again)
	assert.JSONEq(t, string(a), string(b))
}

func TestDiscoverScopes(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{
		"folders": []string{"marketing"}, "models": []string{"shop"}, "include_connections": false, "include_owners": false,
		"connection_map": map[string]string{"pg_shop": "prod-eu"},
	}))
	require.NoError(t, err)
	assets := byMRN(t, res)
	got := make([]string, 0, len(assets))
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, []string{
		"mrn://asset/lookml-project/looker/ecommerce",
		"mrn://asset/lookml-model/looker/shop",
		"mrn://asset/explore/looker/shop.accounts",
		"mrn://asset/lookml-view/looker/ecommerce.accounts",
		"mrn://asset/folder/looker/6",
	}, got)
	assert.Contains(t, edgeSet(res), "mrn://asset/table/postgresql@prod-eu/shop.public.accounts -FEEDS-> mrn://asset/lookml-view/looker/ecommerce.accounts")
	assert.Zero(t, f.count("GET /lookml_models/ecommerce/"), "an explore outside the models in scope is never read")
	assert.Zero(t, f.count("GET /looks/11"), "a Look outside the folders in scope is never read")
	assert.Zero(t, f.count("GET /users/"))
}

func TestDiscoverPersonalFoldersOnRequest(t *testing.T) {
	f := newFake(t)
	f.set("GET /looks/12", j(`{"id":"12","title":"Private","folder_id":"7","user_id":"21","query":{"model":"ecommerce","view":"orders"}}`))
	f.set("GET /dashboards/32", j(`{"id":"32","title":"Mine","folder_id":"7","dashboard_elements":[]}`))
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_personal_folders": true}))
	require.NoError(t, err)
	assets := byMRN(t, res)
	assert.Contains(t, assets, "mrn://asset/look/looker/12")
	assert.Contains(t, assets, "mrn://asset/folder/looker/7")
	assert.Equal(t, true, assets["mrn://asset/folder/looker/7"].Metadata["is_personal"])
	assert.NotContains(t, assets, "mrn://asset/folder/looker/8", "embed folders stay out")
}

func TestDiscoverWithoutLineage(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"discover_lineage": false, "include_fields": false}))
	require.NoError(t, err)
	for _, e := range res.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
	for _, a := range res.Assets {
		assert.Empty(t, a.Schema, *a.MRN)
	}
}

// R-PLUGIN-8: a read that fails for one object fails the run rather than sending it without its details.
func TestDiscoverFailsOnPartialReads(t *testing.T) {
	for _, key := range []string{
		"GET /connections",
		"GET /projects",
		"GET /lookml_models",
		"GET /lookml_models/shop/explores/accounts",
		"GET /folders",
		"GET /looks/11",
		"GET /dashboards/31",
		"GET /users/21",
	} {
		t.Run(key, func(t *testing.T) {
			f := newFake(t)
			f.failWith(key, http.StatusForbidden)
			_, err := f.source().Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.NotContains(t, err.Error(), testClientSecret)
		})
	}
}

func TestDiscoverRenewsAnExpiredToken(t *testing.T) {
	f := newFake(t)
	f.expireOnce = true
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Equal(t, 2, f.logins)
}

func TestDiscoverBadCredentials(t *testing.T) {
	f := newFake(t)
	cfg := f.config(map[string]any{"client_secret": "wrong"})
	_, err := f.source().Discover(context.Background(), cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "signing in to Looker")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	base := pluginsdk.RawConfig{"base_url": "https://Analytics.Looker.com:19999/api/4.0/", "client_id": "id", "client_secret": "secret"}
	_, err := s.Validate(base)
	require.NoError(t, err)
	c, err := loadConfig(base)
	require.NoError(t, err)
	assert.Equal(t, "https://analytics.looker.com:19999", c.BaseURL)
	assert.True(t, c.IncludeLooks)
	assert.True(t, c.IncludeDashboards)
	assert.True(t, c.IncludeFields)
	assert.True(t, c.IncludeConnections)
	assert.True(t, c.IncludeOwners)
	assert.True(t, c.DiscoverLineage)
	assert.False(t, c.IncludePersonalFolders)

	off := pluginsdk.RawConfig{"base_url": "https://looker.example.com", "client_id": "id", "client_secret": "secret", "include_looks": false, "discover_lineage": false}
	c, err = loadConfig(off)
	require.NoError(t, err)
	assert.False(t, c.IncludeLooks)
	assert.False(t, c.DiscoverLineage)

	for name, url := range map[string]string{
		"http":        "http://looker.example.com",
		"credentials": "https://user:pass@looker.example.com",
		"query":       "https://looker.example.com?x=1",
		"no host":     "https:///path",
		"empty":       "",
	} {
		_, err := s.Validate(pluginsdk.RawConfig{"base_url": url, "client_id": "id", "client_secret": "secret"})
		assert.Error(t, err, name)
	}
	_, err = s.Validate(pluginsdk.RawConfig{"base_url": "https://looker.example.com", "client_id": "id"})
	assert.Error(t, err, "a missing secret")
}

func TestMetaSpec(t *testing.T) {
	m := Meta()
	assert.Equal(t, ">=0.17.0", m.MarmotVersion)
	sensitive := map[string]bool{}
	for _, f := range m.ConfigSpec {
		sensitive[f.Name] = f.Sensitive
	}
	assert.True(t, sensitive["client_id"])
	assert.True(t, sensitive["client_secret"])
}

// Everyone may keep dashboards of their own, and reading one is a request.
func TestPersonalDashboardsAreReadOnlyForATileThatWouldStay(t *testing.T) {
	const mine = maxPersonalRead + 50
	personal := func() *fake {
		f := newFake(t)
		f.set("GET /folders", j(`[{"id":"1","name":"Shared","is_shared_root":true},{"id":"7","name":"Ada Lovelace","is_personal":true},{"id":"5","name":"Finance","parent_id":"7","is_personal_descendant":true}]`))
		var list []any
		for i := range mine {
			list = append(list, map[string]any{"id": strconv.Itoa(1000 + i), "title": "Mine", "folder": map[string]any{"id": "7"}})
		}
		f.set("GET /dashboards", append(list, map[string]any{"id": "31", "title": "Revenue", "folder": map[string]any{"id": "5"}}))
		return f
	}
	run := func(f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
		r, err := f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(extra))
		require.NoError(t, err)
		return r
	}
	for name, extra := range map[string]map[string]any{"folder": {"folders": []any{"Shared", "Markting"}}, "model": {"models": []any{"ecomerce"}}} {
		t.Run("a "+name+" the config misspells", func(t *testing.T) {
			f := personal()
			require.NotEmpty(t, run(f, extra).NotRead)
			assert.Equal(t, maxPersonalRead, f.count("GET /dashboards/"), "without a tile sent Marmot would keep those it has")

			f = personal()
			f.set("GET /dashboards", append(f.routes["GET /dashboards"].([]any), map[string]any{"id": "32", "title": "Shared", "folder": map[string]any{"id": "1"}}))
			f.set("GET /dashboards/32", j(`{"id":"32","title":"Shared","folder":{"id":"1"},"dashboard_elements":[{"id":"201","title":"Orders","look_id":"11"}]}`))
			require.NotEmpty(t, run(f, extra).NotRead)
			assert.Equal(t, 1, f.count("GET /dashboards/"), "only the shared one")
		})
	}

	f := personal()
	r := run(f, map[string]any{"folders": []any{"Finance"}, "models": []any{"none"}, "include_connections": false})
	assert.Equal(t, maxPersonalRead, f.count("GET /dashboards/"))
	assert.True(t, slices.ContainsFunc(r.Assets, func(a pluginsdk.Asset) bool { return strings.HasSuffix(*a.MRN, "31.101") }), "the folder the config names comes first")
}
