package servicenow

import (
	"context"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetsByMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(r *pluginsdk.DiscoveryResult) map[string]bool {
	out := map[string]bool{}
	for _, e := range r.Lineage {
		out[e.Source+" "+e.Type+" "+e.Target] = true
	}
	return out
}

func ciMRN(assetType, id string) string {
	cfg := Config{}
	cfg.Zone = "prod"
	return cfg.AssetMRN(assetType, provider, id)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.serverPages()
	result, err := f.source().Discover(context.Background(), f.config(map[string]any{"zone": "prod", "tags": []string{"servicenow"}}))
	require.NoError(t, err)

	assets := assetsByMRN(result)
	require.Len(t, assets, 8)

	app := assets[ciMRN(businessAppType, idOnlineStore)]
	require.NotNil(t, app.Name)
	assert.Equal(t, "Online Store", *app.Name)
	assert.Equal(t, "Customer web shop", *app.Description)
	assert.Equal(t, map[string]any{
		"sys_id": idOnlineStore, "class": "cmdb_ci_business_app", "url": f.server.URL + "/cmdb_ci_business_app.do?sys_id=" + idOnlineStore,
		"number": "APM0001001", "business_criticality": "1 - most critical", "architecture_type": "Web based",
		"support_group": "Payments Support", "owner": "Payments Support", "owners": []string{"Payments Support"},
	}, app.Metadata)
	assert.Equal(t, []string{"servicenow"}, app.Tags)

	svc := assets[ciMRN(appServiceType, idCheckout)]
	assert.Equal(t, []string{"Payments Support", "Platform Ops"}, svc.Metadata["owners"])
	assert.Equal(t, "1 - most critical", svc.Metadata["business_criticality"])
	assert.NotContains(t, svc.Metadata, "version")

	db := assets[ciMRN(dbInstanceType, idOrdersPG)]
	assert.Equal(t, "orders-db.example.com", db.Metadata["fqdn"])
	assert.Equal(t, "5432", db.Metadata["tcp_port"])

	catalog := assets[ciMRN(dbCatalogType, idOrdersDB)]
	assert.Equal(t, dbCatalogType, catalog.Type)
	assert.Equal(t, "cmdb_ci_postgresql_schema", catalog.Metadata["class"])

	server := assets[ciMRN(serverType, idServer)]
	assert.Equal(t, "Linux Red Hat", server.Metadata["os"], "the server comes from the page the Link header named")

	doc := assets[ciMRN(documentType, idKB)]
	assert.Equal(t, "Restarting the checkout API", *doc.Name)
	assert.Equal(t, "When Use this when checkout returns 502 & the queue grows.", *doc.Description)
	assert.Equal(t, "IT", doc.Metadata["knowledge_base"])
	assert.Equal(t, "Runbooks", doc.Metadata["category"])
	assert.Equal(t, f.server.URL+"/kb_view.do?sysparm_article=KB0010001", doc.Metadata["url"])

	edges := edgeSet(result)
	want := []string{
		ciMRN(appServiceType, idCheckout) + " DEPENDS_ON " + ciMRN(businessAppType, idOnlineStore),
		ciMRN(dbInstanceType, idOrdersPG) + " DEPENDS_ON " + ciMRN(appServiceType, idCheckout),
		ciMRN(serverType, idServer) + " CONTAINS " + ciMRN(dbInstanceType, idOrdersPG),
		ciMRN(dbInstanceType, idOrdersPG) + " CONTAINS " + ciMRN(dbCatalogType, idOrdersDB),
		ciMRN(clusterType, idCluster) + " CONTAINS " + ciMRN(serverType, idServer),
		ciMRN(appServiceType, idCheckout) + " CONTAINS " + ciMRN(offeringType, idGold),
		"mrn://asset/database/postgresql@host=orders-db.example.com:5432/orders DEPENDS_ON " + ciMRN(dbCatalogType, idOrdersDB),
	}
	for _, e := range want {
		assert.True(t, edges[e], "missing edge %s", e)
	}
	assert.Len(t, result.Lineage, len(want), "the relationship to a CI outside the run and the unmapped Owns type are left out")

	rels := f.calls(http.MethodGet, table("cmdb_rel_ci"))
	require.Len(t, rels, 1)
	assert.Equal(t, "parentIN"+strings.Join([]string{idOnlineStore, idCheckout, idGold, idOrdersPG, idOrdersDB, idServer, idCluster}, ",")+"^ORDERBYsys_id", rels[0].Query)
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	f.serverPages()
	first, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	again, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	require.Equal(t, len(first.Assets), len(again.Assets))
	for i := range first.Assets {
		assert.Equal(t, first.Assets[i].Metadata, again.Assets[i].Metadata)
	}
	assert.Equal(t, first.Lineage, again.Lineage)
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: table("cmdb_ci_server"), Query: "*", Status: http.StatusForbidden, Body: map[string]any{"error": map[string]string{"message": "Operation Failed", "detail": "ACL Exception"}, "status": "failure"}})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cmdb_ci_server")
	assert.Contains(t, err.Error(), "ACL Exception")
}

