package dremio

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake answers the Dremio REST API with the shapes Dremio OSS 26.0 returns, recorded from a dremio/dremio-oss:26.0.5 container: the catalog, wiki, tag, reflection, SQL, job and job results endpoints, the console's dataset parents endpoint and password sign-in. Routes match on method and path; the query string is recorded but not matched.

type fakeCall struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   string
}

// sqlAnswer is how the fake answers one SQL job.
type sqlAnswer struct {
	state  string
	errMsg string
	schema []resultColumn
	rows   []map[string]any
}

type fake struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	routes map[string]func(body []byte) (int, any)
	calls  []fakeCall
	// sql answers a statement; nil answers every statement with no rows.
	sql  func(sql string) sqlAnswer
	jobs map[string]sqlAnswer
	// session is the token a password sign-in returns.
	session string
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: map[string]func([]byte) (int, any){}, jobs: map[string]sqlAnswer{}, session: "s1"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) route(method, path string, h func(body []byte) (int, any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = h
}

// json answers a route with a fixed body.
func (f *fake) json(method, path string, status int, body string) {
	f.route(method, path, func([]byte) (int, any) { return status, json.RawMessage(body) })
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), Body: string(body)})
	h := f.routes[r.Method+" "+r.URL.EscapedPath()]
	f.mu.Unlock()

	status, out := 0, any(nil)
	switch {
	case h != nil:
		status, out = h(body)
	case r.Method == http.MethodPost && r.URL.Path == "/apiv2/login":
		status, out = 200, map[string]any{"token": f.session, "userName": "marmot"}
	case r.Method == http.MethodPost && r.URL.Path == "/api/v3/sql":
		var in struct {
			SQL string `json:"sql"`
		}
		_ = json.Unmarshal(body, &in)
		ans := sqlAnswer{state: "COMPLETED"}
		if f.sql != nil {
			ans = f.sql(in.SQL)
		}
		f.mu.Lock()
		id := fmt.Sprintf("job-%d", len(f.jobs))
		f.jobs[id] = ans
		f.mu.Unlock()
		status, out = 200, map[string]any{"id": id}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v3/job/"):
		rest := strings.TrimPrefix(r.URL.Path, "/api/v3/job/")
		id, sub, _ := strings.Cut(rest, "/")
		f.mu.Lock()
		ans, ok := f.jobs[id]
		f.mu.Unlock()
		if !ok {
			status, out = 404, map[string]any{"errorMessage": "Could not find job " + id}
			break
		}
		if sub == "results" {
			offset, limit := queryInt(r, "offset"), queryInt(r, "limit")
			rows := ans.rows
			if offset > len(rows) {
				offset = len(rows)
			}
			end := min(len(rows), offset+limit)
			page := rows[offset:end]
			if page == nil {
				page = []map[string]any{}
			}
			status, out = 200, map[string]any{"rowCount": len(ans.rows), "schema": ans.schema, "rows": page}
			break
		}
		status, out = 200, map[string]any{"jobState": ans.state, "rowCount": len(ans.rows), "errorMessage": ans.errMsg, "queryType": "REST"}
	default:
		status, out = 404, map[string]any{"errorMessage": "HTTP 404 Not Found", "moreInfo": ""}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if out != nil {
		_ = json.NewEncoder(w).Encode(out)
	}
}

func queryInt(r *http.Request, key string) int {
	n := 0
	for _, ch := range r.URL.Query().Get(key) {
		n = n*10 + int(ch-'0')
	}
	return n
}

