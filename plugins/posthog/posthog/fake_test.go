package posthog

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testKey = "phx_test_key"
	orgID   = "0190a0b4-0000-7000-8000-00000000000a"
	webApp  = 12345
	sandbox = 67890

	evPageview = "0188a1b2-0000-7000-8000-000000000001"
	evSignedUp = "0188a1b2-0000-7000-8000-000000000002"
	evCheckout = "0188a1b2-0000-7000-8000-000000000003"
)

var (
	ada   = map[string]any{"id": 1, "uuid": "u-1", "first_name": "Ada", "last_name": "Lovelace", "email": "ada@kelp.example"}
	grace = map[string]any{"id": 2, "uuid": "u-2", "first_name": "Grace", "last_name": "Hopper", "email": "grace@kelp.example"}
)

// fake is an in-process PostHog API holding one organization with two projects: Web app, with events, insights, dashboards, cohorts, flags, a warehouse and batch exports, and an empty Sandbox.
type fake struct {
	mu       sync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	status   map[string]int
	requests []string
	bodies   map[string]string
	patch    func(path string, body map[string]any) any
}

func pageOf(items ...any) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"count": len(items), "next": nil, "previous": nil, "results": items}
}

func props(names ...any) map[string]any {
	var out []any
	for i := 0; i+2 < len(names); i += 3 {
		pd := map[string]any{"id": "pd-" + names[i].(string), "name": names[i], "property_type": names[i+1], "is_numerical": names[i+1] == "Numeric", "verified": false, "tags": []any{}}
		if names[i+2] != nil {
			pd["description"] = names[i+2]
		}
		out = append(out, pd)
	}
	return pageOf(out...)
}

