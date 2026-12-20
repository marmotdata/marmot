package posthog

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "posthog", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	var connection *pluginsdk.ConfigField
	for i := range m.ConfigSpec {
		if m.ConfigSpec[i].Name == "connection" {
			connection = &m.ConfigSpec[i]
		}
	}
	require.NotNil(t, connection, "the hidden connection field is what Connect to PostHog fills in")
	assert.True(t, connection.Sensitive)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for _, tc := range []struct {
		name string
		cfg  pluginsdk.RawConfig
		ok   bool
	}{
		{"defaults to us", pluginsdk.RawConfig{"api_key": "k"}, true},
		{"eu", pluginsdk.RawConfig{"api_key": "k", "host": "eu"}, true},
		{"self-hosted", pluginsdk.RawConfig{"api_key": "k", "host": "https://posthog.example.com/"}, true},
		{"loopback http", pluginsdk.RawConfig{"api_key": "k", "host": "http://127.0.0.1:8000"}, true},
		{"remote http", pluginsdk.RawConfig{"api_key": "k", "host": "http://posthog.example.com"}, false},
		{"credentials in host", pluginsdk.RawConfig{"api_key": "k", "host": "https://u:p@posthog.example.com"}, false},
		{"bad page size", pluginsdk.RawConfig{"api_key": "k", "page_size": 5000}, false},
		{"tools allow-lists", pluginsdk.RawConfig{"api_key": "k", "tools": map[string]any{"event_projects": []any{"12345"}, "feature_flags": []any{"12345/new-checkout"}}}, true},
		{"bad event project", pluginsdk.RawConfig{"api_key": "k", "tools": map[string]any{"event_projects": []any{"web"}}}, false},
		{"bad flag entry", pluginsdk.RawConfig{"api_key": "k", "tools": map[string]any{"feature_flags": []any{"new-checkout"}}}, false},
	} {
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

func TestDefaults(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"api_key": "k"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeEvents && cfg.IncludeEventProperties && cfg.IncludePropertySchemas && cfg.IncludeInsights && cfg.IncludeDashboards && cfg.IncludeCohorts && cfg.IncludeFeatureFlags && cfg.IncludeWarehouse && cfg.IncludeBatchExports)
	assert.Equal(t, 100, cfg.PageSize)
	assert.Equal(t, "us", cfg.Host)

	cfg, err = loadConfig(pluginsdk.RawConfig{"api_key": "k", "include_cohorts": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeCohorts)
	assert.True(t, cfg.IncludeEvents)
}

func byMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func columnsOf(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

const p = "mrn://asset/"

func TestDiscover(t *testing.T) {
	f := newFake(t)
	got, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assets := byMRN(got)
	assert.Len(t, got.Assets, 26)
	assert.Len(t, assets, 26, "every MRN is unique")

	proj := assets[p+"project/posthog/12345"]
	assert.Equal(t, "Web app", *proj.Name)
	assert.Equal(t, map[string]any{"project_id": int64(12345), "uuid": "0190-web", "organization": "Kelp Labs", "timezone": "Europe/London"}, proj.Metadata)
	assert.Equal(t, []string{"e2e", "production"}, proj.Tags)

	pv := assets[p+"event/posthog/12345."+evPageview]
	require.NotNil(t, pv.Name)
	assert.Equal(t, "$pageview", *pv.Name)
	assert.Equal(t, "A page was viewed", *pv.Description)
	assert.Equal(t, []string{"e2e", "core"}, pv.Tags)
	assert.Equal(t, map[string]any{"definition_id": evPageview, "project_id": int64(12345), "event_name": "$pageview", "verified": true, "hidden": false, "owner": "Ada Lovelace", "owners": []string{"Ada Lovelace"}, "created_at": "2025-01-10T09:00:00Z"}, pv.Metadata)
	assert.Equal(t, []map[string]any{
		{"column_name": "$browser", "data_type": "String", "is_nullable": true},
		{"column_name": "$current_url", "data_type": "String", "is_nullable": true, "description": "Page URL"},
	}, columnsOf(t, pv))

	signed := assets[p+"event/posthog/12345."+evSignedUp]
	assert.Nil(t, signed.Description)
	assert.NotContains(t, signed.Metadata, "owner")

	checkout := assets[p+"event/posthog/12345."+evCheckout]
	assert.Equal(t, []map[string]any{
		{"column_name": "currency", "data_type": "unknown", "is_nullable": true},
		{"column_name": "revenue", "data_type": "Numeric", "is_nullable": true, "description": "Order value in GBP"},
	}, columnsOf(t, checkout))

	person := assets[p+"person-properties/posthog/12345"]
	assert.Equal(t, "Person properties", *person.Name)
	assert.Len(t, columnsOf(t, person), 3)
	assert.Len(t, columnsOf(t, assets[p+"event-properties/posthog/12345"]), 5)

	funnel := assets[p+"insight/posthog/12345.102"]
	assert.Equal(t, "Signed Up to checkout completed", *funnel.Name)
	assert.Equal(t, "FunnelsQuery", funnel.Metadata["query_kind"])
	assert.Equal(t, []string{"Signed Up", "checkout completed"}, funnel.Metadata["events"])
	sql := assets[p+"insight/posthog/12345.103"]
	assert.Equal(t, "HogQLQuery", sql.Metadata["query_kind"])
	assert.NotContains(t, sql.Metadata, "events")

	flag := assets[p+"feature-flag/posthog/12345.new-checkout"]
	assert.Equal(t, "New checkout flow", *flag.Description)
	assert.Equal(t, "100% of users matching 1 filter; 25% of all users", flag.Metadata["rollout_summary"])
	test := assets[p+"feature-flag/posthog/12345.pricing-test"]
	assert.Equal(t, "multivariate", test.Metadata["flag_type"])
	assert.Equal(t, []string{"control", "test"}, test.Metadata["variants"])
	assert.Nil(t, test.Description)

	cohort := assets[p+"cohort/posthog/12345.302"]
	assert.Equal(t, "static", cohort.Metadata["cohort_kind"])
	assert.NotContains(t, cohort.Metadata, "count", "a cohort's size drifts")

	orders := assets[p+"table/posthog/12345.shop_orders"]
	assert.Equal(t, map[string]any{"table_id": "tbl-1", "project_id": int64(12345), "format": "Delta", "source_type": "Postgres", "source_id": "src-pg", "source_table": "orders"}, orders.Metadata)
	assert.Len(t, columnsOf(t, orders), 2)
	assert.NotContains(t, assets, p+"view/posthog/12345.tmp_check", "test views expire by themselves")

	// No person data: emails, targeting values and secrets never reach the catalog.
	data, _ := json.Marshal(got)
	for _, leak := range []string{"ada@kelp.example", "vip@customer.example", "********", "AKIA0000", "phc_public"} {
		assert.NotContains(t, string(data), leak)
	}

	wantEdges := []string{
		p + "batch-export/posthog/12345.be-1 -PRODUCES-> " + p + "table/snowflake/analytics.posthog.events",
		p + "batch-export/posthog/12345.be-2 -PRODUCES-> " + p + "bucket/s3/kelp-exports",
		p + "bucket/s3/kelp-raw -FEEDS-> " + p + "table/posthog/12345.s3_clicks",
		p + "event/posthog/12345." + evCheckout + " -FEEDS-> " + p + "insight/posthog/12345.102",
		p + "event/posthog/12345." + evPageview + " -FEEDS-> " + p + "insight/posthog/12345.101",
		p + "event/posthog/12345." + evPageview + " -FEEDS-> " + p + "insight/posthog/12345.104",
		p + "event/posthog/12345." + evSignedUp + " -FEEDS-> " + p + "insight/posthog/12345.102",
		p + "event/posthog/12345." + evSignedUp + " -FEEDS-> " + p + "insight/posthog/12345.104",
		p + "insight/posthog/12345.101 -FEEDS-> " + p + "dashboard/posthog/12345.201",
		p + "insight/posthog/12345.102 -FEEDS-> " + p + "dashboard/posthog/12345.201",
		p + "insight/posthog/12345.104 -FEEDS-> " + p + "dashboard/posthog/12345.202",
		p + "table/postgresql@host=pg.internal:6543/shop.public.orders -FEEDS-> " + p + "table/posthog/12345.shop_orders",
		p + "table/posthog/12345.shop_orders -FEEDS-> " + p + "view/posthog/12345.order_facts",
		p + "table/posthog/12345.stripe_charge -FEEDS-> " + p + "view/posthog/12345.order_facts",
	}
	var nonContains []string
	contains := 0
	for _, e := range edges(got) {
		if strings.Contains(e, "-CONTAINS->") {
			contains++
			continue
		}
		nonContains = append(nonContains, e)
	}
	sort.Strings(wantEdges)
	assert.Equal(t, wantEdges, nonContains)
	assert.Equal(t, 24, contains, "22 children of Web app and the two property schemas of Sandbox")

	assert.Equal(t, `{"level":1}`, f.bodies["POST "+apiPath(webApp, "warehouse_saved_queries/view-1/ancestors/")])
	for _, r := range f.requests {
		for _, banned := range []string{"persons", "session_recordings", "/query/", "/events/"} {
			assert.NotContains(t, r, banned)
		}
	}
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	first, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	again, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Equal(t, first, again)
}

func TestDiscoverFilterAndToggles(t *testing.T) {
	f := newFake(t)
	got, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{
		"projects": []any{"web APP"}, "include_event_properties": false, "include_warehouse": false, "include_batch_exports": false, "include_cohorts": false,
	}))
	require.NoError(t, err)
	assets := byMRN(got)
	assert.NotContains(t, assets, p+"project/posthog/67890")
	assert.Empty(t, assets[p+"event/posthog/12345."+evPageview].Schema)
	assert.Zero(t, f.requested("GET "+apiPath(webApp, "property_definitions/")+" event $pageview"))
	assert.Zero(t, f.requested("GET "+apiPath(webApp, "warehouse_tables/")))
	assert.Zero(t, f.requested("GET "+apiPath(webApp, "cohorts/")))
	assert.Zero(t, f.requested("GET "+apiPath(sandbox, "event_definitions/")))
	assert.Len(t, got.Assets, 1+3+2+2+4+2)

	// Without events, insights still name the events they read, but draw no edges from them.
	got, err = (&Source{}).Discover(context.Background(), f.config(map[string]any{"projects": []any{"12345"}, "include_events": false}))
	require.NoError(t, err)
	for _, e := range edges(got) {
		assert.NotContains(t, e, "event/posthog")
	}
}

