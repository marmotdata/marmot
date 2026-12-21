package gravitino

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// fakeGravitino serves canned Gravitino REST responses by request path below /api, in the shapes of docs/open-api in apache/gravitino v2.0.0 and as a 2.0.0 server answers them. A path with no response answers 404 with Gravitino's error body.
type fakeGravitino struct {
	mu        sync.Mutex
	responses map[string]any
	statuses  map[string]int
	requests  []*http.Request
}

func newFake() *fakeGravitino {
	return &fakeGravitino{responses: map[string]any{}, statuses: map[string]int{}}
}

// on sets the body served for a path below /api, without its query.
func (f *fakeGravitino) on(path string, body any) *fakeGravitino {
	f.responses[path] = body
	delete(f.statuses, path)
	return f
}

// fail makes a path answer with a Gravitino error of the given HTTP status and code.
func (f *fakeGravitino) fail(path string, status, code int, typ, message string) *fakeGravitino {
	f.statuses[path] = status
	f.responses[path] = map[string]any{"code": code, "type": typ, "message": message, "stack": []string{"java.lang.RuntimeException: at somewhere"}}
	return f
}

func (f *fakeGravitino) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api")
	w.Header().Set("Content-Type", acceptHeader)
	body, ok := f.responses[path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 1003, "type": "NotFoundException", "message": "no " + path})
		return
	}
	if status := f.statuses[path]; status != 0 {
		w.WriteHeader(status)
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeGravitino) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL
}

func idents(ns []string, names ...string) map[string]any {
	ids := make([]map[string]any, 0, len(names))
	for _, n := range names {
		ids = append(ids, map[string]any{"namespace": ns, "name": n})
	}
	return map[string]any{"code": 0, "identifiers": ids}
}

func noTags() map[string]any { return map[string]any{"code": 0, "tags": []any{}} }

func noPolicies() map[string]any { return map[string]any{"code": 0, "policies": []any{}} }

func noOwner() map[string]any { return map[string]any{"code": 0} }

// withObject answers the tag, policy and owner reads of one object with nothing assigned.
func (f *fakeGravitino) withObject(ml, objType, fullName string) *fakeGravitino {
	base := "/metalakes/" + ml + "/objects/" + objType + "/" + fullName
	f.on(base+"/tags", noTags())
	f.on(base+"/policies", noPolicies())
	f.on("/metalakes/"+ml+"/owners/"+objType+"/"+fullName, noOwner())
	return f
}

// withCatalog adds a metalake holding one catalog with one schema, each with nothing assigned.
func (f *fakeGravitino) withCatalog(ml string, cat map[string]any, schemaName string) *fakeGravitino {
	name := cat["name"].(string)
	f.on("/metalakes", map[string]any{"code": 0, "metalakes": []any{map[string]any{"name": ml, "properties": map[string]string{"in-use": "true"}}}})
	f.on("/metalakes/"+ml+"/owners/metalake/"+ml, noOwner())
	f.on("/metalakes/"+ml+"/catalogs", map[string]any{"code": 0, "catalogs": []any{cat}})
	f.withObject(ml, objCatalog, name)
	f.on("/metalakes/"+ml+"/catalogs/"+name+"/schemas", idents([]string{ml, name}, schemaName))
	f.on("/metalakes/"+ml+"/catalogs/"+name+"/schemas/"+schemaName, map[string]any{"code": 0, "schema": map[string]any{"name": schemaName}})
	f.withObject(ml, objSchema, name+"."+schemaName)
	return f
}

// withTables lists tables in a schema, each with the given columns and nothing assigned.
func (f *fakeGravitino) withTables(ml, cat, sc string, tables ...map[string]any) *fakeGravitino {
	names := make([]string, 0, len(tables))
	for _, t := range tables {
		n := t["name"].(string)
		names = append(names, n)
		f.on("/metalakes/"+ml+"/catalogs/"+cat+"/schemas/"+sc+"/tables/"+n, map[string]any{"code": 0, "table": t})
		f.withObject(ml, objTable, cat+"."+sc+"."+n)
	}
	f.on("/metalakes/"+ml+"/catalogs/"+cat+"/schemas/"+sc+"/tables", idents([]string{ml, cat, sc}, names...))
	f.fail("/metalakes/"+ml+"/catalogs/"+cat+"/schemas/"+sc+"/views", http.StatusMethodNotAllowed, codeUnsupported, "UnsupportedOperationException", "Catalog does not support view operations")
	return f
}

func catalogOf(name, typ, prov string, props map[string]string) map[string]any {
	return map[string]any{"name": name, "type": typ, "provider": prov, "properties": props}
}

func simpleTable(name string) map[string]any {
	return map[string]any{"name": name, "columns": []any{map[string]any{"name": "id", "type": "integer", "nullable": false}}}
}

func discover(t *testing.T, f *fakeGravitino, extra pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	result, err := discoverErr(t, f, extra)
	require.NoError(t, err)
	return result
}

func discoverErr(t *testing.T, f *fakeGravitino, extra pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	raw := pluginsdk.RawConfig{"host": f.start(t)}
	for k, v := range extra {
		raw[k] = v
	}
	return (&Source{}).Discover(context.Background(), raw)
}

func findAsset(r *pluginsdk.DiscoveryResult, mrnValue string) *pluginsdk.Asset {
	for i := range r.Assets {
		if r.Assets[i].MRN != nil && *r.Assets[i].MRN == mrnValue {
			return &r.Assets[i]
		}
	}
	return nil
}

func hasEdge(r *pluginsdk.DiscoveryResult, source, target, typ string) bool {
	for _, l := range r.Lineage {
		if l.Source == source && l.Target == target && l.Type == typ {
			return true
		}
	}
	return false
}
