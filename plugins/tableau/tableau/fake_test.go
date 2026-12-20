package tableau

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	fakeToken  = "fake-session"
	fakeSiteID = "5ee1f0c0-0000-4000-8000-000000000001"
	wbID       = "a0000001-0000-4000-8000-000000000001"
	dsID       = "d5000001-0000-4000-8000-000000000001"
	jobID      = "f0000001-0000-4000-8000-000000000001"
	projSales  = "11111111-1111-4111-8111-111111111111"
	projOther  = "33333333-3333-4333-8333-333333333333"
)

// fakeTableau serves the REST and Metadata API calls the plugin makes, from in-memory state the tests change.
type fakeTableau struct {
	t      *testing.T
	server *httptest.Server

	mu            sync.Mutex
	published     []map[string]any
	workbooks     []map[string]any
	graphQLErrors []map[string]any
	failGraphQL   bool
	tags          map[string][]string
	wbProject     reference
	wbUpdated     string
	job           map[string]any
	failedJobs    []map[string]any
	refreshed     []string
	cancelled     []string
	signIns       int
	signOuts      int
	userAgents    []string
	lastSignIn    map[string]any
}

func newFake(t *testing.T) *fakeTableau {
	f := &fakeTableau{
		t:         t,
		tags:      map[string][]string{wbID: {"kpi"}},
		wbProject: reference{ID: projSales, Name: "Sales"},
		wbUpdated: "2026-12-02T10:00:00Z",
		job: map[string]any{"id": jobID, "mode": "Asynchronous", "type": "RefreshExtract", "progress": "40", "createdAt": "2026-12-19T10:00:00Z",
			"startedAt": "2026-12-19T10:00:05Z", "extractRefreshJob": map[string]any{"notes": "", "datasource": map[string]any{"id": dsID, "name": "Orders"}}},
	}
	f.published = []map[string]any{publishedOrders()}
	f.workbooks = []map[string]any{salesWorkbook()}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeTableau) config() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"server_url": f.server.URL, "site": "e2e", "token_name": "marmot", "token_secret": "secret",
		"tools": map[string]any{"projects": []any{"Sales"}},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeTableau) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.userAgents = append(f.userAgents, r.UserAgent())
	body, _ := io.ReadAll(r.Body)
	site := "/api/3.24/sites/" + fakeSiteID

	if r.URL.Path == "/api/3.24/auth/signin" && r.Method == http.MethodPost {
		f.signIns++
		_ = json.Unmarshal(body, &f.lastSignIn)
		writeJSON(w, 200, map[string]any{"credentials": map[string]any{"token": fakeToken, "site": map[string]any{"id": fakeSiteID, "contentUrl": "e2e"}, "user": map[string]any{"id": "u1"}}})
		return
	}
	if r.Header.Get("X-Tableau-Auth") != fakeToken {
		writeJSON(w, 401, map[string]any{"error": map[string]any{"code": "401002", "summary": "Unauthorized Access"}})
		return
	}
	switch {
	case r.URL.Path == "/api/3.24/auth/signout":
		f.signOuts++
		w.WriteHeader(204)
	case r.URL.Path == site+"/projects":
		writeJSON(w, 200, map[string]any{"pagination": map[string]any{"pageNumber": "1", "pageSize": "100", "totalAvailable": "2"},
			"projects": map[string]any{"project": []any{
				map[string]any{"id": projSales, "name": "Sales"},
				map[string]any{"id": "22222222-2222-4222-8222-222222222222", "name": "Reporting", "parentProjectId": projSales},
			}}})
	case r.URL.Path == site+"/datasources" && r.Method == http.MethodGet:
		writeJSON(w, 200, map[string]any{"pagination": map[string]any{"pageNumber": "1", "pageSize": "100", "totalAvailable": "1"},
			"datasources": map[string]any{"datasource": []any{map[string]any{"id": dsID, "name": "Orders", "project": map[string]any{"id": projSales, "name": "Sales"}}}}})
	case r.URL.Path == site+"/tasks/extractRefreshes":
		writeJSON(w, 200, map[string]any{"tasks": map[string]any{"task": []any{
			map[string]any{"extractRefresh": map[string]any{"id": "t1", "type": "FullRefresh", "consecutiveFailedCount": 1, "schedule": map[string]any{"frequency": "Daily", "nextRunAt": "2026-12-20T02:00:00Z"}, "datasource": map[string]any{"id": dsID}}},
		}}})
	case r.URL.Path == "/api/metadata/graphql":
		f.graphQL(w, body)
	case r.URL.Path == site+"/datasources/"+dsID:
		writeJSON(w, 200, map[string]any{"datasource": map[string]any{"id": dsID, "name": "Orders", "updatedAt": "2026-12-01T09:00:00Z", "project": map[string]any{"id": projSales, "name": "Sales"}}})
	case r.URL.Path == site+"/workbooks/"+wbID:
		tags := []any{}
		for _, t := range f.tags[wbID] {
			tags = append(tags, map[string]any{"label": t})
		}
		writeJSON(w, 200, map[string]any{"workbook": map[string]any{"id": wbID, "name": "Sales Overview", "updatedAt": f.wbUpdated,
			"project": map[string]any{"id": f.wbProject.ID, "name": f.wbProject.Name}, "tags": map[string]any{"tag": tags}}})
	case r.URL.Path == site+"/datasources/"+dsID+"/refresh" && r.Method == http.MethodPost:
		f.refreshed = append(f.refreshed, dsID)
		writeJSON(w, 202, map[string]any{"job": map[string]any{"id": jobID, "mode": "Asynchronous", "type": "RefreshExtract", "createdAt": "2026-12-19T10:00:00Z"}})
	case r.URL.Path == site+"/jobs/"+jobID && r.Method == http.MethodGet:
		writeJSON(w, 200, map[string]any{"job": f.job})
	case r.URL.Path == site+"/jobs/"+jobID && r.Method == http.MethodPut:
		f.cancelled = append(f.cancelled, jobID)
		writeJSON(w, 200, map[string]any{})
	case r.URL.Path == site+"/jobs":
		jobs := []map[string]any{}
		if strings.Contains(r.URL.Query().Get("filter"), "status:eq:Failed") {
			jobs = f.failedJobs
		}
		writeJSON(w, 200, map[string]any{"backgroundJobs": map[string]any{"backgroundJob": jobs}})
	case r.URL.Path == site+"/workbooks/"+wbID+"/tags" && r.Method == http.MethodPut:
		var in struct {
			Tags struct {
				Tag []struct {
					Label string `json:"label"`
				} `json:"tag"`
			} `json:"tags"`
		}
		_ = json.Unmarshal(body, &in)
		for _, t := range in.Tags.Tag {
			f.tags[wbID] = append(f.tags[wbID], t.Label)
		}
		writeJSON(w, 200, map[string]any{})
	case strings.HasPrefix(r.URL.Path, site+"/workbooks/"+wbID+"/tags/") && r.Method == http.MethodDelete:
		tag := strings.TrimPrefix(r.URL.Path, site+"/workbooks/"+wbID+"/tags/")
		var kept []string
		for _, t := range f.tags[wbID] {
			if t != tag {
				kept = append(kept, t)
			}
		}
		f.tags[wbID] = kept
		w.WriteHeader(204)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "404000", "summary": "Not found"}})
	}
}

