package databricks

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// route is one canned answer of the fake workspace. testdata/workspace.json holds the workspace the e2e test's WireMock mappings are generated from, so the unit tests and the e2e test read the same fixture.
type route struct {
	Name     string            `json:"name"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Query    map[string]string `json:"query"`
	Body     json.RawMessage   `json:"body"`
	Absent   []string          `json:"absent"`
	Status   int               `json:"status"`
	Response json.RawMessage   `json:"response"`
	Form     map[string]string `json:"form"`
}

type recorded struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
	Header http.Header
}

// fakeWorkspace answers only what its routes describe. A request no route matches is answered 404 and recorded, and checkMatched fails the test for it.
type fakeWorkspace struct {
	t         *testing.T
	mu        sync.Mutex
	routes    []route
	requests  []recorded
	unmatched []string
	server    *httptest.Server
}

func loadRoutes(t *testing.T) []route {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "workspace.json"))
	require.NoError(t, err)
	var routes []route
	require.NoError(t, json.Unmarshal(raw, &routes))
	return routes
}

// newFake serves the fixture workspace over TLS.
func newFake(t *testing.T) *fakeWorkspace {
	t.Helper()
	f := &fakeWorkspace{t: t, routes: loadRoutes(t)}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

// override puts a route ahead of the fixture's, replacing any with the same name.
func (f *fakeWorkspace) override(r route) {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := []route{r}
	for _, existing := range f.routes {
		if existing.Name != r.Name {
			kept = append(kept, existing)
		}
	}
	f.routes = kept
}

func (f *fakeWorkspace) remove(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kept []route
	for _, r := range f.routes {
		if r.Name != name {
			kept = append(kept, r)
		}
	}
	f.routes = kept
}

func (f *fakeWorkspace) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body, Header: r.Header.Clone()})
	routes := append([]route(nil), f.routes...)
	f.mu.Unlock()

	for _, rt := range routes {
		if rt.matches(r, body) {
			w.Header().Set("Content-Type", "application/json")
			status := rt.Status
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_, _ = w.Write(rt.Response)
			return
		}
	}
	f.mu.Lock()
	f.unmatched = append(f.unmatched, r.Method+" "+r.URL.RequestURI()+" "+string(body))
	f.mu.Unlock()
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error_code":"ENDPOINT_NOT_FOUND","message":"no route"}`))
}

// matches requires the method, the path, exactly the route's query parameters and, when the route names one, a JSON body equal to its own.
func (rt route) matches(r *http.Request, body []byte) bool {
	if r.Method != rt.Method || r.URL.Path != rt.Path {
		return false
	}
	q := r.URL.Query()
	if rt.Form == nil && len(q) != len(rt.Query) {
		return false
	}
	for k, v := range rt.Query {
		if q.Get(k) != v {
			return false
		}
	}
	if rt.Form != nil {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return false
		}
		for k, v := range rt.Form {
			if form.Get(k) != v {
				return false
			}
		}
	}
	if len(rt.Body) > 0 && string(rt.Body) != "null" {
		var want, got any
		if json.Unmarshal(rt.Body, &want) != nil || json.Unmarshal(body, &got) != nil {
			return false
		}
		return reflect.DeepEqual(want, got)
	}
	return true
}

func (f *fakeWorkspace) checkMatched(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Empty(t, f.unmatched, "the plugin called endpoints the fake does not serve")
}

func (f *fakeWorkspace) calls(method, path string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// source is a Source that trusts the fake's certificate and never sleeps.
func (f *fakeWorkspace) source() *Source {
	return &Source{httpClient: f.server.Client(), sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }}
}

// config is the e2e test's config pointed at the fake: a service principal, every switch at its default and column lineage on.
func (f *fakeWorkspace) config(extra map[string]any) map[string]any {
	c := map[string]any{
		"host": f.server.URL, "client_id": "e2e-client", "client_secret": "e2e-secret",
		"include_column_lineage": true, "zone": "e2e",
	}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

// certFile writes the fake's certificate where a plugin binary can be told to trust it.
func (f *fakeWorkspace) certFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake.pem")
	var buf bytes.Buffer
	require.NoError(t, pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw}))
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))
	return path
}

func jsonRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return data
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func hasPrefixAny(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
