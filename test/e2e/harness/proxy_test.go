//go:build e2e

package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAdmin keeps mappings as WireMock's admin API does.
type fakeAdmin struct {
	mappings map[string]map[string]any
	requests []map[string]any
}

func (f *fakeAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/__admin")
	id := strings.TrimPrefix(path, "/mappings/")
	raw, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	var out any = map[string]any{}
	switch {
	case r.Method == http.MethodPost && path == "/mappings":
		m["id"] = fmt.Sprintf("m%d", len(f.mappings)+1)
		f.mappings[m["id"].(string)] = m
		out = m
	case r.Method == http.MethodGet && path == "/mappings":
		var all []map[string]any
		for _, m := range f.mappings {
			all = append(all, m)
		}
		out = map[string]any{"mappings": all}
	case r.Method == http.MethodPut:
		f.mappings[id] = m
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/mappings/"):
		delete(f.mappings, id)
	case r.Method == http.MethodGet && path == "/requests":
		out = map[string]any{"requests": f.requests}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeAdmin) status(id string) string {
	m, ok := f.mappings[id]
	if !ok {
		return "nothing"
	}
	return fmt.Sprint(m["response"].(map[string]any)["status"])
}

// Tests share the proxy, so one that takes its source down must not take down the sign-in another is using.
func TestUnloadLeavesTheMappingsOfOtherTests(t *testing.T) {
	admin := &fakeAdmin{mappings: map[string]map[string]any{}}
	server := httptest.NewServer(admin)
	defer server.Close()
	load := func(path string) *Proxy {
		dir := t.TempDir()
		mapping := fmt.Sprintf(`{"scenarioName": "s", "newScenarioState": "next", "request": {"host": {"equalTo": "login.example.com"}, "urlPath": %q}, "response": {"status": 200}}`, path)
		if err := os.WriteFile(filepath.Join(dir, "m.json"), []byte(mapping), 0o600); err != nil {
			t.Fatal(err)
		}
		p := &Proxy{URL: server.URL, http: server.Client()}
		p.Load(t, dir, nil)
		return p
	}
	mine, theirs := load("/mine"), load("/theirs")

	restore := mine.Unload(t, "login.example.com")
	if admin.status("m1") != "599" || admin.status("m2") != "200" {
		t.Errorf("while mine is down, mine answers %s and theirs %s, want 599 and 200", admin.status("m1"), admin.status("m2"))
	}
	if admin.mappings["m1"]["newScenarioState"] != nil {
		t.Error("a request to the source that is down moves its scenario on")
	}
	restore()
	if admin.status("m1") != "200" || admin.mappings["m1"]["newScenarioState"] != "next" {
		t.Errorf("mine came back as %v", admin.mappings["m1"])
	}
	theirs.Unload(t, "login.example.com")()

	// A refusal by the test's own mapping is not one the fake does not serve.
	admin.requests = []map[string]any{{"wasMatched": true, "stubMapping": map[string]any{"id": "m1"}, "request": map[string]any{"host": "login.example.com", "method": "POST", "url": "/mine"}}}
	theirs.RequireAllMatched(t, "login.example.com")
}