func (f *fake) callsTo(method, path string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.Method == method && c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

// sqlCalls returns the statements submitted, in order.
func (f *fake) sqlCalls() []string {
	var out []string
	for _, c := range f.callsTo(http.MethodPost, "/api/v3/sql") {
		var in struct {
			SQL string `json:"sql"`
		}
		_ = json.Unmarshal([]byte(c.Body), &in)
		out = append(out, in.SQL)
	}
	return out
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"url": f.srv.URL, "token": "pat-1", "zone": "z"}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func cols(names ...string) []resultColumn {
	out := make([]resultColumn, len(names))
	for i, n := range names {
		typ := "VARCHAR"
		if name, t, ok := strings.Cut(n, ":"); ok {
			n, typ = name, t
		}
		out[i] = resultColumn{Name: n, Type: fieldType{Name: typ}}
	}
	return out
}

func noSleep(context.Context, time.Duration) error { return nil }

func testSource() *Source { return &Source{sleep: noSleep} }

// seedCatalog serves a catalog like the e2e fixture's: a PostgreSQL source shop_pg with schema sales holding orders and customers, and a space analytics with a view orders_enriched over both tables and a folder marts holding revenue_by_country over that view.
func (f *fake) seedCatalog() {
	f.json("GET", "/api/v3/catalog", 200, `{"data":[
		{"id":"home","path":["@marmot"],"type":"CONTAINER","containerType":"HOME"},
		{"id":"src","path":["shop_pg"],"type":"CONTAINER","containerType":"SOURCE"},
		{"id":"space","path":["analytics"],"type":"CONTAINER","containerType":"SPACE"}]}`)
	f.json("GET", "/api/v3/catalog/src", 200, `{"entityType":"source","id":"src","name":"shop_pg","type":"POSTGRES","createdAt":"2026-12-20T15:32:06.651Z",
		"config":{"hostname":"postgres","port":"5432","databaseName":"shop","username":"shop","password":"$DREMIO_EXISTING_VALUE$","authenticationType":"MASTER","fetchSize":200},
		"state":{"status":"good"},"children":[{"id":"sales","path":["shop_pg","sales"],"type":"CONTAINER","containerType":"FOLDER"}]}`)
	f.json("GET", "/api/v3/catalog/sales", 200, `{"entityType":"folder","id":"sales","path":["shop_pg","sales"],"children":[
		{"id":"customers","path":["shop_pg","sales","customers"],"type":"DATASET","datasetType":"DIRECT"},
		{"id":"orders","path":["shop_pg","sales","orders"],"type":"DATASET","datasetType":"DIRECT"}]}`)
	f.json("GET", "/api/v3/catalog/orders", 200, `{"entityType":"dataset","id":"orders","type":"PHYSICAL_DATASET","path":["shop_pg","sales","orders"],"createdAt":"2026-12-20T15:32:06.670Z","tag":"t1",
		"fields":[{"name":"id","type":{"name":"INTEGER"}},{"name":"amount","type":{"name":"DECIMAL","precision":10,"scale":2}}],"isMetadataExpired":false,"lastMetadataRefreshAt":"2026-12-20T15:32:22.323Z",
		"accelerationRefreshPolicy":{"activePolicyType":"PERIOD","refreshPeriodMs":3600000,"gracePeriodMs":10800000,"method":"FULL","neverExpire":false,"neverRefresh":false}}`)
	f.json("GET", "/api/v3/catalog/customers", 200, `{"entityType":"dataset","id":"customers","type":"PHYSICAL_DATASET","path":["shop_pg","sales","customers"],"createdAt":"2026-12-20T15:32:06.671Z",
		"fields":[{"name":"id","type":{"name":"INTEGER"}},{"name":"tags","type":{"name":"LIST","subSchema":[{"name":"$data$","type":{"name":"VARCHAR"}}]}}]}`)
	f.json("GET", "/api/v3/catalog/space", 200, `{"entityType":"space","id":"space","name":"analytics","createdAt":"2026-12-20T15:32:21.594Z","children":[
		{"id":"marts","path":["analytics","marts"],"type":"CONTAINER","containerType":"FOLDER"},
		{"id":"enriched","path":["analytics","orders_enriched"],"type":"DATASET","datasetType":"VIRTUAL"}]}`)
	f.json("GET", "/api/v3/catalog/marts", 200, `{"entityType":"folder","id":"marts","path":["analytics","marts"],"children":[
		{"id":"revenue","path":["analytics","marts","revenue_by_country"],"type":"DATASET","datasetType":"VIRTUAL"}]}`)
	f.json("GET", "/api/v3/catalog/enriched", 200, `{"entityType":"dataset","id":"enriched","type":"VIRTUAL_DATASET","path":["analytics","orders_enriched"],"datasetVersion":"v-enriched","createdAt":"2026-12-20T15:32:23.067Z",
		"sql":"SELECT o.id, o.amount, c.name AS customer FROM shop_pg.sales.orders o JOIN shop_pg.sales.customers c ON c.id = o.id","fields":[{"name":"id","type":{"name":"INTEGER"}}]}`)
	f.json("GET", "/api/v3/catalog/revenue", 200, `{"entityType":"dataset","id":"revenue","type":"VIRTUAL_DATASET","path":["analytics","marts","revenue_by_country"],"datasetVersion":"v-revenue","createdAt":"2026-12-20T15:32:28.397Z",
		"sql":"SELECT country, SUM(amount) AS revenue FROM orders_enriched GROUP BY country","sqlContext":["analytics"],"fields":[{"name":"revenue","type":{"name":"DECIMAL","precision":38,"scale":2}}]}`)
	f.json("GET", "/api/v3/catalog/enriched/collaboration/wiki", 200, `{"text":"Orders joined to their customers.","version":0}`)
	f.json("GET", "/api/v3/catalog/enriched/collaboration/tag", 200, `{"tags":["finance","pii"],"version":"v"}`)
	for _, id := range []string{"src", "sales", "orders", "customers", "space", "marts", "revenue"} {
		f.json("GET", "/api/v3/catalog/"+id+"/collaboration/wiki", 200, `{"text":""}`)
	}
	for _, id := range []string{"orders", "customers", "revenue"} {
		f.json("GET", "/api/v3/catalog/"+id+"/collaboration/tag", 200, `{"tags":[]}`)
	}
	for _, id := range []string{"orders", "customers", "revenue"} {
		f.json("GET", "/api/v3/dataset/"+id+"/reflection", 200, `{"data":[]}`)
	}
	f.json("GET", "/api/v3/dataset/enriched/reflection", 200, `{"data":[{"id":"refl-1","type":"RAW","name":"orders_enriched_raw","tag":"rt1","datasetId":"enriched","enabled":true,
		"status":{"config":"OK","refresh":"SCHEDULED","availability":"AVAILABLE","combinedStatus":"CAN_ACCELERATE","failureCount":0,"lastDataFetch":"2026-12-20T15:40:00.000Z","expiresAt":"2026-12-20T18:40:00.000Z"},
		"displayFields":[{"name":"id"}],"partitionDistributionStrategy":"CONSOLIDATED","reflectionMode":"Manual","entityType":"reflection"}]}`)
	f.json("GET", "/apiv2/dataset/analytics.orders_enriched/version/v-enriched/parents", 200, `[{"fullPath":["shop_pg","sales","orders"],"datasetType":"PHYSICAL_DATASET"},{"fullPath":["shop_pg","sales","customers"],"datasetType":"PHYSICAL_DATASET"}]`)
	f.json("GET", "/apiv2/dataset/analytics.marts.revenue_by_country/version/v-revenue/parents", 200, `[{"fullPath":["analytics","orders_enriched"],"datasetType":"VIRTUAL_DATASET"}]`)
	f.json("GET", "/api/v3/catalog/by-path/shop_pg/sales/orders", 200, `{"entityType":"dataset","id":"orders","type":"PHYSICAL_DATASET","path":["shop_pg","sales","orders"]}`)
	f.json("GET", "/api/v3/catalog/by-path/shop_pg/sales/customers", 200, `{"entityType":"dataset","id":"customers","type":"PHYSICAL_DATASET","path":["shop_pg","sales","customers"]}`)
	f.json("GET", "/api/v3/catalog/by-path/analytics/orders_enriched", 200, `{"entityType":"dataset","id":"enriched","type":"VIRTUAL_DATASET","path":["analytics","orders_enriched"]}`)
	f.json("GET", "/api/v3/catalog/by-path/analytics/marts/revenue_by_country", 200, `{"entityType":"dataset","id":"revenue","type":"VIRTUAL_DATASET","path":["analytics","marts","revenue_by_country"]}`)
	f.json("GET", "/api/v3/catalog/by-path/analytics", 200, `{"entityType":"space","id":"space","name":"analytics"}`)
}
