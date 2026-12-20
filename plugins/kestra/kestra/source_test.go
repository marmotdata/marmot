package kestra

import (
	"context"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := []struct {
		name string
		cfg  pluginsdk.RawConfig
		ok   bool
	}{
		{"basic auth", pluginsdk.RawConfig{"url": "http://kestra:8080", "username": "a@b.c", "password": "x"}, true},
		{"token", pluginsdk.RawConfig{"url": "https://kestra.example.com", "api_token": "t"}, true},
		{"no auth", pluginsdk.RawConfig{"url": "http://kestra:8080"}, true},
		{"missing url", pluginsdk.RawConfig{"username": "a@b.c", "password": "x"}, false},
		{"not http", pluginsdk.RawConfig{"url": "ftp://kestra"}, false},
		{"credentials in url", pluginsdk.RawConfig{"url": "http://u:p@kestra:8080"}, false},
		{"both methods", pluginsdk.RawConfig{"url": "http://kestra:8080", "api_token": "t", "username": "a@b.c", "password": "x"}, false},
		{"username alone", pluginsdk.RawConfig{"url": "http://kestra:8080", "username": "a@b.c"}, false},
		{"bad tenant", pluginsdk.RawConfig{"url": "http://kestra:8080", "tenant": "../x"}, false},
		{"page size", pluginsdk.RawConfig{"url": "http://kestra:8080", "page_size": 501}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Validate(tc.cfg)
			if tc.ok {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}

func TestConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"url": "http://kestra:8080"})
	require.NoError(t, err)
	assert.Equal(t, "main", cfg.Tenant)
	assert.Equal(t, 100, cfg.PageSize)
	assert.True(t, cfg.DiscoverLineage)

	cfg, err = loadConfig(pluginsdk.RawConfig{"url": "http://kestra:8080", "discover_lineage": false})
	require.NoError(t, err)
	assert.False(t, cfg.DiscoverLineage)
}

func assetsByMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"zone": "prod", "namespaces": []any{"marmot"}}))
	require.NoError(t, err)

	assets := assetsByMRN(res)
	require.Len(t, assets, 5, "two namespaces and three flows; the deleted flow and the other namespace are left out")

	ns := assets["mrn://asset/namespace/kestra@prod/marmot.sales"]
	assert.Equal(t, "marmot.sales", *ns.Name)
	assert.Equal(t, map[string]any{"namespace": "marmot.sales", "flow_count": 2}, ns.Metadata)

	extract := assets[`mrn://asset/pipeline/kestra@prod/"marmot.sales".extract_orders`]
	require.NotNil(t, extract.MRN)
	assert.Equal(t, "extract_orders", *extract.Name)
	assert.Equal(t, "Copies yesterday's orders out of the shop database.", *extract.Description)
	assert.Equal(t, map[string]any{
		"namespace": "marmot.sales", "flow_id": "extract_orders", "revision": 1, "disabled": false,
		"updated": "2026-12-20T10:42:26.136970Z",
		"url":     f.srv.URL + "/ui/main/flows/edit/marmot.sales/extract_orders",
		"labels":  map[string]any{"team": "sales", "tier": "gold"},
		"inputs": []any{
			map[string]any{"id": "day", "type": "DATE", "required": false},
			map[string]any{"id": "limit", "type": "INT", "required": true},
			map[string]any{"id": "full_refresh", "type": "BOOL", "required": true},
			map[string]any{"id": "region", "type": "SELECT", "required": true},
			map[string]any{"id": "report", "type": "FILE", "required": false},
		},
		"tasks":      []any{"start", "export", "load"},
		"task_types": []any{"io.kestra.plugin.core.flow.Subflow", "io.kestra.plugin.core.log.Log", "io.kestra.plugin.jdbc.postgresql.CopyOut"},
		"triggers":   []any{"nightly", "hourly"},
		"schedules":  []any{"0 6 * * *"},
	}, extract.Metadata)

	load := assets[`mrn://asset/pipeline/kestra@prod/"marmot.sales".load_orders`]
	assert.Equal(t, []any{"parallel", "write_clean", "noop", "check", "alert"}, load.Metadata["tasks"])
	notify := assets[`mrn://asset/pipeline/kestra@prod/"marmot.ops".notify_on_load`]
	assert.Equal(t, true, notify.Metadata["disabled"])
	assert.Nil(t, notify.Description)

	assert.ElementsMatch(t, []string{
		`mrn://asset/namespace/kestra@prod/marmot.ops -CONTAINS-> mrn://asset/pipeline/kestra@prod/"marmot.ops".notify_on_load`,
		`mrn://asset/namespace/kestra@prod/marmot.sales -CONTAINS-> mrn://asset/pipeline/kestra@prod/"marmot.sales".extract_orders`,
		`mrn://asset/namespace/kestra@prod/marmot.sales -CONTAINS-> mrn://asset/pipeline/kestra@prod/"marmot.sales".load_orders`,
		`mrn://asset/pipeline/kestra@prod/"marmot.sales".extract_orders -DEPENDS_ON-> mrn://asset/pipeline/kestra@prod/"marmot.sales".load_orders`,
		`mrn://asset/pipeline/kestra@prod/"marmot.sales".load_orders -DEPENDS_ON-> mrn://asset/pipeline/kestra@prod/"marmot.ops".notify_on_load`,
		`mrn://asset/table/postgresql@host=shop-db:5432/shop.public.orders -FEEDS-> mrn://asset/pipeline/kestra@prod/"marmot.sales".extract_orders`,
		`mrn://asset/pipeline/kestra@prod/"marmot.sales".load_orders -PRODUCES-> mrn://asset/table/postgresql@host=warehouse:5432/analytics.staging.orders_clean`,
	}, edgeSet(res))

	// The search asks for pages, sorted, so paging is stable.
	q := f.calls("GET /api/v1/main/flows/search")[0].Query
	assert.Equal(t, "1", q.Get("page"))
	assert.Equal(t, []string{"namespace:asc", "id:asc"}, q["sort"])
}

func TestDiscoverWithoutLineage(t *testing.T) {
	f := newFake(t)
	res, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"discover_lineage": false}))
	require.NoError(t, err)
	for _, e := range res.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
	assert.Len(t, res.Assets, 7, "three namespaces and four flows")
}

func TestDiscoverPages(t *testing.T) {
	f := newFake(t)
	flows := testFlows()
	// A server that returns fewer flows than it reports is a partial read, and fails the run.
	f.set("GET /api/v1/main/flows/search", map[string]any{"results": []any{}, "total": len(flows)})
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	assert.ErrorContains(t, err, "reported 5 flows but returned 0")
}

func TestDiscoverFailsOnAPIError(t *testing.T) {
	f := newFake(t)
	f.setStatus("GET /api/v1/main/flows/search", http.StatusForbidden, "denied")
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	assert.ErrorContains(t, err, "403 denied")

	_, err = (&Source{}).Discover(context.Background(), f.config(map[string]any{"password": "wrong"}))
	assert.ErrorContains(t, err, "401")
}
