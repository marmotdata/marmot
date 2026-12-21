package bigquery

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeBigQuery is a stand-in for the BigQuery REST API v2, shaped from Google's published discovery document (https://bigquery.googleapis.com/discovery/v1/apis/bigquery/v2/rest): tables.get and tables.patch, tabledata.list, datasets.get, jobs.query, jobs.insert, jobs.get, jobs.getQueryResults, jobs.cancel and jobs.list. The plugin reaches it through BIGQUERY_EMULATOR_HOST, as it does the emulator. Each route answers a fixed body; every request is recorded, and one with no route fails the test.
type fakeBigQuery struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	routes map[string]fakeRoute
	log    []fakeCall
}

// fakeRoute answers one method and path.
type fakeRoute struct {
	status int
	body   string
	// handle, when set, answers in place of status and body.
	handle func(w http.ResponseWriter, r *http.Request, body []byte)
}

type fakeCall struct {
	method, path, query, ifMatch string
	body                         []byte
}

func newFakeBigQuery(t *testing.T) *fakeBigQuery {
	t.Helper()
	f := &fakeBigQuery{t: t, routes: map[string]fakeRoute{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	t.Setenv("BIGQUERY_EMULATOR_HOST", f.server.URL)
	return f
}

// on sets the answer to method and path, where path follows /bigquery/v2 or the client's own root.
func (f *fakeBigQuery) on(method, path string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = fakeRoute{status: status, body: body}
}

func (f *fakeBigQuery) handle(method, path string, h func(w http.ResponseWriter, r *http.Request, body []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = fakeRoute{handle: h}
}

func (f *fakeBigQuery) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, "/bigquery/v2")
	f.mu.Lock()
	f.log = append(f.log, fakeCall{method: r.Method, path: path, query: r.URL.RawQuery, ifMatch: r.Header.Get("If-Match"), body: body})
	route, ok := f.routes[r.Method+" "+path]
	if !ok {
		// A route ending in * answers every path under it, for IDs the client makes up.
		for key, rt := range f.routes {
			if strings.HasSuffix(key, "*") && strings.HasPrefix(r.Method+" "+path, strings.TrimSuffix(key, "*")) {
				route, ok = rt, true
				break
			}
		}
	}
	f.mu.Unlock()
	if !ok {
		f.t.Errorf("unexpected request %s %s?%s", r.Method, path, r.URL.RawQuery)
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte(`{"error":{"code":501,"message":"no route in the fake"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if route.handle != nil {
		route.handle(w, r, body)
		return
	}
	w.WriteHeader(route.status)
	_, _ = w.Write([]byte(route.body))
}

// calls returns the recorded requests to method and path.
func (f *fakeBigQuery) calls(method, path string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.log {
		if c.method == method && c.path == path {
			out = append(out, c)
		}
	}
	return out
}

// queryResponse is a finished jobs.query or jobs.getQueryResults answer with the given column names, all STRING unless types says otherwise, and rows.
func queryResponse(jobID string, columns []string, types map[string]string, rows [][]any) string {
	fields := make([]map[string]any, len(columns))
	for i, c := range columns {
		typ := "STRING"
		if t, ok := types[c]; ok {
			typ = t
		}
		fields[i] = map[string]any{"name": c, "type": typ}
	}
	encoded := make([]map[string]any, len(rows))
	for i, row := range rows {
		cells := make([]map[string]any, len(row))
		for j, v := range row {
			cells[j] = map[string]any{"v": v}
		}
		encoded[i] = map[string]any{"f": cells}
	}
	raw, _ := json.Marshal(map[string]any{
		"kind":                "bigquery#queryResponse",
		"jobReference":        map[string]any{"projectId": "e2e-project", "jobId": jobID, "location": "US"},
		"jobComplete":         true,
		"schema":              map[string]any{"fields": fields},
		"rows":                encoded,
		"totalRows":           itoa(len(rows)),
		"totalBytesProcessed": "0",
	})
	return string(raw)
}

func itoa(n int) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}
