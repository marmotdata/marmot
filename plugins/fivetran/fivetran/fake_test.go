package fivetran

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testKey    = "key_e2e"
	testSecret = "secret_e2e"
)

// fake is an in-process Fivetran REST API holding one account: a Snowflake destination with a PostgreSQL connection and a Salesforce connection, and a BigQuery destination with nothing set up.
type fake struct {
	mu       sync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	fail     map[string]int
	requests []string
	bodies   map[string]string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{routes: map[string]any{}, fail: map[string]int{}, bodies: map[string]string{}}
	f.routes["GET /v1/groups"] = map[string]any{"items": []any{
		map[string]any{"id": "group_wh", "name": "warehouse", "created_at": "2025-01-01T00:00:00Z"},
		map[string]any{"id": "group_lake", "name": "lake", "created_at": "2025-02-01T00:00:00Z"},
	}}
	f.routes["GET /v1/destinations/group_wh"] = map[string]any{
		"id": "group_wh", "group_id": "group_wh", "service": "snowflake", "region": "AWS_EU_WEST_1", "time_zone_offset": "0", "setup_status": "CONNECTED",
		"config": map[string]any{"host": "kelp.snowflakecomputing.com", "port": 443, "database": "analytics", "user": "fivetran", "password": "******"},
	}
	f.routes["GET /v1/groups/group_wh/connections"] = map[string]any{"items": []any{
		map[string]any{"id": "conn_pg", "service": "postgres", "schema": "shop_pg", "group_id": "group_wh", "paused": false},
		map[string]any{"id": "conn_sf", "service": "salesforce", "schema": "salesforce", "group_id": "group_wh", "paused": false},
	}}
	f.routes["GET /v1/connections/conn_pg"] = map[string]any{
		"id": "conn_pg", "service": "postgres", "schema": "shop_pg", "group_id": "group_wh", "paused": false,
		"status":         map[string]any{"setup_state": "connected", "sync_state": "scheduled", "update_state": "on_schedule"},
		"created_at":     "2025-03-01T00:00:00Z",
		"succeeded_at":   "2026-12-01T10:00:00Z",
		"failed_at":      "2026-11-30T10:00:00Z",
		"sync_frequency": 360, "schedule_type": "auto",
		"config": map[string]any{"host": "PG.internal", "port": 5432, "database": "shop", "user": "fivetran", "password": "******"},
	}
	f.routes["GET /v1/connections/conn_pg/schemas"] = map[string]any{
		"schema_change_handling": "ALLOW_COLUMNS",
		"schemas": map[string]any{
			"public": map[string]any{"name_in_destination": "shop_pg_public", "enabled": true, "tables": map[string]any{
				"orders": map[string]any{"name_in_destination": "orders", "enabled": true, "sync_mode": "SOFT_DELETE", "supports_columns_config": true, "columns": map[string]any{}},
				"audit":  map[string]any{"name_in_destination": "audit", "enabled": false, "supports_columns_config": true},
			}},
			"internal": map[string]any{"name_in_destination": "shop_pg_internal", "enabled": false, "tables": map[string]any{}},
		},
	}
	f.routes["GET /v1/connections/conn_pg/schemas/public/tables/orders/columns"] = map[string]any{"columns": map[string]any{
		"id":       map[string]any{"name_in_destination": "id", "enabled": true, "hashed": false, "is_primary_key": true, "target_data_type": "Long"},
		"email":    map[string]any{"name_in_destination": "email", "enabled": true, "hashed": true, "target_data_type": "String"},
		"internal": map[string]any{"name_in_destination": "internal", "enabled": false, "hashed": false},
	}}
	f.routes["GET /v1/connections/conn_sf"] = map[string]any{
		"id": "conn_sf", "service": "salesforce", "schema": "salesforce", "group_id": "group_wh", "paused": true,
		"status":     map[string]any{"setup_state": "connected", "sync_state": "paused", "update_state": "on_schedule"},
		"created_at": "2025-04-01T00:00:00Z", "sync_frequency": 1440, "schedule_type": "auto",
		"config": map[string]any{"base_url": "https://login.salesforce.com"},
	}
	f.routes["GET /v1/connections/conn_sf/schemas"] = map[string]any{
		"schema_change_handling": "ALLOW_ALL",
		"schemas": map[string]any{"salesforce": map[string]any{"name_in_destination": "salesforce", "enabled": true, "tables": map[string]any{
			"account": map[string]any{"name_in_destination": "account", "enabled": true, "sync_mode": "HISTORY", "supports_columns_config": false, "columns": map[string]any{
				"Id": map[string]any{"name_in_destination": "id", "enabled": true, "hashed": false, "is_primary_key": true},
			}},
		}}},
	}
	f.routes["GET /v1/destinations/group_lake"] = notFound{}
	f.routes["GET /v1/groups/group_lake/connections"] = map[string]any{"items": []any{}}

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

type notFound struct{}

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

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	route := r.Method + " " + r.URL.EscapedPath()
	f.requests = append(f.requests, route)
	if key, secret, ok := r.BasicAuth(); !ok || key != testKey || secret != testSecret {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "AuthFailed", "message": "bad credentials"})
		return
	}
	if r.Body != nil {
		body, _ := io.ReadAll(r.Body)
		if len(body) > 0 {
			f.bodies[route] = string(body)
		}
	}
	if code, ok := f.fail[route]; ok {
		writeJSON(w, code, map[string]any{"code": "Error", "message": "injected failure"})
		return
	}
	data, ok := f.routes[route]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": "NotFound", "message": "no route " + route})
		return
	}
	if _, nf := data.(notFound); nf {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": "NotFound_Destination", "message": "Destination not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": "Success", "data": data})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL}
}

func baseConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"api_key": testKey, "api_secret": testSecret}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

