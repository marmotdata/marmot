package qdrant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeQdrant serves the parts of the Qdrant REST API the plugin calls, in the shapes Qdrant 1.20 returns them (https://api.qdrant.tech/api-reference), from in-memory state.
type fakeQdrant struct {
	t      *testing.T
	server *httptest.Server
	apiKey string

	mu          sync.Mutex
	collections map[string]map[string]any // name -> the result of GET /collections/{name}
	aliases     map[string]string
	snapshots   map[string][]string
	points      map[string][]map[string]any
	// fail answers a "METHOD path" with a status instead of serving it.
	fail map[string]int
	// requests records every "METHOD path" served, and bodies their decoded JSON bodies.
	requests []string
	bodies   map[string]any
}

func vectorsParams(v any) map[string]any {
	return map[string]any{
		"vectors": v, "shard_number": 1, "replication_factor": 1, "write_consistency_factor": 1, "on_disk_payload": true,
	}
}

func collectionResult(params map[string]any, schema map[string]any) map[string]any {
	return map[string]any{
		"status": "green", "optimizer_status": "ok", "indexed_vectors_count": 0, "points_count": 3, "segments_count": 8,
		"config": map[string]any{
			"params":              params,
			"hnsw_config":         map[string]any{"m": 16, "ef_construct": 100, "full_scan_threshold": 10000, "max_indexing_threads": 0, "on_disk": false},
			"optimizer_config":    map[string]any{"deleted_threshold": 0.2, "indexing_threshold": 10000, "max_segment_size": nil},
			"wal_config":          map[string]any{"wal_capacity_mb": 32},
			"quantization_config": nil,
		},
		"payload_schema": schema,
		"update_queue":   map[string]any{"length": 0},
		"created_at":     "2026-12-20T15:39:03.343Z",
	}
}

func newFake(t *testing.T) *fakeQdrant {
	f := &fakeQdrant{
		t:           t,
		collections: map[string]map[string]any{},
		aliases:     map[string]string{"products": "products_v1"},
		snapshots:   map[string][]string{"reviews": {"reviews-2.snapshot", "reviews-1.snapshot"}},
		points:      map[string][]map[string]any{},
		fail:        map[string]int{},
		bodies:      map[string]any{},
	}
	named := map[string]any{"text": map[string]any{"size": 4, "distance": "Cosine", "on_disk": true}, "image": map[string]any{"size": 3, "distance": "Euclid"}}
	v1 := vectorsParams(named)
	v1["sparse_vectors"] = map[string]any{"keywords": map[string]any{"modifier": "idf"}}
	f.collections["products_v1"] = collectionResult(v1, map[string]any{
		"category": map[string]any{"data_type": "keyword", "points": 3},
		"tenant":   map[string]any{"data_type": "keyword", "params": map[string]any{"type": "keyword", "is_tenant": true, "on_disk": nil}, "points": 3},
	})
	f.collections["products_v1"]["config"].(map[string]any)["quantization_config"] = map[string]any{"scalar": map[string]any{"type": "int8", "quantile": 0.99, "always_ram": true}}
	v2 := vectorsParams(map[string]any{"text": map[string]any{"size": 4, "distance": "Cosine"}, "image": map[string]any{"size": 3, "distance": "Euclid"}})
	v2["sparse_vectors"] = map[string]any{"keywords": map[string]any{"modifier": "idf"}}
	f.collections["products_v2"] = collectionResult(v2, map[string]any{})
	f.collections["reviews"] = collectionResult(vectorsParams(map[string]any{"size": 8, "distance": "Dot"}), map[string]any{
		"rating": map[string]any{"data_type": "integer", "points": 1},
	})
	f.points["products_v1"] = []map[string]any{
		{"id": 1, "payload": map[string]any{"name": "Kettle", "price": 25.0}},
		{"id": "5c56c793-69f3-4fbf-87e6-c4bf54c28c26", "payload": map[string]any{"name": "Lamp", "details": map[string]any{"colour": "white"}}},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeQdrant) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.server.URL}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fakeQdrant) served(req string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == req {
			n++
		}
	}
	return n
}