func apiPath(id int, name string) string { return "/api/projects/" + strconv.Itoa(id) + "/" + name }

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{routes: map[string]any{}, status: map[string]int{}, bodies: map[string]string{}}
	r := f.routes
	r["GET /api/organizations/"] = pageOf(map[string]any{"id": orgID, "name": "Kelp Labs", "slug": "kelp"})
	r["GET /api/organizations/"+orgID+"/projects/"] = pageOf(
		map[string]any{"id": webApp, "uuid": "0190-web", "organization": orgID, "name": "Web app", "timezone": "Europe/London", "tags": []any{"production"}, "api_token": "phc_public"},
		map[string]any{"id": sandbox, "uuid": "0190-sbx", "organization": orgID, "name": "Sandbox", "timezone": "UTC", "tags": []any{}},
	)
	r["GET "+apiPath(webApp, "event_definitions/")] = pageOf(
		map[string]any{"id": evPageview, "name": "$pageview", "description": "A page was viewed", "tags": []any{"core"}, "verified": true, "hidden": false, "owner": ada, "created_at": "2025-01-10T09:00:00Z", "last_seen_at": "2026-12-20T08:00:00Z"},
		map[string]any{"id": evSignedUp, "name": "Signed Up", "description": nil, "tags": []any{}, "verified": false, "hidden": nil, "owner": nil, "created_at": "2025-02-01T10:00:00Z"},
		map[string]any{"id": evCheckout, "name": "checkout completed", "description": "Order paid", "tags": []any{}, "verified": false, "owner": grace, "created_at": "2025-03-01T11:00:00Z"},
	)
	r["GET "+apiPath(webApp, "property_definitions/")+" event $pageview"] = props("$current_url", "String", "Page URL", "$browser", "String", nil)
	r["GET "+apiPath(webApp, "property_definitions/")+" event Signed Up"] = props("plan", "String", nil, "$browser", "String", nil)
	r["GET "+apiPath(webApp, "property_definitions/")+" event checkout completed"] = props("revenue", "Numeric", "Order value in GBP", "currency", nil, nil)
	r["GET "+apiPath(webApp, "property_definitions/")+" event"] = props("revenue", "Numeric", "Order value in GBP", "plan", "String", nil, "currency", nil, nil, "$current_url", "String", "Page URL", "$browser", "String", nil)
	r["GET "+apiPath(webApp, "property_definitions/")+" person"] = props("signup_date", "DateTime", nil, "email", "String", "Work email", "plan_tier", "String", nil)
	r["GET "+apiPath(webApp, "dashboards/")] = pageOf(
		map[string]any{"id": 201, "name": "Growth", "description": "Weekly growth numbers", "tags": []any{"growth"}, "created_at": "2025-04-01T00:00:00Z", "created_by": ada, "deleted": false, "pinned": true},
		map[string]any{"id": 202, "name": "Product", "description": "", "tags": []any{}, "created_at": "2025-04-02T00:00:00Z", "created_by": grace, "deleted": false},
	)
	r["GET "+apiPath(webApp, "insights/")] = pageOf(
		map[string]any{"id": 101, "short_id": "AbC12xYz", "name": "Weekly pageviews", "description": "Pageviews per week", "tags": []any{"growth"}, "created_at": "2025-04-03T00:00:00Z", "created_by": ada,
			"query":           map[string]any{"kind": "InsightVizNode", "source": map[string]any{"kind": "TrendsQuery", "series": []any{map[string]any{"kind": "EventsNode", "event": "$pageview", "math": "total"}, map[string]any{"kind": "ActionsNode", "id": 5}}}},
			"dashboard_tiles": []any{map[string]any{"id": 1, "dashboard_id": 201, "deleted": false}}, "dashboards": []any{201}},
		map[string]any{"id": 102, "short_id": "FuNn3l01", "name": nil, "derived_name": "Signed Up to checkout completed", "description": nil, "tags": []any{}, "created_at": "2025-04-04T00:00:00Z", "created_by": nil,
			"query":           map[string]any{"kind": "InsightVizNode", "source": map[string]any{"kind": "FunnelsQuery", "series": []any{map[string]any{"kind": "EventsNode", "event": "Signed Up"}, map[string]any{"kind": "EventsNode", "event": "checkout completed"}}}},
			"dashboard_tiles": []any{map[string]any{"id": 2, "dashboard_id": 201, "deleted": false}, map[string]any{"id": 3, "dashboard_id": 202, "deleted": true}}},
		map[string]any{"id": 103, "short_id": "SqL00001", "name": "Revenue by plan", "tags": []any{}, "created_at": "2025-04-05T00:00:00Z", "created_by": grace,
			"query": map[string]any{"kind": "DataVisualizationNode", "source": map[string]any{"kind": "HogQLQuery", "query": "select properties.plan, sum(properties.revenue) from events group by 1"}}, "dashboard_tiles": []any{}},
		map[string]any{"id": 104, "short_id": "ReTn0001", "name": "Retention", "tags": []any{}, "created_at": "2025-04-06T00:00:00Z", "created_by": grace,
			"query": map[string]any{"kind": "InsightVizNode", "source": map[string]any{"kind": "RetentionQuery", "retentionFilter": map[string]any{
				"targetEntity": map[string]any{"id": "Signed Up", "name": "Signed Up", "type": "events"}, "returningEntity": map[string]any{"id": "$pageview", "type": "events"}},
				"properties": []any{map[string]any{"kind": "EventsNode", "event": "legacy_event"}}}},
			"dashboard_tiles": []any{map[string]any{"id": 4, "dashboard_id": 202, "deleted": false}}},
	)
	r["GET "+apiPath(webApp, "cohorts/")] = pageOf(
		map[string]any{"id": 301, "name": "Power users", "description": "Active 5 of 7 days", "is_static": false, "cohort_type": "behavioral", "created_at": "2025-05-01T00:00:00Z", "created_by": ada, "deleted": false, "count": 1234},
		map[string]any{"id": 302, "name": "Beta list", "description": "", "is_static": true, "cohort_type": "static", "created_at": "2025-05-02T00:00:00Z", "created_by": grace, "deleted": false, "count": 40},
	)
	r["GET "+apiPath(webApp, "feature_flags/")] = pageOf(
		map[string]any{"id": 401, "key": "new-checkout", "name": "New checkout flow", "active": true, "archived": false, "deleted": false, "version": 3, "tags": []any{"checkout"}, "created_at": "2025-06-01T00:00:00Z", "created_by": grace,
			"filters": map[string]any{"groups": []any{
				map[string]any{"properties": []any{map[string]any{"key": "email", "value": "vip@customer.example", "type": "person", "operator": "exact"}}, "rollout_percentage": 100},
				map[string]any{"properties": []any{}, "rollout_percentage": 25},
			}}},
		map[string]any{"id": 402, "key": "pricing-test", "name": "", "active": false, "archived": false, "deleted": false, "version": 1, "tags": []any{}, "created_at": "2025-06-02T00:00:00Z", "created_by": ada,
			"filters": map[string]any{"groups": []any{map[string]any{"properties": []any{}, "rollout_percentage": nil}},
				"multivariate": map[string]any{"variants": []any{map[string]any{"key": "control", "rollout_percentage": 50}, map[string]any{"key": "test", "rollout_percentage": 50}}}}},
	)
	r["GET "+apiPath(webApp, "external_data_sources/")] = pageOf(
		map[string]any{"id": "src-pg", "source_type": "Postgres", "prefix": "shop", "status": "Completed", "job_inputs": map[string]any{"host": "PG.Internal", "port": "6543", "database": "shop", "schema": "public", "user": "posthog", "password": "********"}},
		map[string]any{"id": "src-stripe", "source_type": "Stripe", "prefix": nil, "status": "Completed", "job_inputs": map[string]any{"stripe_account_id": "acct_1"}},
	)
	r["GET "+apiPath(webApp, "warehouse_tables/")] = pageOf(
		map[string]any{"id": "tbl-1", "name": "shop_orders", "format": "Delta", "url_pattern": "", "external_data_source": map[string]any{"id": "src-pg", "source_type": "Postgres", "status": "Completed"}, "external_schema": map[string]any{"id": "sch-1", "name": "orders"},
			"columns": []any{map[string]any{"key": "id", "name": "id", "type": "integer", "schema_valid": true}, map[string]any{"key": "total", "name": "total", "type": "float", "schema_valid": true}}},
		map[string]any{"id": "tbl-2", "name": "stripe_charge", "format": "Delta", "external_data_source": map[string]any{"id": "src-stripe", "source_type": "Stripe"}, "external_schema": map[string]any{"id": "sch-2", "name": "Charge"},
			"columns": []any{map[string]any{"key": "id", "name": "id", "type": "string"}}},
		map[string]any{"id": "tbl-3", "name": "s3_clicks", "format": "Parquet", "url_pattern": "https://kelp-raw.s3.eu-west-1.amazonaws.com/clicks/*.parquet", "external_data_source": nil, "external_schema": nil,
			"credential": map[string]any{"id": "cred-1", "access_key": "AKIA0000", "access_secret": ""},
			"columns":    []any{map[string]any{"key": "ts", "name": "ts", "type": "datetime"}}},
	)
	r["GET "+apiPath(webApp, "warehouse_saved_queries/")] = pageOf(
		map[string]any{"id": "view-1", "name": "order_facts", "description": "Orders joined with charges", "tags": []any{"finance"}, "columns": []any{map[string]any{"key": "id", "name": "id", "type": "integer"}},
			"sync_frequency": "24hour", "is_materialized": true, "created_at": "2025-07-01T00:00:00Z", "created_by": grace, "deleted": false, "is_test": false, "status": "Completed", "last_run_at": "2026-12-20T00:00:00Z"},
		map[string]any{"id": "view-2", "name": "tmp_check", "description": "", "tags": []any{}, "columns": []any{}, "is_test": true, "created_at": "2026-12-19T00:00:00Z"},
	)
	r["POST "+apiPath(webApp, "warehouse_saved_queries/view-1/ancestors/")] = map[string]any{"ancestors": []any{"tbl-2", "tbl-1", "gone-id"}}
	r["GET "+apiPath(webApp, "batch_exports/")] = pageOf(
		map[string]any{"id": "be-1", "name": "Events to Snowflake", "model": "events", "interval": "hour", "paused": false, "created_at": "2025-08-01T00:00:00Z",
			"destination": map[string]any{"type": "Snowflake", "config": map[string]any{"account": "kelp", "database": "analytics", "schema": "posthog", "table_name": "events", "warehouse": "wh", "user": "posthog"}},
			"latest_runs": []any{map[string]any{"id": "run-2", "status": "Running"}, map[string]any{"id": "run-1", "status": "Failed", "latest_error": "Snowflake: insufficient privileges", "finished_at": "2026-12-20T07:00:00Z"}}},
		map[string]any{"id": "be-2", "name": "Persons to S3", "model": "persons", "interval": "day", "paused": true, "created_at": "2025-08-02T00:00:00Z",
			"destination": map[string]any{"type": "AwsS3", "config": map[string]any{"bucket_name": "kelp-exports", "region": "eu-west-1", "prefix": "persons/"}}, "latest_runs": []any{}},
		map[string]any{"id": "be-3", "name": "Webhook", "model": "events", "interval": "hour", "paused": false, "created_at": "2025-08-03T00:00:00Z",
			"destination": map[string]any{"type": "HTTP", "config": map[string]any{"url": "https://hooks.kelp.example"}}, "latest_runs": []any{map[string]any{"id": "run-9", "status": "Completed"}}},
	)
	for _, path := range []string{"event_definitions/", "dashboards/", "insights/", "cohorts/", "feature_flags/", "external_data_sources/", "warehouse_tables/", "warehouse_saved_queries/", "batch_exports/"} {
		r["GET "+apiPath(sandbox, path)] = pageOf()
	}
	r["GET "+apiPath(sandbox, "property_definitions/")+" event"] = pageOf()
	r["GET "+apiPath(sandbox, "property_definitions/")+" person"] = pageOf()

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	if r.URL.Path == apiPath(webApp, "property_definitions/") || r.URL.Path == apiPath(sandbox, "property_definitions/") {
		key += " " + r.URL.Query().Get("type")
		if names := r.URL.Query().Get("event_names"); names != "" {
			var list []string
			_ = json.Unmarshal([]byte(names), &list)
			if len(list) == 1 && r.URL.Query().Get("filter_by_event_names") == "true" {
				key += " " + list[0]
			}
		}
	}
	f.requests = append(f.requests, key)
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"authentication_error","code":"authentication_failed","detail":"Personal API key found in request is invalid."}`))
		return
	}
	if code := f.status[key]; code != 0 {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"type":"invalid_request","code":"permission_denied","detail":"API key missing required scope"}`))
		return
	}
	if r.Method == http.MethodPatch && f.patch != nil {
		body, _ := io.ReadAll(r.Body)
		f.bodies[key] = string(body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.patch(r.URL.Path, m))
		return
	}
	resp, ok := f.routes[key]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"type":"invalid_request","code":"not_found","detail":"Not found."}`))
		return
	}
	if r.Method == http.MethodPost {
		body, _ := io.ReadAll(r.Body)
		f.bodies[key] = string(body)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"host": f.srv.URL, "api_key": testKey, "tags": []any{"e2e"}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) requested(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == key {
			n++
		}
	}
	return n
}
