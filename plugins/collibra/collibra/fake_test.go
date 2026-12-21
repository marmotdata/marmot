package collibra

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeCollibra serves the parts of the Collibra Core API 2.0 the plugin reads, under /rest/2.0, with the shapes of dgc-rest.json. Cursor-paged lists are cut into pages of cursorPage results.
type fakeCollibra struct {
	mu               sync.Mutex
	assetTypes       []map[string]any
	communities      []map[string]any
	domains          []map[string]any
	assets           map[string][]map[string]any // by domain ID
	attributes       map[string][]map[string]any // by asset ID
	tags             map[string][]string         // tag name to asset IDs
	responsibilities []map[string]any
	users            map[string]map[string]any
	groups           map[string]map[string]any
	relationTypes    []map[string]any
	relations        map[string][]map[string]any // by relation type ID
	cursorPage       int
	fail             map[string]int
	requests         []string
}

func newFake() *fakeCollibra {
	return &fakeCollibra{
		assets: map[string][]map[string]any{}, attributes: map[string][]map[string]any{}, tags: map[string][]string{},
		users: map[string]map[string]any{}, groups: map[string]map[string]any{}, relations: map[string][]map[string]any{},
		fail: map[string]int{}, cursorPage: 2,
	}
}

func (f *fakeCollibra) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeCollibra) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.URL.Path+"?"+r.URL.RawQuery)
	if user, pass, ok := r.BasicAuth(); (!ok || user != "marmot" || pass != "secret") && r.Header.Get("Authorization") != "Bearer jwt-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/rest/2.0")
	if code := f.fail[path]; code != 0 {
		w.WriteHeader(code)
		return
	}
	q := r.URL.Query()
	switch {
	case path == "/assetTypes":
		f.offsetPage(w, q, f.assetTypes)
	case path == "/communities":
		f.cursor(w, q, f.communities)
	case path == "/domains":
		f.cursor(w, q, f.domains)
	case path == "/assets" && q.Has("tagNames"):
		var out []map[string]any
		for _, id := range f.tags[q.Get("tagNames")] {
			out = append(out, map[string]any{"id": id})
		}
		f.cursor(w, q, out)
	case path == "/assets":
		list := f.assets[q.Get("domainId")]
		if types := q["typePublicIds"]; len(types) > 0 {
			var kept []map[string]any
			for _, a := range list {
				for _, t := range types {
					if a["_publicId"] == t {
						kept = append(kept, a)
					}
				}
			}
			list = kept
		}
		f.cursor(w, q, list)
	case path == "/attributes":
		f.cursor(w, q, f.attributes[q.Get("assetId")])
	case path == "/tags":
		var out []map[string]any
		var names []string
		for n := range f.tags {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			out = append(out, map[string]any{"id": "tag-" + n, "name": n, "assetsCount": len(f.tags[n])})
		}
		f.offsetPage(w, q, out)
	case path == "/responsibilities":
		ids := map[string]bool{}
		for _, id := range q["resourceIds"] {
			ids[id] = true
		}
		var out []map[string]any
		for _, rs := range f.responsibilities {
			if ids[rs["baseResource"].(map[string]any)["id"].(string)] {
				out = append(out, rs)
			}
		}
		f.offsetPage(w, q, out)
	case strings.HasPrefix(path, "/users/"):
		f.one(w, f.users[strings.TrimPrefix(path, "/users/")])
	case strings.HasPrefix(path, "/userGroups/"):
		f.one(w, f.groups[strings.TrimPrefix(path, "/userGroups/")])
	case path == "/relationTypes":
		f.offsetPage(w, q, f.relationTypes)
	case path == "/relations":
		f.cursor(w, q, f.relations[q.Get("relationTypeId")])
	default:
		w.WriteHeader(599)
	}
}

func (f *fakeCollibra) one(w http.ResponseWriter, v map[string]any) {
	if v == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeCollibra) cursor(w http.ResponseWriter, q map[string][]string, list []map[string]any) {
	if _, ok := q["cursor"]; !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	start, _ := strconv.Atoi(first(q["cursor"]))
	end := min(start+f.cursorPage, len(list))
	if start > len(list) {
		start = len(list)
	}
	resp := map[string]any{"limit": f.cursorPage, "results": strip(list[start:end])}
	if end < len(list) {
		resp["nextCursor"] = strconv.Itoa(end)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (f *fakeCollibra) offsetPage(w http.ResponseWriter, q map[string][]string, list []map[string]any) {
	offset, _ := strconv.Atoi(first(q["offset"]))
	limit, _ := strconv.Atoi(first(q["limit"]))
	end := min(offset+limit, len(list))
	if offset > len(list) {
		offset = len(list)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total": len(list), "offset": offset, "limit": limit, "results": strip(list[offset:end])})
}

// strip removes the fake's own keys, which start with an underscore.
func strip(list []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, m := range list {
		c := map[string]any{}
		for k, v := range m {
			if !strings.HasPrefix(k, "_") {
				c[k] = v
			}
		}
		out = append(out, c)
	}
	return out
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

func named(id, name string) map[string]any { return map[string]any{"id": id, "name": name} }

func (f *fakeCollibra) addType(id, name, publicID, parent string) {
	t := map[string]any{"id": id, "name": name, "publicId": publicID}
	if parent != "" {
		t["parent"] = named(parent, "")
	}
	f.assetTypes = append(f.assetTypes, t)
}

func (f *fakeCollibra) addAsset(domainID, id, fullName, displayName, typeID, typeName, publicID, status string, attrs ...[2]any) {
	a := map[string]any{"id": id, "name": fullName, "displayName": displayName, "domain": named(domainID, ""), "type": named(typeID, typeName), "_publicId": publicID}
	if status != "" {
		a["status"] = named("st-"+status, status)
	}
	f.assets[domainID] = append(f.assets[domainID], a)
	for i, kv := range attrs {
		f.attributes[id] = append(f.attributes[id], map[string]any{
			"id": id + "-attr-" + strconv.Itoa(i), "asset": named(id, fullName), "type": named("at-"+kv[0].(string), kv[0].(string)), "value": kv[1],
		})
	}
}

func (f *fakeCollibra) addResponsibility(resource, role, ownerID, ownerType string) {
	f.responsibilities = append(f.responsibilities, map[string]any{
		"id": "resp-" + resource + "-" + ownerID, "role": named("role-"+role, role),
		"baseResource": map[string]any{"id": resource}, "owner": map[string]any{"id": ownerID, "resourceType": ownerType},
	})
}

func (f *fakeCollibra) addRelationType(id, role, coRole string) {
	f.relationTypes = append(f.relationTypes, map[string]any{"id": id, "publicId": id, "role": role, "coRole": coRole})
}

func (f *fakeCollibra) addRelation(typeID, source, target string) {
	f.relations[typeID] = append(f.relations[typeID], map[string]any{
		"id": typeID + ":" + source + ":" + target, "source": named(source, ""), "target": named(target, ""), "type": map[string]any{"id": typeID},
	})
}