func ok(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "status": "ok", "time": 0.001})
}

func fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"error": msg}, "time": 0.001})
}

func (f *fakeQdrant) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.requests = append(f.requests, key)
	if f.apiKey != "" && r.Header.Get("api-key") != f.apiKey {
		fail(w, http.StatusUnauthorized, "Must provide an API key or an Authorization bearer token")
		return
	}
	if status, ok := f.fail[key]; ok {
		fail(w, status, "Service internal error: injected")
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.bodies[key] = body
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	notFound := func(name string) {
		fail(w, http.StatusNotFound, fmt.Sprintf("Not found: Collection `%s` doesn't exist!", name))
	}

	switch {
	case key == "GET /collections":
		names := []map[string]any{}
		for n := range f.collections {
			names = append(names, map[string]any{"name": n})
		}
		ok(w, map[string]any{"collections": names})
	case key == "GET /aliases":
		list := []map[string]any{}
		for a, c := range f.aliases {
			list = append(list, map[string]any{"alias_name": a, "collection_name": c})
		}
		ok(w, map[string]any{"aliases": list})
	case key == "POST /collections/aliases":
		for _, action := range body["actions"].([]any) {
			act := action.(map[string]any)
			if d, ok := act["delete_alias"].(map[string]any); ok {
				delete(f.aliases, d["alias_name"].(string))
			}
			if c, ok := act["create_alias"].(map[string]any); ok {
				f.aliases[c["alias_name"].(string)] = c["collection_name"].(string)
			}
		}
		ok(w, true)
	case len(parts) >= 2 && parts[0] == "collections":
		name := parts[1]
		coll, exists := f.collections[name]
		if !exists {
			if target, isAlias := f.aliases[name]; isAlias {
				coll, exists = f.collections[target], true
				name = target
			}
		}
		if !exists {
			notFound(name)
			return
		}
		rest := strings.Join(parts[2:], "/")
		switch {
		case r.Method == http.MethodGet && rest == "":
			ok(w, coll)
		case r.Method == http.MethodGet && rest == "snapshots":
			list := []map[string]any{}
			for _, s := range f.snapshots[name] {
				list = append(list, map[string]any{"name": s, "creation_time": "2026-12-20T15:39:07", "size": 315904})
			}
			ok(w, list)
		case r.Method == http.MethodPost && rest == "snapshots":
			s := fmt.Sprintf("%s-%d.snapshot", name, len(f.snapshots[name])+1)
			f.snapshots[name] = append(f.snapshots[name], s)
			ok(w, map[string]any{"name": s, "creation_time": "2026-12-20T15:40:00", "size": 1})
		case r.Method == http.MethodPost && rest == "points/scroll":
			ok(w, map[string]any{"points": f.points[name], "next_page_offset": nil})
		case r.Method == http.MethodPost && rest == "points/count":
			ok(w, map[string]any{"count": 2})
		case r.Method == http.MethodPut && rest == "index":
			schema := coll["payload_schema"].(map[string]any)
			schema[body["field_name"].(string)] = map[string]any{"data_type": body["field_schema"], "points": 0}
			ok(w, map[string]any{"operation_id": 1, "status": "completed"})
		case r.Method == http.MethodDelete && len(parts) == 4 && parts[2] == "index":
			delete(coll["payload_schema"].(map[string]any), parts[3])
			ok(w, map[string]any{"operation_id": 2, "status": "completed"})
		default:
			fail(w, http.StatusNotFound, "no such route")
		}
	default:
		fail(w, http.StatusNotFound, "no such route")
	}
}

// assetsByMRN indexes a discovery result.
func assetsByMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func sortedMRNs(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, a := range result.Assets {
		out = append(out, *a.MRN)
	}
	sort.Strings(out)
	return out
}