func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, key := range []string{
		"GET " + apiPath(webApp, "cohorts/"),
		"GET " + apiPath(webApp, "property_definitions/") + " event Signed Up",
		"POST " + apiPath(webApp, "warehouse_saved_queries/view-1/ancestors/"),
	} {
		t.Run(key, func(t *testing.T) {
			f := newFake(t)
			f.status[key] = http.StatusForbidden
			_, err := (&Source{}).Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverPaginates(t *testing.T) {
	f := newFake(t)
	path := apiPath(webApp, "event_definitions/")
	all := f.routes["GET "+path].(map[string]any)["results"].([]any)
	var offsets []string
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			f.serve(w, r)
			return
		}
		offsets = append(offsets, r.URL.Query().Get("offset")+"/"+r.URL.Query().Get("limit"))
		next := "https://elsewhere.example/next"
		body := map[string]any{"count": 3, "next": next, "results": all[:2]}
		if r.URL.Query().Get("offset") == "2" {
			body = map[string]any{"count": 3, "next": nil, "results": all[2:]}
		}
		_ = json.NewEncoder(w).Encode(body)
	})
	got, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"projects": []any{"12345"}, "page_size": 2}))
	require.NoError(t, err)
	assert.Equal(t, []string{"/2", "2/2"}, offsets, "the offset is counted here and the next link, on another host, is never followed")
	assert.Contains(t, byMRN(got), p+"event/posthog/12345."+evCheckout)
}

