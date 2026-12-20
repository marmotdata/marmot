package weaviate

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

// fakeWeaviate serves the parts of the Weaviate REST API v1 the plugin calls, with the response shapes of Weaviate 1.41 (https://weaviate.io/developers/weaviate/api/rest), as a real instance answered them while the plugin was written.
type fakeWeaviate struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	classes  []map[string]any
	tenants  map[string][]tenant
	aliases  []alias
	noAlias  bool
	shards   map[string][]shardStatus
	nodes    []node
	objects  map[string][]object
	modules  []string
	backups  map[string][]backupStatus
	fail     map[string]int // path prefix to status
	apiKey   string
	queries  []string
	requests []string
	writes   []string
}

func newFake(t *testing.T) *fakeWeaviate {
	f := &fakeWeaviate{
		t:       t,
		tenants: map[string][]tenant{},
		shards:  map[string][]shardStatus{},
		objects: map[string][]object{},
		backups: map[string][]backupStatus{},
		fail:    map[string]int{},
		nodes:   []node{{Name: "node1", Status: "HEALTHY", Version: "1.41.3"}},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeWeaviate) config(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"url": f.srv.URL}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func (f *fakeWeaviate) addClass(js string) {
	var m map[string]any
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		f.t.Fatalf("bad class JSON: %v", err)
	}
	f.classes = append(f.classes, m)
}

