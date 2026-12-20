package kestra

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testUser     = "admin@example.com"
	testPassword = "Passw0rd!"
)

// fakeRequest is one request the fake saw.
type fakeRequest struct {
	Route string
	Query url.Values
	Body  string
	Form  map[string][]string
}

// fake is an in-process Kestra 2 REST API for the main tenant, answering from a route table.
type fake struct {
	mu       sync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	status   map[string]int
	requests []fakeRequest
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{routes: map[string]any{}, status: map[string]int{}}
	f.routes["GET /api/v1/configs"] = map[string]any{"version": "2.1.1", "edition": "OSS"}
	f.routes["GET /api/v1/main/flows/search"] = map[string]any{"results": testFlows(), "total": len(testFlows())}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// testFlows are the flows of the e2e fixture, as Kestra 2.1 returns them, plus a deleted one.
func testFlows() []any {
	var flows []any
	_ = json.Unmarshal([]byte(`[
	{"id":"extract_orders","namespace":"marmot.sales","revision":1,"updated":"2026-12-20T10:42:26.136970Z","description":"Copies yesterday's orders out of the shop database.",
	 "labels":[{"key":"team","value":"sales"},{"key":"tier","value":"gold"}],
	 "inputs":[{"id":"day","type":"DATE","required":false},{"id":"limit","type":"INT","required":true,"defaults":"100","min":1,"max":1000},{"id":"full_refresh","type":"BOOL","required":true,"defaults":"false"},{"id":"region","type":"SELECT","required":true,"defaults":"eu","values":["eu","us"]},{"id":"report","type":"FILE","required":false}],
	 "disabled":false,"deleted":false,
	 "tasks":[{"id":"start","type":"io.kestra.plugin.core.log.Log","message":"Extracting"},
	          {"id":"export","type":"io.kestra.plugin.jdbc.postgresql.CopyOut","url":"jdbc:postgresql://shop-db:5432/shop","table":"public.orders","format":"CSV"},
	          {"id":"load","type":"io.kestra.plugin.core.flow.Subflow","namespace":"marmot.sales","flowId":"load_orders","wait":true}],
	 "triggers":[{"id":"nightly","type":"io.kestra.plugin.core.trigger.Schedule","cron":"0 6 * * *"},{"id":"hourly","type":"io.kestra.plugin.core.trigger.Schedule","cron":"0 * * * *","disabled":true}]},
	{"id":"load_orders","namespace":"marmot.sales","revision":3,"updated":"2026-12-20T10:41:40.285389Z","description":"Loads cleaned orders into the warehouse.","disabled":false,"deleted":false,
	 "tasks":[{"id":"parallel","type":"io.kestra.plugin.core.flow.Parallel","tasks":[
	            {"id":"write_clean","type":"io.kestra.plugin.jdbc.postgresql.Batch","url":"jdbc:postgresql://Warehouse:5432/analytics","from":"{{ outputs.x }}","table":"staging.orders_clean"},
	            {"id":"noop","type":"io.kestra.plugin.core.log.Log","message":"noop"}]},
	          {"id":"check","type":"io.kestra.plugin.jdbc.postgresql.Query","url":"jdbc:postgresql://warehouse:5432/analytics","sql":"INSERT INTO staging.other SELECT 1"}],
	 "errors":[{"id":"alert","type":"io.kestra.plugin.core.log.Log","message":"failed"}]},
	{"id":"notify_on_load","namespace":"marmot.ops","revision":1,"disabled":true,"deleted":false,
	 "tasks":[{"id":"say","type":"io.kestra.plugin.core.log.Log","message":"loaded"}],
	 "triggers":[{"id":"after_load","type":"io.kestra.plugin.core.trigger.Flow","dependsOn":[{"namespace":"marmot.sales","flowId":"load_orders","states":["SUCCESS"]},{"namespace":"marmot.other","states":["FAILED"]}]}]},
	{"id":"gone","namespace":"marmot.ops","revision":2,"disabled":false,"deleted":true,"tasks":[{"id":"x","type":"io.kestra.plugin.core.log.Log","message":"x"}]},
	{"id":"elsewhere","namespace":"other","revision":1,"disabled":false,"deleted":false,"tasks":[{"id":"x","type":"io.kestra.plugin.core.log.Log","message":"x"}]}
	]`), &flows)
	return flows
}

func (f *fake) set(route string, data any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = data
}

func (f *fake) setStatus(route string, code int, detail string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[route] = code
	f.routes[route] = map[string]any{"status": code, "detail": detail}
}

func (f *fake) calls(route string) []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.requests {
		if r.Route == route {
			out = append(out, r)
		}
	}
	return out
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	route := r.Method + " " + r.URL.EscapedPath()
	req := fakeRequest{Route: route, Query: r.URL.Query()}
	if mr, err := r.MultipartReader(); err == nil {
		req.Form = map[string][]string{}
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			value, _ := io.ReadAll(io.LimitReader(part, 1<<20))
			req.Form[part.FormName()] = append(req.Form[part.FormName()], string(value))
		}
	} else if r.Body != nil {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		req.Body = string(body)
	}
	f.requests = append(f.requests, req)
	if user, pass, ok := r.BasicAuth(); !ok || user != testUser || pass != testPassword {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"title": "Authentication required", "detail": "Authentication required"})
		return
	}
	data, ok := f.routes[route]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "no route " + route})
		return
	}
	code := http.StatusOK
	if c, set := f.status[route]; set {
		code = c
	}
	writeJSON(w, code, data)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL, "username": testUser, "password": testPassword,
		"tools": map[string]any{"flows": []any{"marmot.sales/*", "marmot.ops/slow"}}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