func (f *fakeTableau) graphQL(w http.ResponseWriter, body []byte) {
	var req struct {
		OperationName string         `json:"operationName"`
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
	}
	_ = json.Unmarshal(body, &req)
	if f.failGraphQL {
		writeJSON(w, 500, map[string]any{})
		return
	}
	var data map[string]any
	switch req.OperationName {
	case "MarmotPublishedDatasources":
		data = map[string]any{"publishedDatasourcesConnection": map[string]any{"nodes": f.published, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": "x"}}}
	case "MarmotWorkbooks":
		// Two pages: the first holds nothing and points at the second, so the cursor is followed.
		if req.Variables["after"] == nil {
			data = map[string]any{"workbooksConnection": map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": true, "endCursor": "p2"}}}
		} else {
			data = map[string]any{"workbooksConnection": map[string]any{"nodes": f.workbooks, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": "end"}}}
		}
	default:
		f.t.Errorf("unexpected GraphQL operation %q", req.OperationName)
	}
	resp := map[string]any{"data": data}
	if len(f.graphQLErrors) > 0 {
		resp["errors"] = f.graphQLErrors
	}
	writeJSON(w, 200, resp)
}

func pgTable(id, name string) map[string]any {
	return map[string]any{"id": id, "name": name, "schema": "public", "fullName": "[public].[" + name + "]", "connectionType": "postgres",
		"database": map[string]any{"id": "db1", "name": "shop", "connectionType": "postgres", "hostName": "Warehouse.example.com", "port": 5432}}
}

func publishedOrders() map[string]any {
	return map[string]any{
		"id": "md-orders", "luid": dsID, "name": "Orders", "description": "Shop orders", "projectName": "Sales", "vizportalUrlId": "101",
		"hasExtracts": true, "isCertified": true, "createdAt": "2026-11-02T09:00:00Z", "updatedAt": "2026-12-01T09:00:00Z",
		"owner": map[string]any{"username": "alice", "name": "Alice Smith"}, "tags": []any{map[string]any{"name": "finance"}},
		"fields": []any{
			map[string]any{"__typename": "ColumnField", "id": "f1", "name": "Order ID", "dataType": "INTEGER", "role": "DIMENSION",
				"columns": []any{map[string]any{"name": "order_id", "table": map[string]any{"__typename": "DatabaseTable", "id": "t-orders"}}}},
			map[string]any{"__typename": "CalculatedField", "id": "f2", "name": "Revenue", "dataType": "REAL", "role": "MEASURE", "formula": "SUM([Amount])"},
			map[string]any{"__typename": "ColumnField", "id": "f3", "name": "Region", "dataType": "STRING", "role": "DIMENSION",
				"columns": []any{map[string]any{"name": "region", "table": map[string]any{"__typename": "CustomSQLTable", "id": "cs1", "name": "Custom SQL Query",
					"query": "SELECT region FROM regions", "tables": []any{pgTable("t-regions", "regions")}}}}},
			map[string]any{"__typename": "BinField", "id": "f4", "name": "Order ID (bin)"},
		},
		"upstreamTables":      []any{pgTable("t-orders", "orders")},
		"upstreamDatasources": []any{},
	}
}

func salesWorkbook() map[string]any {
	return map[string]any{
		"id": "md-wb", "luid": wbID, "name": "Sales Overview", "projectName": "Reporting", "projectLuid": "22222222-2222-4222-8222-222222222222",
		"vizportalUrlId": "201", "createdAt": "2026-11-05T10:00:00Z", "updatedAt": "2026-12-02T10:00:00Z",
		"owner": map[string]any{"username": "alice", "name": "Alice Smith"}, "tags": []any{},
		"upstreamDatasources": []any{map[string]any{"id": "md-orders"}},
		"embeddedDatasources": []any{
			map[string]any{"id": "md-proxy", "name": "Orders", "fields": []any{}, "upstreamTables": []any{}, "upstreamDatasources": []any{map[string]any{"id": "md-orders"}}},
		},
		"sheets": []any{
			map[string]any{"id": "md-sheet", "luid": "b1", "name": "Revenue", "path": "SalesOverview/Revenue", "upstreamDatasources": []any{}, "parentEmbeddedDatasources": []any{map[string]any{"id": "md-proxy"}}},
			map[string]any{"id": "md-hidden", "luid": "b2", "name": "Scratch", "path": "", "upstreamDatasources": []any{}, "parentEmbeddedDatasources": []any{}},
		},
		"dashboards": []any{
			map[string]any{"id": "md-dash", "luid": "c1", "name": "Overview", "path": "SalesOverview/Overview", "sheets": []any{map[string]any{"id": "md-sheet"}}},
		},
	}
}
