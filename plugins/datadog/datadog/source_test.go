package datadog

import (
	"context"
	"net/http"
	"sort"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func keyConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"api_key": testAPIKey, "application_key": testAppKey}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func discover(t *testing.T, f *fake, config pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	s := &Source{baseURL: f.srv.URL, pageSize: 1}
	result, err := s.Discover(context.Background(), config)
	require.NoError(t, err)
	return result
}

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	sort.Strings(out)
	return out
}

const (
	mrnPayments  = "mrn://asset/team/datadog/team-payments"
	mrnPlatform  = "mrn://asset/team/datadog/team-platform"
	mrnCheckout  = "mrn://asset/service/datadog/default.checkout-api"
	mrnOrdersDB  = "mrn://asset/datastore/datadog/default.orders-db"
	mrnEvents    = "mrn://asset/queue/datadog/default.order-events"
	mrnShop      = "mrn://asset/system/datadog/default.shop"
	mrnCron      = "mrn://asset/service/datadog/default.legacy-cron"
	mrnMonitor1  = "mrn://asset/monitor/datadog/1001"
	mrnMonitor2  = "mrn://asset/monitor/datadog/1002"
	mrnSLO       = "mrn://asset/slo/datadog/abc123"
	mrnDashboard = "mrn://asset/dashboard/datadog/abc-def-ghi"
	mrnNotebook  = "mrn://asset/notebook/datadog/42"
)

func TestDiscoverEverything(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, keyConfig(nil))
	assets := byMRN(result)

	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{mrnPayments, mrnPlatform, mrnCheckout, mrnOrdersDB, mrnEvents, mrnShop, mrnCron, mrnMonitor1, mrnMonitor2, mrnSLO, mrnDashboard, mrnNotebook}, mrns, "the custom kind frontend is left out")

	checkout := assets[mrnCheckout]
	assert.Equal(t, "Service", checkout.Type)
	assert.Equal(t, "checkout-api", *checkout.Name)
	assert.Equal(t, "Takes payments", *checkout.Description)
	assert.Equal(t, map[string]any{
		"entity_ref": "service:default/checkout-api", "kind": "service", "namespace": "default", "display_name": "Checkout API",
		"component_type": "web", "tier": "1", "lifecycle": "production", "languages": []string{"go"},
		"contacts":          []string{"slack: https://example.slack.com/archives/C1"},
		"pagerduty_service": "https://example.pagerduty.com/service-directory/PSVC001",
		"datadog_tags":      []string{"env:prod"},
		"owner":             "Payments", "owners": []string{"Payments", "Platform"},
	}, checkout.Metadata)
	assert.Equal(t, []pluginsdk.AssetExternalLink{{Name: "Runbook", URL: "https://wiki.example.com/checkout"}}, checkout.ExternalLinks, "a link that is not https is dropped")

	cron := assets[mrnCron]
	assert.Equal(t, map[string]any{"entity_ref": "service:default/legacy-cron", "kind": "service", "namespace": "default"}, cron.Metadata, "a discovered service has no definition")

	m := assets[mrnMonitor1]
	assert.Equal(t, "Monitor", m.Type)
	assert.Equal(t, map[string]any{
		"monitor_id": int64(1001), "url": "https://app.datadoghq.com/monitors/1001", "monitor_type": "query alert",
		"query":    "avg(last_5m):p99:trace.http.request{service:checkout-api} > 2",
		"priority": int64(2), "datadog_tags": []string{"service:checkout-api", "team:payments"}, "services": []string{"checkout-api"},
		"creator": "Ada Lovelace", "created": "2026-01-02T03:04:05.000000+00:00",
	}, m.Metadata, "overall_state is never stored")
	assert.Nil(t, m.Description, "the notification message is not a description")
	assert.Equal(t, "grace@example.com", assets[mrnMonitor2].Metadata["creator"])
	assert.NotContains(t, assets[mrnMonitor2].Metadata, "priority")

	o := assets[mrnSLO]
	assert.Equal(t, map[string]any{
		"slo_id": "abc123", "url": "https://app.datadoghq.com/slo?slo_id=abc123", "slo_type": "monitor", "target": 99.9, "warning": 99.95, "timeframe": "30d",
		"datadog_tags": []string{"service:checkout-api"}, "services": []string{"checkout-api"}, "creator": "Ada Lovelace", "created": "2026-01-01T00:00:00Z",
	}, o.Metadata)

	d := assets[mrnDashboard]
	assert.Equal(t, "https://app.datadoghq.com/dashboard/abc-def-ghi/checkout-overview", d.Metadata["url"])
	assert.Equal(t, "ada@example.com", d.Metadata["author"])
	assert.Equal(t, map[string]any{"notebook_id": int64(42), "url": "https://app.datadoghq.com/notebook/42", "author": "Grace Hopper", "notebook_type": "postmortem", "created": "2026-04-01T00:00:00.000000+00:00"}, assets[mrnNotebook].Metadata)
	assert.Equal(t, map[string]any{"team_id": "team-platform", "handle": "platform"}, assets[mrnPlatform].Metadata)
	assert.Nil(t, assets[mrnPlatform].Description)

	assert.ElementsMatch(t, []string{
		mrnPayments + " CONTAINS " + mrnCheckout,
		mrnPayments + " CONTAINS " + mrnOrdersDB,
		mrnPayments + " CONTAINS " + mrnShop,
		mrnPlatform + " CONTAINS " + mrnCheckout,
		mrnPlatform + " CONTAINS " + mrnEvents,
		mrnEvents + " DEPENDS_ON " + mrnCron,
		mrnMonitor1 + " DEPENDS_ON " + mrnSLO,
		mrnOrdersDB + " DEPENDS_ON " + mrnCheckout,
		mrnCheckout + " DEPENDS_ON " + mrnMonitor1,
		mrnCheckout + " DEPENDS_ON " + mrnSLO,
		mrnShop + " CONTAINS " + mrnCheckout,
	}, edges(result), "the duplicate dependency, the ownership relation, the unknown service, monitor 1002's datastore and SLO monitor 9999 add nothing")

	for _, r := range f.reqs(http.MethodGet, "/") {
		assert.Equal(t, testAPIKey, r.APIKey)
		assert.Equal(t, testAppKey, r.AppKey)
		assert.Empty(t, r.Auth)
	}
	entityReqs := f.reqs(http.MethodGet, "/api/v2/catalog/entity")
	assert.Len(t, entityReqs, 7, "six entities a page, then an empty page")
	assert.Equal(t, "include=schema&includeDiscovered=true&page%5Blimit%5D=1&page%5Boffset%5D=0", entityReqs[0].Query)
	assert.Equal(t, "page=1&page_size=1", f.reqs(http.MethodGet, "/api/v1/monitor")[1].Query)
	assert.Equal(t, "count=1&include_cells=false&start=0", f.reqs(http.MethodGet, "/api/v1/notebooks")[0].Query)
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	first := discover(t, f, keyConfig(nil))
	second := discover(t, f, keyConfig(nil))
	require.Equal(t, len(first.Assets), len(second.Assets))
	for i := range first.Assets {
		assert.Equal(t, first.Assets[i].Metadata, second.Assets[i].Metadata)
	}
	assert.Equal(t, edges(first), edges(second))
}