func (f *fakeWeaviate) findClass(name string) map[string]any {
	for _, c := range f.classes {
		if strings.EqualFold(c["class"].(string), name) {
			return c
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func weaviateError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": []map[string]string{{"message": msg}}})
}

func (f *fakeWeaviate) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	f.requests = append(f.requests, r.Method+" "+path+"?"+r.URL.RawQuery)
	if f.apiKey != "" && r.Header.Get("Authorization") != "Bearer "+f.apiKey {
		weaviateError(w, http.StatusUnauthorized, "anonymous access not enabled")
		return
	}
	for prefix, status := range f.fail {
		if strings.HasPrefix(path, prefix) {
			weaviateError(w, status, "injected failure")
			return
		}
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodGet && path != "/graphql" {
		f.writes = append(f.writes, r.Method+" "+path+" "+strings.TrimSpace(string(body)))
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")

	switch {
	case path == "/meta":
		mods := map[string]any{}
		for _, m := range f.modules {
			mods[m] = map[string]any{}
		}
		writeJSON(w, 200, map[string]any{"version": "1.41.3", "modules": mods})
	case path == "/schema":
		writeJSON(w, 200, map[string]any{"classes": f.classes})
	case parts[0] == "schema" && len(parts) == 2:
		c := f.findClass(parts[1])
		if c == nil {
			weaviateError(w, 404, "class not found")
			return
		}
		writeJSON(w, 200, c)
	case parts[0] == "schema" && len(parts) == 3 && parts[2] == "tenants":
		if r.Method == http.MethodPut {
			var upd []tenant
			_ = json.Unmarshal(body, &upd)
			for _, u := range upd {
				for i, t := range f.tenants[parts[1]] {
					if t.Name == u.Name {
						f.tenants[parts[1]][i].ActivityStatus = u.ActivityStatus
					}
				}
			}
			writeJSON(w, 200, upd)
			return
		}
		writeJSON(w, 200, f.tenants[parts[1]])
	case parts[0] == "schema" && len(parts) == 3 && parts[2] == "shards":
		writeJSON(w, 200, f.shards[parts[1]])
	case parts[0] == "schema" && len(parts) == 4 && parts[2] == "shards" && r.Method == http.MethodPut:
		var upd struct{ Status string }
		_ = json.Unmarshal(body, &upd)
		for i, s := range f.shards[parts[1]] {
			if s.Name == parts[3] {
				f.shards[parts[1]][i].Status = upd.Status
			}
		}
		writeJSON(w, 200, map[string]string{"status": upd.Status})
	case parts[0] == "aliases":
		if f.noAlias {
			w.WriteHeader(404)
			return
		}
		if len(parts) == 1 {
			writeJSON(w, 200, map[string]any{"aliases": f.aliases})
			return
		}
		for i, a := range f.aliases {
			if a.Alias == parts[1] {
				if r.Method == http.MethodPut {
					var upd struct{ Class string }
					_ = json.Unmarshal(body, &upd)
					f.aliases[i].Class = upd.Class
				}
				writeJSON(w, 200, f.aliases[i])
				return
			}
		}
		weaviateError(w, 404, "alias not found")
	case parts[0] == "nodes":
		out := []node{}
		for _, n := range f.nodes {
			if len(parts) == 2 {
				var shards []nodeShard
				for _, s := range n.Shards {
					if s.Class == parts[1] {
						shards = append(shards, s)
					}
				}
				n.Shards = shards
			}
			out = append(out, n)
		}
		writeJSON(w, 200, map[string]any{"nodes": out})
	case path == "/objects":
		if r.URL.Query().Get("include") != "" {
			f.t.Errorf("the plugin asked for %q with objects; it must never read vectors", r.URL.Query().Get("include"))
		}
		key := r.URL.Query().Get("class")
		if tn := r.URL.Query().Get("tenant"); tn != "" {
			key += "/" + tn
		}
		writeJSON(w, 200, map[string]any{"objects": f.objects[key]})
	case path == "/graphql":
		var q struct{ Query string }
		_ = json.Unmarshal(body, &q)
		f.queries = append(f.queries, q.Query)
		name := strings.Fields(strings.TrimPrefix(q.Query, "{ Aggregate { "))[0]
		name = strings.SplitN(name, "(", 2)[0]
		writeJSON(w, 200, map[string]any{"data": map[string]any{"Aggregate": map[string]any{name: []any{map[string]any{"meta": map[string]any{"count": 7}}}}}})
	case parts[0] == "backups" && len(parts) == 2:
		if !f.hasModule("backup-" + parts[1]) {
			weaviateError(w, 422, "no backup backend")
			return
		}
		if r.Method == http.MethodPost {
			var req struct {
				ID      string   `json:"id"`
				Include []string `json:"include"`
			}
			_ = json.Unmarshal(body, &req)
			b := backupStatus{ID: req.ID, Backend: parts[1], Classes: req.Include, Status: "SUCCESS"}
			f.backups[parts[1]] = append(f.backups[parts[1]], b)
			writeJSON(w, 200, backupStatus{ID: req.ID, Backend: parts[1], Classes: req.Include, Status: "STARTED"})
			return
		}
		writeJSON(w, 200, f.backups[parts[1]])
	case parts[0] == "backups" && len(parts) == 3:
		for _, b := range f.backups[parts[1]] {
			if b.ID == parts[2] {
				writeJSON(w, 200, b)
				return
			}
		}
		weaviateError(w, 404, "backup not found")
	default:
		weaviateError(w, 404, "no route "+path)
	}
}

func (f *fakeWeaviate) hasModule(m string) bool {
	for _, x := range f.modules {
		if x == m {
			return true
		}
	}
	return false
}

// seed gives the fake the fixture the source tests read: two collections joined by a cross-reference, one with named vectors, a multi-tenant collection with two tenants, and an alias.
func (f *fakeWeaviate) seed() {
	f.addClass(`{"class":"Author","description":"People who write articles","vectorizer":"text2vec-openai","vectorIndexType":"hnsw",
		"vectorIndexConfig":{"distance":"cosine","maxConnections":32,"efConstruction":128,"ef":-1,"pq":{"enabled":true},"bq":{"enabled":false}},
		"moduleConfig":{"text2vec-openai":{"model":"text-embedding-3-small","baseURL":"https://user:secret@proxy.example","vectorizeClassName":false}},
		"multiTenancyConfig":{"enabled":false},
		"replicationConfig":{"factor":3,"asyncEnabled":true,"deletionStrategy":"TimeBasedResolution"},
		"shardingConfig":{"desiredCount":2,"actualCount":2,"virtualPerPhysical":128,"key":"_id","strategy":"hash"},
		"properties":[{"name":"name","dataType":["text"],"tokenization":"word","indexFilterable":true,"indexSearchable":true,"indexRangeFilters":false},
			{"name":"age","dataType":["int"],"indexFilterable":true,"indexSearchable":false,"indexRangeFilters":true}]}`)
	f.addClass(`{"class":"Article","vectorConfig":{"title_vec":{"vectorizer":{"none":{}},"vectorIndexType":"hnsw","vectorIndexConfig":{"distance":"dot","maxConnections":16,"efConstruction":64,"ef":-1}},
		"body_vec":{"vectorizer":{"text2vec-cohere":{"model":"embed-v4","apiKey":"leak","properties":["body"]}},"vectorIndexType":"flat","vectorIndexConfig":{"distance":"cosine","bq":{"enabled":true}}}},
		"multiTenancyConfig":{"enabled":false},
		"replicationConfig":{"factor":1,"asyncEnabled":false,"deletionStrategy":"NoAutomatedResolution"},
		"shardingConfig":{"desiredCount":1,"key":"_id","strategy":"hash"},
		"properties":[{"name":"title","dataType":["text"],"tokenization":"field","indexFilterable":true,"indexSearchable":true,"indexRangeFilters":false},
			{"name":"published","dataType":["date"],"indexFilterable":true,"indexSearchable":false,"indexRangeFilters":true},
			{"name":"featured","dataType":["boolean"],"indexFilterable":true,"indexSearchable":false,"indexRangeFilters":false},
			{"name":"writtenBy","dataType":["Author"],"description":"Author of the article","indexFilterable":true,"indexSearchable":false,"indexRangeFilters":false},
			{"name":"meta","dataType":["object"],"indexFilterable":true,"indexSearchable":false,"indexRangeFilters":false,
				"nestedProperties":[{"name":"source","dataType":["text"],"tokenization":"word","indexFilterable":true,"indexSearchable":true,"indexRangeFilters":false}]}]}`)
	f.addClass(`{"class":"Ticket","vectorizer":"none","vectorIndexType":"hnsw","vectorIndexConfig":{"distance":"cosine"},
		"multiTenancyConfig":{"enabled":true,"autoTenantCreation":false,"autoTenantActivation":false},
		"replicationConfig":{"factor":1,"asyncEnabled":false,"deletionStrategy":"TimeBasedResolution"},
		"shardingConfig":{"desiredCount":0},
		"properties":[{"name":"subject","dataType":["text"],"tokenization":"word","indexFilterable":true,"indexSearchable":true,"indexRangeFilters":false}]}`)
	f.tenants["Ticket"] = []tenant{{Name: "globex", ActivityStatus: "COLD"}, {Name: "acme", ActivityStatus: "HOT"}}
	f.aliases = []alias{{Alias: "Writers", Class: "Author"}}
	f.shards["Author"] = []shardStatus{{Name: "s1", Status: "READY"}, {Name: "s2", Status: "READY"}}
	f.shards["Article"] = []shardStatus{{Name: "a1", Status: "READY"}}
	f.shards["Ticket"] = []shardStatus{{Name: "acme", Status: "READY"}, {Name: "globex", Status: "UNAVAILABLE"}}
	f.nodes[0].Shards = []nodeShard{
		{Name: "s1", Class: "Author", ObjectCount: 3, VectorIndexingStatus: "READY"},
		{Name: "s2", Class: "Author", ObjectCount: 4, VectorIndexingStatus: "INDEXING"},
		{Name: "acme", Class: "Ticket", ObjectCount: 1, VectorIndexingStatus: "READY"},
	}
	f.objects["Article"] = []object{{ID: "a-1", Class: "Article", Properties: map[string]any{
		"title": "Hello", "writtenBy": []any{map[string]any{"beacon": "weaviate://localhost/Author/x", "href": "/v1/objects/Author/x"}},
	}}}
	f.objects["Ticket/acme"] = []object{{ID: "t-1", Class: "Ticket", Properties: map[string]any{"subject": "Broken"}}}
}