func TestDiscoverRefusesANextLinkOffTheInstance(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: table("cmdb_ci_server"), Query: "*", Link: `<https://elsewhere.example.com/api/now/table/cmdb_ci_server?sysparm_offset=500>;rel="next"`, Body: result()})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside the table")
}

func TestDiscoverWithOAuthClient(t *testing.T) {
	f := newFake(t)
	f.oauth = true
	result, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"instance_url": f.server.URL, "client_id": "marmot-client", "client_secret": "s3cret-e2e"})
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)
	assert.Len(t, f.calls(http.MethodPost, tokenPath), 1, "one token per process")
}

func TestDiscoverScopedByConfig(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: table("kb_knowledge"), Query: "workflow_state=published^active=true^kb_knowledge_baseINf1000000000000000000000000000001^ORDERBYsys_id", Body: result()})
	f.override(route{Method: http.MethodGet, Path: table("cmdb_ci_business_app"), Query: "install_status!=7^operational_status=1^ORDERBYsys_id", Body: result()})
	result, err := f.source().Discover(context.Background(), f.config(map[string]any{
		"include_application_services": false, "include_service_offerings": false, "include_databases": false,
		"include_servers": false, "include_clusters": false, "ci_query": "operational_status=1",
		"knowledge_bases": []string{"f1000000000000000000000000000001"},
	}))
	require.NoError(t, err)
	assert.Empty(t, result.Assets)
	assert.Empty(t, f.calls(http.MethodGet, table("cmdb_rel_ci")), "no CIs, so no relationship read")
	assert.Empty(t, f.calls(http.MethodGet, table("cmdb_ci_server")))
}

func TestDiscoverIncludeRetired(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: table("cmdb_ci_business_app"), Query: "ORDERBYsys_id", Body: result()})
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_retired": true, "include_application_services": false, "include_service_offerings": false, "include_databases": false, "include_servers": false, "include_clusters": false, "include_knowledge": false}))
	require.NoError(t, err)
}

func TestLoadConfig(t *testing.T) {
	ok := pluginsdk.RawConfig{"instance_url": "https://example.service-now.com/", "username": "u", "password": "p"}
	cfg, base, err := loadConfig(ok)
	require.NoError(t, err)
	assert.Equal(t, "https://example.service-now.com", base.String())
	assert.True(t, cfg.IncludeRelationships)
	assert.True(t, cfg.IncludeKnowledge)
	assert.True(t, cfg.IncludeDatabaseLineage)
	assert.False(t, cfg.IncludeRetired)

	cfg, _, err = loadConfig(pluginsdk.RawConfig{"instance_url": "https://example.service-now.com", "username": "u", "password": "p", "include_relationships": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeRelationships)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"http":            {"instance_url": "http://example.service-now.com", "username": "u", "password": "p"},
		"path":            {"instance_url": "https://example.service-now.com/api", "username": "u", "password": "p"},
		"userinfo":        {"instance_url": "https://u:p@example.service-now.com", "username": "u", "password": "p"},
		"no credentials":  {"instance_url": "https://example.service-now.com"},
		"half a client":   {"instance_url": "https://example.service-now.com", "client_id": "c"},
		"both":            {"instance_url": "https://example.service-now.com", "username": "u", "password": "p", "client_id": "c", "client_secret": "s"},
		"bad kb":          {"instance_url": "https://example.service-now.com", "username": "u", "password": "p", "knowledge_bases": []string{"IT"}},
		"bad tools ci":    {"instance_url": "https://example.service-now.com", "username": "u", "password": "p", "tools": map[string]any{"cis": []string{"x"}}},
		"multiline query": {"instance_url": "https://example.service-now.com", "username": "u", "password": "p", "ci_query": "a=1\nb=2"},
	} {
		_, _, err := loadConfig(raw)
		assert.Error(t, err, name)
	}
}

func TestNextLink(t *testing.T) {
	assert.Equal(t, "https://x/a?b=1", nextLink(`<https://x/first>;rel="first",<https://x/a?b=1>;rel="next",<https://x/last>;rel="last"`))
	assert.Equal(t, "https://x/n", nextLink(`<https://x/n>; rel="next"`))
	assert.Empty(t, nextLink(`<https://x/last>;rel="last"`))
	assert.Empty(t, nextLink(""))
}

func TestExcerpt(t *testing.T) {
	assert.Equal(t, "a & b", excerpt("<p>a &amp; b</p><style>p{}</style>"))
	long := strings.Repeat("word ", 200)
	got := excerpt(long)
	assert.LessOrEqual(t, len(got), maxExcerpt+len("…"))
	assert.True(t, strings.HasSuffix(got, "word…"))
}
