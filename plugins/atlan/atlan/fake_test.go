package atlan

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeAtlan serves index search and the typedefs under /api/meta, in the shapes of Atlan's SDK models. It evaluates the few query clauses the plugin writes: term and terms on __state, __typeName.keyword, __guid, qualifiedName and connectionQualifiedName, exists, and must_not on types. A clause it does not know fails the request, so the plugin cannot drift from what the fake checks.
type fakeAtlan struct {
	mu       sync.Mutex
	token    string
	entities []map[string]any
	tags     []map[string]any
	cms      []map[string]any
	fail     map[string]int
	searches []searchRequest
	pageSize int
}

func newFake() *fakeAtlan { return &fakeAtlan{token: "test-token", fail: map[string]int{}} }

func (f *fakeAtlan) add(e ...map[string]any) *fakeAtlan {
	f.entities = append(f.entities, e...)
	return f
}

func (f *fakeAtlan) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+f.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if n := f.fail[r.URL.Path]; n != 0 {
			w.WriteHeader(n)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/meta/types/typedefs/":
			switch r.URL.Query().Get("type") {
			case "CLASSIFICATION":
				writeJSON(w, map[string]any{"classificationDefs": f.tags})
			case "BUSINESS_METADATA":
				writeJSON(w, map[string]any{"businessMetadataDefs": f.cms})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/meta/search/indexsearch":
			var req searchRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.searches = append(f.searches, req)
			var hits []map[string]any
			for _, e := range f.entities {
				ok, err := matches(e, req.DSL.Query)
				if err != nil {
					t.Errorf("fake: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if ok {
					hits = append(hits, e)
				}
			}
			slices.SortFunc(hits, func(a, b map[string]any) int { return strings.Compare(a["guid"].(string), b["guid"].(string)) })
			size := req.DSL.Size
			if f.pageSize > 0 {
				size = min(size, f.pageSize)
			}
			page := []map[string]any{}
			if req.DSL.From < len(hits) {
				page = hits[req.DSL.From:min(req.DSL.From+size, len(hits))]
			}
			writeJSON(w, map[string]any{"approximateCount": len(hits), "entities": page})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// field reads the value a query field names on an entity.
func field(e map[string]any, name string) any {
	attrs, _ := e["attributes"].(map[string]any)
	switch name {
	case "__state":
		if s, ok := e["status"].(string); ok {
			return s
		}
		return "ACTIVE"
	case "__typeName.keyword":
		return e["typeName"]
	case "__guid":
		return e["guid"]
	default:
		return attrs[name]
	}
}

func matches(e map[string]any, q map[string]any) (bool, error) {
	for kind, body := range q {
		switch kind {
		case "bool":
			b := body.(map[string]any)
			for clause, list := range b {
				for _, sub := range list.([]any) {
					ok, err := matches(e, sub.(map[string]any))
					if err != nil {
						return false, err
					}
					switch clause {
					case "filter", "must":
						if !ok {
							return false, nil
						}
					case "must_not":
						if ok {
							return false, nil
						}
					default:
						return false, errUnknown(clause)
					}
				}
			}
		case "term":
			for k, v := range body.(map[string]any) {
				if field(e, k) != v {
					return false, nil
				}
			}
		case "terms":
			for k, v := range body.(map[string]any) {
				found := false
				for _, want := range v.([]any) {
					if field(e, k) == want {
						found = true
					}
				}
				if !found {
					return false, nil
				}
			}
		case "exists":
			if field(e, body.(map[string]any)["field"].(string)) == nil {
				return false, nil
			}
		default:
			return false, errUnknown(kind)
		}
	}
	return true, nil
}

type errUnknown string

func (e errUnknown) Error() string { return "query clause not served: " + string(e) }

func ent(guid, typeName string, attrs map[string]any) map[string]any {
	return map[string]any{"guid": guid, "typeName": typeName, "status": "ACTIVE", "attributes": attrs}
}

func refTo(guid, typeName, qn string) map[string]any {
	return map[string]any{"guid": guid, "typeName": typeName, "uniqueAttributes": map[string]any{"qualifiedName": qn}}
}
