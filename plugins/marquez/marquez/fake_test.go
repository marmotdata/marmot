package marquez

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fake serves the Marquez API from testdata/marquez.json, which holds the answers a Marquez 0.51.1 server gave after the e2e fixture's events (test/e2e/plugins/marquez/fixture/events.json) were posted to it and the fixture's tags applied. Paths are keyed with every segment escaped, and list answers are paged with limit and offset as Marquez pages them.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	bodies map[string]json.RawMessage
	// auth is the Authorization header every request must carry, when set.
	auth     string
	requests []string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	raw, err := os.ReadFile("testdata/marquez.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{t: t}
	if err := json.Unmarshal(raw, &f.bodies); err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// key escapes each segment the way the testdata keys are written.
func key(escapedPath string) string {
	parts := strings.Split(escapedPath, "/")
	for i, p := range parts {
		if u, err := url.PathUnescape(p); err == nil {
			parts[i] = url.QueryEscape(u)
		}
	}
	return strings.Join(parts, "/")
}

func (f *fake) set(path string, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies[key(path)] = data
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.URL.EscapedPath())
	if f.auth != "" && r.Header.Get("Authorization") != f.auth {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":401,"message":"unauthorised"}`))
		return
	}
	k := key(strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1"))
	body, ok := f.bodies[k]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":404,"message":"not found"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(paged(body, r.URL.Query()))
}

// paged cuts every list in a body to the requested page.
func paged(body json.RawMessage, q url.Values) []byte {
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil {
		return body
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	for k, v := range m {
		var list []json.RawMessage
		if json.Unmarshal(v, &list) != nil {
			continue
		}
		end := min(offset+limit, len(list))
		start := min(offset, len(list))
		m[k], _ = json.Marshal(list[start:end])
	}
	out, _ := json.Marshal(m)
	return out
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
