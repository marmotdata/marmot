package dataform

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
)

const (
	testProject = "acme-analytics"
	testRepo    = "projects/acme-analytics/locations/us-central1/repositories/analytics"
	testCR      = testRepo + "/compilationResults/prod-1"
	testToken   = "test-access-token"
)

func tgt(db, schema, name string) map[string]any {
	return map[string]any{"database": db, "schema": schema, "name": name}
}

// fake is an in-process Dataform and Data Lineage API holding one repository, analytics, released from main by the production release config, with two workflow configs and a compilation of a small order pipeline. Shapes follow the v1 discovery documents.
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
	loc := "/v1/projects/acme-analytics/locations/us-central1"
	f.routes["GET "+loc+"/repositories"] = map[string]any{"repositories": []any{
		map[string]any{
			"name": testRepo, "displayName": "Analytics", "createTime": "2026-01-05T10:00:00Z",
			"serviceAccount":    "dataform-runner@acme-analytics.iam.gserviceaccount.com",
			"gitRemoteSettings": map[string]any{"url": "https://github.com/acme/analytics.git", "defaultBranch": "main", "tokenStatus": "VALID"},
			"labels":            map[string]any{"team": "data"},
		},
	}}
	f.routes["GET /v1/"+testRepo+"/releaseConfigs"] = map[string]any{"releaseConfigs": []any{
		map[string]any{"name": testRepo + "/releaseConfigs/production", "gitCommitish": "main", "cronSchedule": "0 * * * *", "releaseCompilationResult": testCR},
	}}
	f.routes["GET /v1/"+testRepo+"/workflowConfigs"] = map[string]any{"workflowConfigs": []any{
		map[string]any{
			"name": testRepo + "/workflowConfigs/nightly", "releaseConfig": testRepo + "/releaseConfigs/production",
			"cronSchedule": "0 2 * * *", "timeZone": "Europe/London", "createTime": "2026-01-06T10:00:00Z",
			"invocationConfig":                map[string]any{"includedTags": []any{"daily"}, "transitiveDependenciesIncluded": true},
			"recentScheduledExecutionRecords": []any{map[string]any{"executionTime": "2026-12-19T02:00:00Z", "workflowInvocation": testRepo + "/workflowInvocations/inv-1"}},
		},
		map[string]any{"name": testRepo + "/workflowConfigs/hourly", "releaseConfig": testRepo + "/releaseConfigs/production", "cronSchedule": "15 * * * *"},
	}}
	f.routes["GET /v1/"+testCR+":query"] = map[string]any{"compilationResultActions": []any{
		map[string]any{"target": tgt("acme-raw", "shop", "orders"), "filePath": "definitions/sources/orders.sqlx",
			"declaration": map[string]any{"relationDescriptor": map[string]any{"description": "Orders as the shop writes them"}}},
		map[string]any{"target": tgt(testProject, "staging", "stg_orders"), "filePath": "definitions/staging/stg_orders.sqlx",
			"relation": map[string]any{
				"relationType": "TABLE", "tags": []any{"daily"}, "selectQuery": "select * from `acme-raw.shop.orders`",
				"dependencyTargets": []any{tgt("acme-raw", "shop", "orders")},
				"relationDescriptor": map[string]any{"description": "Cleaned orders", "columns": []any{
					map[string]any{"path": []any{"order_id"}, "description": "Order key"},
					map[string]any{"path": []any{"customer", "email"}, "description": "Customer email"},
				}},
			}},
		map[string]any{"target": tgt(testProject, "ops", "refresh_stats"), "filePath": "definitions/ops/refresh.sqlx",
			"operations": map[string]any{"queries": []any{"call ops.refresh()"}, "dependencyTargets": []any{tgt(testProject, "staging", "stg_orders")}}},
		map[string]any{"target": tgt(testProject, "marts", "fct_orders"), "filePath": "definitions/marts/fct_orders.sqlx",
			"relation": map[string]any{
				"relationType": "INCREMENTAL_TABLE", "tags": []any{"daily", "finance"},
				"dependencyTargets":      []any{tgt(testProject, "ops", "refresh_stats")},
				"incrementalTableConfig": map[string]any{"uniqueKeyParts": []any{"order_id"}},
				"partitionExpression":    "DATE(ordered_at)", "clusterExpressions": []any{"customer_id"},
			}},
		map[string]any{"target": tgt(testProject, "marts", "orders_v"), "filePath": "definitions/marts/orders_v.sqlx",
			"relation": map[string]any{"relationType": "VIEW", "dependencyTargets": []any{tgt(testProject, "marts", "fct_orders")}}},
		map[string]any{"target": tgt(testProject, "marts", "daily_mv"), "filePath": "definitions/marts/daily_mv.sqlx",
			"relation": map[string]any{"relationType": "MATERIALIZED_VIEW", "disabled": true, "dependencyTargets": []any{tgt(testProject, "marts", "fct_orders")}}},
		map[string]any{"target": tgt(testProject, "marts", "manual_load"), "filePath": "definitions/marts/manual_load.sqlx",
			"operations": map[string]any{"hasOutput": true, "dependencyTargets": []any{tgt("acme-raw", "shop", "orders")},
				"relationDescriptor": map[string]any{"description": "Loaded by a script"}}},
		map[string]any{"target": tgt(testProject, "assertions", "fct_orders_assertions_uniqueKey_0"), "filePath": "definitions/marts/fct_orders.sqlx",
			"assertion": map[string]any{"parentAction": tgt(testProject, "marts", "fct_orders"), "tags": []any{"daily"},
				"dependencyTargets": []any{tgt(testProject, "marts", "fct_orders")}}},
		map[string]any{"target": tgt(testProject, "assertions", "orders_not_empty"), "filePath": "definitions/assertions/orders_not_empty.sqlx",
			"assertion": map[string]any{"dependencyTargets": []any{tgt(testProject, "marts", "orders_v")},
				"relationDescriptor": map[string]any{"description": "The view has rows"}}},
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.requests = append(f.requests, key)
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.bodies[key] = string(body)
	if code, ok := f.fail[key]; ok {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"error":{"status":"FAILED","message":"injected"}}`))
		return
	}
	// A Data Lineage search is keyed by the entity it asks about.
	if strings.HasSuffix(r.URL.Path, ":searchLinks") {
		var req map[string]map[string]string
		_ = json.Unmarshal(body, &req)
		if e, ok := req["target"]; ok {
			key += " target=" + e["fullyQualifiedName"]
		} else if e, ok := req["source"]; ok {
			key += " source=" + e["fullyQualifiedName"]
		}
	}
	resp, ok := f.routes[key]
	if !ok {
		if strings.HasSuffix(key, ":searchLinks") || strings.Contains(key, ":searchLinks ") {
			resp = map[string]any{}
		} else {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":404,"status":"NOT_FOUND","message":"not found"}}`))
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (f *fake) set(key string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key] = v
}

func (f *fake) failWith(key string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[key] = code
}

func (f *fake) count(key string) int {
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

func (f *fake) source() *Source {
	return &Source{dataformURL: f.srv.URL, lineageURL: f.srv.URL, tokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: testToken, TokenType: "Bearer"})}
}

func baseConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"project_id": testProject, "location": "us-central1"}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
