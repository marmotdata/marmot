package census

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	gosync "sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const testToken = "census_test_token"

// fake is an in-process Census Activations API (v2) holding one workspace: a Snowflake and a PostgreSQL source; two SQL datasets; a segment with a cohort; a Salesforce and a Facebook activation; and five syncs reading a table, a dataset, a dbt model, a segment and a cohort. Shapes follow Census's published API reference.
type fake struct {
	mu       gosync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	fail     map[string]int
	requests []string
	queries  map[string][]string
	bodies   map[string]string
}

func page(data ...any) map[string]any {
	if data == nil {
		data = []any{}
	}
	return map[string]any{"status": "success", "data": data,
		"pagination": map[string]any{"total_records": len(data), "per_page": 100, "prev_page": nil, "page": 1, "next_page": nil, "last_page": 1}}
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{routes: map[string]any{}, fail: map[string]int{}, queries: map[string][]string{}, bodies: map[string]string{}}
	f.routes["GET /sources"] = page(
		map[string]any{"id": 2, "group_id": "wandering_aimlessly", "name": "shop-pg", "type": "postgres", "sync_engine": "basic", "created_at": "2025-02-01T00:00:00.000Z",
			"last_test_succeeded": true, "last_tested_at": "2026-12-01T00:00:00Z",
			"connection_details": map[string]any{"host": "PG.internal", "port": 5432, "user": "census", "database": "shop"}},
		map[string]any{"id": 1, "group_id": "wandering_aimlessly", "name": "warehouse", "type": "snowflake", "sync_engine": "advanced", "created_at": "2025-01-01T00:00:00.000Z",
			"last_test_succeeded": true, "last_tested_at": "2026-12-01T00:00:00Z",
			"connection_details": map[string]any{"account": "kelp", "user": "CENSUS", "warehouse": "CENSUS_WH", "use_keypair": true, "private_key": "-----BEGIN"}},
	)
	f.routes["GET /datasets"] = page(
		map[string]any{"name": "Contacts", "type": "sql", "id": 10, "resource_identifier": "dataset:contacts", "description": "Every CRM contact",
			"created_at": "2025-03-01T00:00:00.000Z", "updated_at": "2026-01-01T00:00:00.000Z", "cached_record_count": 1234,
			"columns": []any{
				map[string]any{"name": "ID", "data_type": "string", "can_be_upsert_key": true},
				map[string]any{"name": "EMAIL", "data_type": "string", "can_be_upsert_key": true},
			},
			"query": "select id, email from crm.contacts", "source_id": 1, "group_id": "wandering_aimlessly"},
		map[string]any{"name": "Orders", "type": "sql", "id": 11, "resource_identifier": "dataset:orders", "description": nil,
			"created_at": "2025-03-02T00:00:00.000Z", "updated_at": "2026-01-01T00:00:00.000Z", "cached_record_count": nil, "columns": []any{},
			"query": "select * from orders", "source_id": 2, "group_id": "wandering_aimlessly"},
	)
	f.routes["GET /sources/1/filter_segments"] = page(
		map[string]any{"type": "segment", "id": 40, "name": "Priority contacts", "model_id": 9, "dataset_id": 10, "query": "select * from contacts where score > 90",
			"record_count": 12540, "created_at": "2025-04-01T00:00:00.000Z", "updated_at": "2026-01-01T00:00:00.000Z", "resource_identifier": "segment:priority-contacts",
			"molecules": []any{}, "cohorts": []any{map[string]any{"id": 70, "name": "Treatment A", "percentage": 50, "is_control": false, "resource_identifier": "cohort:treatment-a"}}},
	)
	f.routes["GET /sources/2/filter_segments"] = page()
	f.routes["GET /activations"] = page(
		map[string]any{"id": "salesforce_prod", "name": "Salesforce prod", "group_id": "wandering_aimlessly",
			"source":      map[string]any{"id": 1, "name": "warehouse", "type": "snowflake"},
			"destination": map[string]any{"id": 20, "type": "salesforce", "created_at": "2025-04-01T00:00:00.000Z", "last_test_succeeded": true, "connection_details": map[string]any{"instance_url": "https://kelp.my.salesforce.com"}}},
		map[string]any{"id": "meta_ads", "name": "Meta ads", "group_id": "wandering_aimlessly",
			"source":      map[string]any{"id": 1, "name": "warehouse", "type": "snowflake"},
			"destination": map[string]any{"id": 21, "type": "facebook", "created_at": "2025-04-02T00:00:00.000Z", "connection_details": map[string]any{}}},
	)
	f.routes["GET /syncs"] = page(testSync(30), testSync(31), testSync(32), testSync(33), testSync(34))
	for _, n := range []int{30, 31, 32, 33, 34} {
		f.routes["GET /syncs/"+itoa(n)] = map[string]any{"status": "success", "data": testSync(n)}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func itoa(n int) string { return id(int64(n)) }

func colFrom(name string) map[string]any { return map[string]any{"type": "column", "data": name} }

func testSync(n int) map[string]any {
	base := map[string]any{"id": n, "created_at": "2025-05-01T00:00:00.000Z", "updated_at": "2026-01-01T00:00:00.000Z", "paused": false,
		"field_behavior": "specific_properties", "failed_run_notifications_enabled": true}
	switch n {
	case 30:
		base["label"], base["activation_id"], base["operation"], base["status"] = "Contacts to Salesforce", "salesforce_prod", "upsert", "up to date"
		base["source_attributes"] = map[string]any{"object": map[string]any{"type": "table", "table_catalog": "ANALYTICS", "table_schema": "CRM", "table_name": "CONTACTS"}}
		base["destination_attributes"] = map[string]any{"object": "Contact"}
		base["mappings"] = []any{
			map[string]any{"from": colFrom("EMAIL"), "to": "Email", "is_primary_identifier": false},
			map[string]any{"from": colFrom("ID"), "to": "External_Id__c", "is_primary_identifier": true},
			map[string]any{"from": map[string]any{"type": "constant_value", "data": map[string]any{"basic_type": "text", "value": "Census"}}, "to": "LeadSource", "is_primary_identifier": false},
			map[string]any{"from": map[string]any{"type": "liquid_template", "data": map[string]any{"liquid_template": "{{ record['FIRST_NAME'] }}"}}, "to": "FirstName", "is_primary_identifier": false},
		}
		base["mode"] = map[string]any{"type": "triggered", "triggers": map[string]any{"schedule": map[string]any{"frequency": "daily", "hour": 10, "minute": 30}}}
	case 31:
		base["label"], base["activation_id"], base["operation"], base["status"] = "Contacts to leads", "salesforce_prod", "update", "up to date"
		base["source_attributes"] = map[string]any{"object": map[string]any{"type": "business_object_source", "dataset_id": 10, "name": "Contacts", "query": "select id, email from crm.contacts"}}
		base["destination_attributes"] = map[string]any{"object": "Lead"}
		base["mappings"] = []any{map[string]any{"from": colFrom("EMAIL"), "to": "Email", "is_primary_identifier": true}}
		base["mode"] = map[string]any{"type": "triggered", "triggers": map[string]any{"schedule": map[string]any{"frequency": "expression", "cron_expression": "0 6 * * *"}}}
	case 32:
		base["label"], base["activation_id"], base["operation"], base["status"] = "Accounts to Salesforce", "salesforce_prod", "upsert", "failing"
		base["paused"] = true
		base["source_attributes"] = map[string]any{"object": map[string]any{"type": "model", "id": 18, "name": "dim_accounts", "dataset_id": 15,
			"description": "Accounts from dbt", "query": "select * from {{ ref('dim_accounts') }}", "compiled_query": "select * from analytics.marts.dim_accounts",
			"created_at": "2025-03-05T00:00:00.000Z", "columns": []any{map[string]any{"name": "ACCOUNT_ID", "type": "VARCHAR(256)"}, map[string]any{"name": "NAME", "type": "VARCHAR(256)"}}}}
		base["destination_attributes"] = map[string]any{"object": "Account"}
		base["mappings"] = []any{
			map[string]any{"from": colFrom("ACCOUNT_ID"), "to": "External_Id__c", "is_primary_identifier": true},
			map[string]any{"from": colFrom("NAME"), "to": "Name", "is_primary_identifier": false},
		}
		base["mode"] = map[string]any{"type": "triggered", "triggers": map[string]any{"dbt_cloud": map[string]any{"project_id": "12345", "job_id": "678"}}}
	case 33:
		base["label"], base["activation_id"], base["operation"], base["status"] = "Priority audience", "meta_ads", "mirror", "failing"
		base["source_attributes"] = map[string]any{"object": map[string]any{"type": "filter_segment_source", "filter_segment_id": 40, "filter_segment_name": "Priority contacts", "dataset_id": 10}}
		base["destination_attributes"] = map[string]any{}
		base["mappings"] = []any{map[string]any{"from": colFrom("EMAIL"), "to": "email", "is_primary_identifier": true}}
		base["mode"] = map[string]any{"type": "triggered", "triggers": map[string]any{}}
	case 34:
		base["label"], base["activation_id"], base["operation"], base["status"] = "Treatment audience", "meta_ads", "mirror", "up to date"
		base["source_attributes"] = map[string]any{"object": map[string]any{"type": "cohort_source", "cohort_id": 70}}
		base["destination_attributes"] = map[string]any{"object": "custom_audience"}
		base["mappings"] = []any{map[string]any{"from": colFrom("EMAIL"), "to": "email", "is_primary_identifier": true}}
		base["mode"] = map[string]any{"type": "triggered", "triggers": map[string]any{"schedule": map[string]any{"frequency": "weekly", "day": "Monday", "hour": 6, "minute": 0}}}
	}
	return base
}

func (f *fake) set(route string, data any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = data
}

func (f *fake) failWith(route string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[route] = code
}

func (f *fake) calls(route string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == route {
			n++
		}
	}
	return n
}

func (f *fake) body(route string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[route]
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	route := r.Method + " " + strings.TrimPrefix(r.URL.EscapedPath(), "/api/v2")
	f.requests = append(f.requests, route)
	f.queries[route] = append(f.queries[route], r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status": 401, "message": "Invalid credentials for the requested resource."})
		return
	}
	if body, _ := io.ReadAll(r.Body); len(body) > 0 {
		f.bodies[route] = string(body)
	}
	if code, ok := f.fail[route]; ok {
		writeJSON(w, code, map[string]any{"status": code, "message": "You are not authorized to use this feature or the feature is not available for your organization."})
		return
	}
	data, ok := f.routes[route]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": 404, "message": "Resource not found."})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/api/v2"}
}

func baseConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"access_token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