func TestDiscoverCredentials(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"host": f.srv.URL, "api_key": "wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")

	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"host": f.srv.URL, "connection": "conn-1"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)

	// Connected: Marmot sets the access token next to the connection.
	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"host": f.srv.URL, "connection": "conn-1", "api_key": testKey, "projects": []any{"Sandbox"}})
	assert.NoError(t, err)
}

func TestQueryEvents(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query string
		kind  string
		want  []string
	}{
		{"trends", `{"kind":"InsightVizNode","source":{"kind":"TrendsQuery","series":[{"kind":"EventsNode","event":"b"},{"kind":"EventsNode","event":"a"},{"kind":"EventsNode","event":null}]}}`, "TrendsQuery", []string{"a", "b"}},
		{"funnel exclusions", `{"kind":"InsightVizNode","source":{"kind":"FunnelsQuery","series":[{"kind":"EventsNode","event":"x"}],"funnelsFilter":{"exclusions":[{"kind":"FunnelExclusionEventsNode","event":"y"}]}}}`, "FunnelsQuery", []string{"x", "y"}},
		{"retention", `{"kind":"InsightVizNode","source":{"kind":"RetentionQuery","retentionFilter":{"targetEntity":{"id":"start","type":"events"},"returningEntity":{"id":7,"type":"actions"}}}}`, "RetentionQuery", []string{"start"}},
		{"events table", `{"kind":"DataTableNode","source":{"kind":"EventsQuery","event":"clicked","select":["*"]}}`, "EventsQuery", []string{"clicked"}},
		{"sql", `{"kind":"DataVisualizationNode","source":{"kind":"HogQLQuery","query":"select event from events"}}`, "HogQLQuery", []string{}},
		{"none", ``, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.kind, queryKind(json.RawMessage(tc.query)))
			assert.Equal(t, tc.want, queryEvents(json.RawMessage(tc.query)))
		})
	}
}

func TestRolloutSummary(t *testing.T) {
	var f flagFilters
	assert.Equal(t, "no release conditions", rolloutSummary(f))
	require.NoError(t, json.Unmarshal([]byte(`{"aggregation_group_type_index":0,"groups":[{"properties":[{"key":"plan","value":"enterprise"},{"key":"size","value":5}],"rollout_percentage":12.5,"variant":"test"}]}`), &f))
	assert.Equal(t, "12.5% of groups matching 2 filters, variant test", rolloutSummary(f))
	assert.NotContains(t, rolloutSummary(f), "enterprise")
}
