package hightouch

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

const testKey = "ht_test_key"

// fake is an in-process Hightouch REST API holding one workspace: a Snowflake and a PostgreSQL source; a table model, a dbt model and a SQL model; a Salesforce and a Facebook destination; and three syncs. Shapes follow Hightouch's published API reference.
type fake struct {
	mu       gosync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	fail     map[string]int
	requests []string
	queries  map[string][]string
	bodies   map[string]string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{routes: map[string]any{}, fail: map[string]int{}, queries: map[string][]string{}, bodies: map[string]string{}}
	f.routes["GET /sources"] = map[string]any{"hasMore": false, "data": []any{
		map[string]any{"id": 2, "name": "shop-pg", "slug": "shop-pg", "workspaceId": 1, "type": "postgres", "createdAt": "2025-02-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
			"configuration": map[string]any{"host": "PG.internal", "port": "5432", "user": "hightouch", "database": "shop"}},
		map[string]any{"id": 1, "name": "warehouse", "slug": "warehouse", "workspaceId": 1, "type": "snowflake", "createdAt": "2025-01-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
			"configuration": map[string]any{"account": "kelp", "warehouse": "HT_WH", "database": "ANALYTICS", "user": "HIGHTOUCH", "privateKey": "-----BEGIN"}},
	}}
	f.routes["GET /models"] = map[string]any{"hasMore": false, "data": []any{
		map[string]any{"id": 10, "name": "Contacts", "slug": "contacts", "description": "Every CRM contact", "workspaceId": 1, "primaryKey": "ID", "sourceId": 1, "queryType": "table",
			"createdAt": "2025-03-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z", "tags": map[string]any{"team": "growth"}, "isSchema": false, "isGeneralModel": false,
			"table": map[string]any{"name": "CRM.CONTACTS"}, "syncs": []any{30}, "lastRunSize": 1234},
		map[string]any{"id": 11, "name": "Accounts", "slug": "accounts", "description": nil, "workspaceId": 1, "primaryKey": "ACCOUNT_ID", "sourceId": 1, "queryType": "dbt",
			"createdAt": "2025-03-02T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z", "tags": map[string]any{}, "isSchema": false, "isGeneralModel": false,
			"dbt":   map[string]any{"dbtUniqueId": "model.shop.dim_accounts", "compiledSql": "select 1", "rawSql": "select 1", "database": "ANALYTICS", "schema": "MARTS", "name": "dim_accounts", "modelId": 4},
			"syncs": []any{31}, "lastRunSize": 99},
		map[string]any{"id": 12, "name": "Big spenders", "slug": "big-spenders", "description": "", "workspaceId": 1, "primaryKey": "user_id", "sourceId": 2, "queryType": "raw_sql",
			"createdAt": "2025-03-03T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z", "tags": map[string]any{}, "isSchema": false, "isGeneralModel": false,
			"raw": map[string]any{"sql": "select user_id, email from users where spend > 100"}, "syncs": []any{32}, "lastRunSize": nil},
	}}
	f.routes["GET /destinations"] = map[string]any{"hasMore": false, "data": []any{
		map[string]any{"id": 20, "name": "Salesforce prod", "slug": "salesforce-prod", "workspaceId": 1, "type": "salesforce", "createdAt": "2025-04-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
			"configuration": map[string]any{"instanceUrl": "https://kelp.my.salesforce.com"}, "redactedFields": []any{"refreshToken"}, "syncs": []any{30, 31}},
		map[string]any{"id": 21, "name": "Meta ads", "slug": "meta-ads", "workspaceId": 1, "type": "facebook", "createdAt": "2025-04-02T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
			"configuration": map[string]any{}, "redactedFields": []any{}, "syncs": []any{32}},
	}}
	f.routes["GET /syncs"] = map[string]any{"hasMore": false, "data": []any{testSync(30), testSync(31), testSync(32)}}
	for _, n := range []int{30, 31, 32} {
		f.routes["GET /syncs/"+itoa(n)] = testSync(n)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func itoa(n int) string { return id(int64(n)) }

func testSync(n int) map[string]any {
	base := map[string]any{"id": n, "slug": "", "workspaceId": 1, "createdAt": "2025-05-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
		"createdBy": map[string]any{"id": 1, "name": "Jane Doe", "email": "jane@example.com"}, "updatedBy": nil,
		"referencedColumns": []any{}, "externalSegment": map[string]any{}, "tags": map[string]any{}, "syncTemplateId": nil, "syncTemplateOverrides": nil}
	switch n {
	case 30:
		base["slug"], base["modelId"], base["destinationId"], base["primaryKey"] = "contacts-to-salesforce", 10, 20, "ID"
		base["configuration"] = map[string]any{"mode": "upsert", "object": "Contact",
			"mappings": []any{
				map[string]any{"from": "EMAIL", "to": "Email", "type": "standard"},
				map[string]any{"from": "FIRST_NAME", "to": "FirstName", "type": "standard"},
				map[string]any{"from": "Hightouch", "to": "LeadSource", "type": "static"},
			},
			"externalIdMapping": map[string]any{"from": "ID", "to": "External_Id__c", "type": "standard"}}
		base["schedule"] = map[string]any{"type": "interval", "schedule": map[string]any{"interval": map[string]any{"unit": "day", "quantity": 1}}}
		base["status"], base["disabled"], base["lastRunAt"] = "success", false, "2026-12-01T10:00:00.000Z"
		base["tags"] = map[string]any{"team": "growth"}
	case 31:
		base["slug"], base["modelId"], base["destinationId"], base["primaryKey"] = "accounts-to-salesforce", 11, 20, "ACCOUNT_ID"
		base["configuration"] = map[string]any{"mode": "update", "object": "Account",
			"mappings": []any{map[string]any{"from": "NAME", "to": "Name", "type": "standard"}}}
		base["schedule"] = map[string]any{"type": "cron", "schedule": map[string]any{"expression": "0 6 * * *"}}
		base["status"], base["disabled"], base["lastRunAt"] = "success", false, "2026-12-01T06:00:00.000Z"
	case 32:
		base["slug"], base["modelId"], base["destinationId"], base["primaryKey"] = "spenders-audience", 12, 21, "user_id"
		base["configuration"] = map[string]any{"audienceName": "Big spenders"}
		base["schedule"] = nil
		base["status"], base["disabled"], base["lastRunAt"] = "failed", true, "2026-11-30T10:00:00.000Z"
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
	route := r.Method + " " + strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1")
	f.requests = append(f.requests, route)
	f.queries[route] = append(f.queries[route], r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Authentication error", "details": "No authorization header found"})
		return
	}
	if body, _ := io.ReadAll(r.Body); len(body) > 0 {
		f.bodies[route] = string(body)
	}
	if code, ok := f.fail[route]; ok {
		writeJSON(w, code, map[string]any{"message": "Forbidden", "details": "User is not permitted to access resource."})
		return
	}
	data, ok := f.routes[route]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not found"})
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
	return &Source{baseURL: f.srv.URL + "/api/v1"}
}

func baseConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"api_key": testKey}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
