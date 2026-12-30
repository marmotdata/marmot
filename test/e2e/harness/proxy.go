//go:build e2e

package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// CatchAllID is the id of the proxy's lowest-priority mapping, which answers 599 to every request no test mapped so nothing is ever forwarded.
const CatchAllID = "e2e00000-0000-4000-8000-000000000599"

// Proxy is the stack's fail-closed HTTPS proxy (WireMock in browser-proxying mode, started by fakes/proxy/proxy.sh), which plugins without a base-URL setting reach through HTTPS_PROXY. Each test loads its own mappings and they are removed when the test ends.
type Proxy struct {
	// URL is the proxy and admin address, http://127.0.0.1:<port>.
	URL string
	// CAFile is the test CA the proxy signs every host's certificate with.
	CAFile string
	since  time.Time
	http   *http.Client
	// loaded are the ids of the mappings this test loaded.
	loaded []string
}

// ProxyEnvPath is the proxy.env that fakes/proxy/proxy.sh writes beside the target's env file.
func ProxyEnvPath() string { return filepath.Join(filepath.Dir(EnvPath()), "proxy.env") }

// NewProxy finds the stack's proxy and checks it answers. A missing or silent proxy is an infrastructure failure, because the runner starts it for any plugin that needs it.
func NewProxy(t testing.TB) *Proxy {
	t.Helper()
	vars, err := readKV(ProxyEnvPath())
	if err != nil {
		t.Skipf("%s no proxy for this stack (start it with fakes/proxy/proxy.sh up and pass its proxy.env as E2E_EXTRA_ENV to stack.sh up): %v", InfraPrefix, err)
	}
	p := &Proxy{URL: strings.TrimRight(vars["E2E_PROXY_URL"], "/"), CAFile: vars["E2E_PROXY_CA"], since: time.Now().UTC().Add(-time.Second), http: &http.Client{Timeout: 30 * time.Second}}
	if p.URL == "" {
		t.Skipf("%s %s has no E2E_PROXY_URL", InfraPrefix, ProxyEnvPath())
	}
	resp, err := p.http.Get(p.URL + "/__admin/health")
	if err != nil {
		t.Skipf("%s the proxy at %s does not answer: %v", InfraPrefix, p.URL, err)
	}
	resp.Body.Close()
	return p
}

func readKV(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	vars := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			vars[k] = v
		}
	}
	return vars, sc.Err()
}

func (p *Proxy) admin(t testing.TB, method, path string, body []byte) []byte {
	t.Helper()
	req, err := http.NewRequest(method, p.URL+"/__admin"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building proxy admin request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.http.Do(req)
	if err != nil {
		t.Fatalf("proxy admin %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("proxy admin %s %s: status %d: %s", method, path, resp.StatusCode, truncate(raw))
	}
	return raw
}

var placeholder = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// Load registers every *.json mapping file in dir with the proxy after replacing each ${NAME} (braced only) with vars[NAME], and removes them when the test ends. A file holds one WireMock mapping or {"mappings": [...]}. Every mapping must match on request.host, so tests running side by side on one proxy never answer each other's hosts, and must not proxy anywhere.
func (p *Proxy) Load(t testing.TB, dir string, vars map[string]string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no mapping files in %s: %v", dir, err)
	}
	sort.Strings(files)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		// Only the braced form is a placeholder: GraphQL bodies are full of $variables.
		text := placeholder.ReplaceAllStringFunc(string(raw), func(m string) string {
			k := m[2 : len(m)-1]
			v, ok := vars[k]
			if !ok {
				t.Fatalf("%s uses ${%s} but the test gives no value for it", filepath.Base(file), k)
			}
			return v
		})
		var doc struct {
			Mappings []map[string]any `json:"mappings"`
		}
		if err := json.Unmarshal([]byte(text), &doc); err != nil {
			t.Fatalf("decoding %s: %v", file, err)
		}
		if doc.Mappings == nil {
			var one map[string]any
			if err := json.Unmarshal([]byte(text), &one); err != nil {
				t.Fatalf("decoding %s: %v", file, err)
			}
			doc.Mappings = []map[string]any{one}
		}
		for i, m := range doc.Mappings {
			req, _ := m["request"].(map[string]any)
			if _, ok := req["host"]; !ok {
				t.Fatalf("%s mapping %d has no request.host", filepath.Base(file), i)
			}
			if resp, _ := m["response"].(map[string]any); resp != nil {
				if _, ok := resp["proxyBaseUrl"]; ok {
					t.Fatalf("%s mapping %d proxies to %v; fakes never forward", filepath.Base(file), i, resp["proxyBaseUrl"])
				}
			}
			delete(m, "id")
			delete(m, "uuid")
			body, _ := json.Marshal(m)
			var created struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(p.admin(t, http.MethodPost, "/mappings", body), &created); err != nil || created.ID == "" {
				t.Fatalf("proxy did not return an id for %s mapping %d: %v", filepath.Base(file), i, err)
			}
			id := created.ID
			p.loaded = append(p.loaded, id)
			t.Cleanup(func() { p.remove(id) })
		}
	}
}

func (p *Proxy) remove(id string) {
	req, _ := http.NewRequest(http.MethodDelete, p.URL+"/__admin/mappings/"+id, nil)
	if resp, err := p.http.Do(req); err == nil {
		resp.Body.Close()
	}
}

// Unmatched lists the requests to the given hosts that reached the catch-all since this Proxy was made, as "METHOD host/path?query", so a test can fail when its plugin called an endpoint the fake does not serve.
func (p *Proxy) Unmatched(t testing.TB, hosts ...string) []string {
	t.Helper()
	want := map[string]bool{}
	for _, h := range hosts {
		want[strings.ToLower(h)] = true
	}
	var out struct {
		Requests []struct {
			Request struct {
				Method string `json:"method"`
				URL    string `json:"url"`
				Host   string `json:"host"`
			} `json:"request"`
			StubMapping struct {
				ID string `json:"id"`
			} `json:"stubMapping"`
			WasMatched bool `json:"wasMatched"`
		} `json:"requests"`
	}
	raw := p.admin(t, http.MethodGet, "/requests?since="+p.since.Format(time.RFC3339), nil)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	var got []string
	for _, r := range out.Requests {
		host := strings.ToLower(r.Request.Host)
		if len(want) > 0 && !want[host] {
			continue
		}
		if !r.WasMatched || r.StubMapping.ID == CatchAllID {
			got = append(got, fmt.Sprintf("%s %s%s", r.Request.Method, host, r.Request.URL))
		}
	}
	sort.Strings(got)
	return got
}

// RequireAllMatched fails the test when its plugin sent any request to these hosts that no mapping served.
func (p *Proxy) RequireAllMatched(t testing.TB, hosts ...string) {
	t.Helper()
	if u := p.Unmatched(t, hosts...); len(u) > 0 {
		t.Errorf("the plugin called %d endpoint(s) the fake does not serve (each got 599):\n  %s", len(u), strings.Join(u, "\n  "))
	}
}