func TestDiscoverIncludesOff(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, keyConfig(map[string]any{
		"include_teams": false, "include_discovered": false, "include_dependencies": false, "include_monitors": false,
		"include_slos": false, "include_dashboards": false, "include_notebooks": false,
	}))
	assert.Len(t, result.Assets, 5, "the fake ignores includeDiscovered, so the discovered service still comes back")
	assert.Empty(t, result.Lineage)
	for _, p := range []string{"/api/v2/team", "/api/v2/catalog/relation", "/api/v1/monitor", "/api/v1/slo", "/api/v1/dashboard", "/api/v1/notebooks"} {
		assert.Empty(t, f.reqs(http.MethodGet, p), p)
	}
	assert.NotContains(t, f.reqs(http.MethodGet, "/api/v2/catalog/entity")[0].Query, "includeDiscovered")

	f2 := newFake(t)
	result = discover(t, f2, keyConfig(map[string]any{"include_catalog": false}))
	assert.Empty(t, f2.reqs(http.MethodGet, "/api/v2/catalog"))
	assert.NotContains(t, byMRN(result), mrnCheckout)
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/api/v2/team", "/api/v2/catalog/entity", "/api/v2/catalog/relation", "/api/v1/monitor", "/api/v1/slo", "/api/v1/dashboard", "/api/v1/notebooks"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = http.StatusForbidden
			_, err := (&Source{baseURL: f.srv.URL}).Discover(context.Background(), keyConfig(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "Datadog: 403 Forbidden")
		})
	}
}

func TestOAuthAccessToken(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, pluginsdk.RawConfig{"connection": "grant-1", "token": testOAuth})
	assert.NotEmpty(t, result.Assets)
	for _, r := range f.reqs(http.MethodGet, "/") {
		assert.Equal(t, "Bearer "+testOAuth, r.Auth)
		assert.Empty(t, r.APIKey)
		assert.Empty(t, r.AppKey)
	}
}

func TestCredentials(t *testing.T) {
	cases := []struct {
		config pluginsdk.RawConfig
		err    string
	}{
		{pluginsdk.RawConfig{"connection": "grant-1"}, "this Marmot cannot use"},
		{pluginsdk.RawConfig{}, "no Datadog credentials"},
		{pluginsdk.RawConfig{"application_key": testAppKey}, "api_key"},
		{pluginsdk.RawConfig{"api_key": testAPIKey}, "application_key"},
	}
	for _, c := range cases {
		_, err := (&Source{baseURL: "http://127.0.0.1:1"}).Discover(context.Background(), c.config)
		require.Error(t, err)
		assert.Contains(t, err.Error(), c.err)
	}
}

func TestSites(t *testing.T) {
	for siteName, want := range map[string]string{
		"":                  "https://api.datadoghq.com",
		"datadoghq.eu":      "https://api.datadoghq.eu",
		"us5.datadoghq.com": "https://api.us5.datadoghq.com",
		"ddog-gov.com":      "https://api.ddog-gov.com",
	} {
		raw := keyConfig(nil)
		if siteName != "" {
			raw["site"] = siteName
		}
		config, err := loadConfig(raw)
		require.NoError(t, err)
		c, err := (&Source{}).newAPIClient(context.Background(), config, "test")
		require.NoError(t, err)
		assert.Equal(t, want, c.base)
	}
	_, err := loadConfig(keyConfig(map[string]any{"site": "evil.example.com"}))
	assert.Error(t, err)
	_, err = loadConfig(keyConfig(map[string]any{"tools": map[string]any{"services": []any{"Checkout API"}}}))
	assert.Error(t, err)
}

func TestEUAppLinks(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, keyConfig(map[string]any{"site": "datadoghq.eu"}))
	assert.Equal(t, "https://app.datadoghq.eu/monitors/1001", byMRN(result)[mrnMonitor1].Metadata["url"])
}

func TestZoneInMRN(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, keyConfig(map[string]any{"zone": "eu"}))
	assert.Contains(t, byMRN(result), "mrn://asset/service/datadog@eu/default.checkout-api")
}
