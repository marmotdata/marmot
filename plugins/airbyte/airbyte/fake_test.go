package airbyte

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeAirbyte serves the parts of the Airbyte public API the plugin calls, from in-memory state, and records every request.
type fakeAirbyte struct {
	t *testing.T

	mu           sync.Mutex
	workspaces   []map[string]any
	sources      []map[string]any
	destinations []map[string]any
	connections  []map[string]any
	jobs         []map[string]any
	nextJobID    int64

	clientID, clientSecret string
	tokens                 int
	// failPath answers this path with failStatus.
	failPath   string
	failStatus int
	requests   []string
	// writes records every request that is not a GET.
	writes []string
}

const (
	wsID   = "11111111-1111-4111-8111-111111111111"
	srcID  = "22222222-2222-4222-8222-222222222222"
	dstID  = "33333333-3333-4333-8333-333333333333"
	connID = "44444444-4444-4444-8444-444444444444"
)

func newFake(t *testing.T) (*fakeAirbyte, *httptest.Server) {
	f := &fakeAirbyte{t: t, clientID: "client", clientSecret: "secret", nextJobID: 100}
	f.workspaces = []map[string]any{{"workspaceId": wsID, "name": "Analytics", "dataResidency": "auto"}}
	f.sources = []map[string]any{{
		"sourceId": srcID, "name": "Shop DB", "sourceType": "postgres", "definitionId": "decd338e-5647-4c0b-adf4-da0e75f5a750",
		"workspaceId": wsID, "createdAt": 1717969830, "configuration": map[string]any{"host": "shop-db.example.com", "port": 5432, "database": "shop", "username": "airbyte", "password": "**********"},
	}}
	f.destinations = []map[string]any{{
		"destinationId": dstID, "name": "Warehouse", "destinationType": "snowflake", "definitionId": "424892c4-daac-4491-b35d-c6688ba547ba",
		"workspaceId": wsID, "createdAt": 1717969831, "configuration": map[string]any{"host": "acme.snowflakecomputing.com", "database": "analytics", "schema": "raw", "warehouse": "load", "role": "loader"},
	}}
	f.connections = []map[string]any{{
		"connectionId": connID, "name": "Shop to warehouse", "sourceId": srcID, "destinationId": dstID, "workspaceId": wsID,
		"status": "active", "schedule": map[string]any{"scheduleType": "cron", "cronExpression": "0 0 * * * ?"},
		"namespaceDefinition": "destination", "prefix": "shop_", "nonBreakingSchemaUpdatesBehavior": "ignore",
		"createdAt": 1717969832, "tags": []any{map[string]any{"tagId": "55555555-5555-4555-8555-555555555555", "workspaceId": wsID, "name": "finance", "color": "FF0000"}},
		"configurations": map[string]any{"streams": []any{
			map[string]any{"name": "orders", "namespace": "public", "syncMode": "incremental_append", "cursorField": []any{"updated_at"}, "primaryKey": []any{[]any{"id"}},
				"selectedFields": []any{map[string]any{"fieldPath": []any{"id"}}, map[string]any{"fieldPath": []any{"email"}}, map[string]any{"fieldPath": []any{"total"}}},
				"mappers":        []any{map[string]any{"type": "hashing", "mapperConfiguration": map[string]any{"targetField": "email", "method": "SHA-256", "fieldNameSuffix": "_hashed"}}}},
			map[string]any{"name": "customers", "namespace": "public", "syncMode": "full_refresh_overwrite"},
		}},
	}}
	f.jobs = []map[string]any{{"jobId": 7, "status": "succeeded", "jobType": "sync", "startTime": "2026-12-01T00:00:00Z", "connectionId": connID, "rowsSynced": 10, "bytesSynced": 100}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAirbyte) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	}
	if f.failPath != "" && r.URL.Path == f.failPath {
		http.Error(w, `{"title":"boom"}`, f.failStatus)
		return
	}
	if r.URL.Path == "/applications/token" {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["client_id"] != f.clientID || body["client_secret"] != f.clientSecret || body["grant-type"] != "client_credentials" {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		f.tokens++
		writeJSON(w, map[string]any{"access_token": fmt.Sprintf("token-%d", f.tokens), "token_type": "Bearer", "expires_in": 180})
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer token-") && r.Header.Get("Authorization") != "Bearer static" {
		http.Error(w, "unauthorised", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/workspaces":
		f.page(w, q, filterWorkspaces(f.workspaces, q["workspaceIds"], "workspaceId"))
	case r.Method == http.MethodGet && r.URL.Path == "/sources":
		f.page(w, q, filterWorkspaces(f.sources, q["workspaceIds"], "workspaceId"))
	case r.Method == http.MethodGet && r.URL.Path == "/destinations":
		f.page(w, q, filterWorkspaces(f.destinations, q["workspaceIds"], "workspaceId"))
	case r.Method == http.MethodGet && r.URL.Path == "/connections":
		f.page(w, q, filterWorkspaces(f.connections, q["workspaceIds"], "workspaceId"))
	case strings.HasPrefix(r.URL.Path, "/connections/"):
		id := strings.TrimPrefix(r.URL.Path, "/connections/")
		conn := find(f.connections, "connectionId", id)
		if conn == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPatch {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if s, ok := body["status"]; ok {
				conn["status"] = s
			}
		}
		writeJSON(w, conn)
	case r.Method == http.MethodGet && r.URL.Path == "/jobs":
		var out []map[string]any
		for i := len(f.jobs) - 1; i >= 0; i-- {
			j := f.jobs[i]
			if c := q.Get("connectionId"); c != "" && j["connectionId"] != c {
				continue
			}
			if s := q.Get("status"); s != "" && j["status"] != s {
				continue
			}
			if s := q.Get("jobType"); s != "" && j["jobType"] != s {
				continue
			}
			out = append(out, j)
		}
		f.page(w, q, out)
	case r.Method == http.MethodPost && r.URL.Path == "/jobs":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.nextJobID++
		j := map[string]any{"jobId": f.nextJobID, "status": "pending", "jobType": body["jobType"], "startTime": "2026-12-02T00:00:00Z", "connectionId": body["connectionId"]}
		f.jobs = append(f.jobs, j)
		writeJSON(w, j)
	case strings.HasPrefix(r.URL.Path, "/jobs/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/jobs/"), 10, 64)
		var j map[string]any
		for _, candidate := range f.jobs {
			if fmt.Sprint(candidate["jobId"]) == strconv.FormatInt(id, 10) {
				j = candidate
			}
		}
		if j == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Method == http.MethodDelete {
			j["status"] = "cancelled"
		}
		writeJSON(w, j)
	default:
		http.Error(w, "not served", 599)
	}
}

func (f *fakeAirbyte) page(w http.ResponseWriter, q map[string][]string, all []map[string]any) {
	limit, _ := strconv.Atoi(first(q["limit"]))
	offset, _ := strconv.Atoi(first(q["offset"]))
	if limit == 0 {
		limit = 20
	}
	end := min(offset+limit, len(all))
	data := []map[string]any{}
	if offset < len(all) {
		data = all[offset:end]
	}
	writeJSON(w, map[string]any{"data": data})
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

func filterWorkspaces(list []map[string]any, ids []string, key string) []map[string]any {
	if len(ids) == 0 {
		return list
	}
	var out []map[string]any
	for _, item := range list {
		for _, id := range ids {
			if item[key] == id {
				out = append(out, item)
			}
		}
	}
	return out
}

func find(list []map[string]any, key, id string) map[string]any {
	for _, item := range list {
		if item[key] == id {
			return item
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
