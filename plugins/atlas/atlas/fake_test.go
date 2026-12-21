package atlas

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// fakeAtlas serves the parts of the Atlas v2 API the plugin reads, under /api/atlas/v2 as an Atlas server does and under /datamap/api/atlas/v2 as Purview does, plus Purview's /datamap/api/search/query. Shapes follow atlas.apache.org/api/v2 and azure-rest-api-specs purviewdatamap.json 2023-09-01.
type fakeAtlas struct {
	mu sync.Mutex
	// entities are served by the bulk endpoint, by GUID; owned lists the GUIDs returned as referredEntities with each.
	entities map[string]map[string]any
	owned    map[string][]string
	// atlasSearch is the GUIDs basic search returns per typeName; purviewHits the values Purview's search returns.
	atlasSearch map[string][]string
	purviewHits []map[string]any
	glossaries  []map[string]any
	categories  map[string][]map[string]any
	terms       map[string][]map[string]any
	fail        map[string]int
	requests    []recorded
}

type recorded struct {
	method, path string
	query        map[string][]string
	body         map[string]any
	auth         string
}

func newFake() *fakeAtlas {
	return &fakeAtlas{
		entities: map[string]map[string]any{}, owned: map[string][]string{}, atlasSearch: map[string][]string{},
		categories: map[string][]map[string]any{}, terms: map[string][]map[string]any{}, fail: map[string]int{},
	}
}

func (f *fakeAtlas) add(e map[string]any, owned ...map[string]any) *fakeAtlas {
	guid := e["guid"].(string)
	f.entities[guid] = e
	for _, o := range owned {
		og := o["guid"].(string)
		f.entities[og] = o
		f.owned[guid] = append(f.owned[guid], og)
	}
	return f
}

func (f *fakeAtlas) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.requests = append(f.requests, recorded{method: r.Method, path: r.URL.Path, query: r.URL.Query(), body: body, auth: r.Header.Get("Authorization")})
	f.mu.Unlock()

	path := r.URL.Path
	if status := f.fail[path]; status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"errorCode":"ATLAS-500-00-001","errorMessage":"boom"}`))
		return
	}
	if path == "/datamap/api/search/query" {
		f.write(w, map[string]any{"@search.count": len(f.purviewHits), "value": f.purviewHits})
		return
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(path, "/datamap"), "/api/atlas/v2")
	switch {
	case rest == "/search/basic":
		typeName, _ := body["typeName"].(string)
		offset, _ := body["offset"].(float64)
		var headers []map[string]any
		guids := f.atlasSearch[typeName]
		for i := int(offset); i < len(guids) && i < int(offset)+pageSize; i++ {
			e := f.entities[guids[i]]
			headers = append(headers, map[string]any{"guid": guids[i], "typeName": e["typeName"], "status": e["status"]})
		}
		f.write(w, map[string]any{"queryType": "BASIC", "entities": headers})
	case rest == "/entity/bulk":
		var entities []map[string]any
		referred := map[string]any{}
		for _, g := range r.URL.Query()["guid"] {
			if e, ok := f.entities[g]; ok {
				entities = append(entities, e)
				for _, o := range f.owned[g] {
					referred[o] = f.entities[o]
				}
			}
		}
		f.write(w, map[string]any{"entities": entities, "referredEntities": referred})
	case rest == "/glossary":
		f.write(w, page(f.glossaries))
	case strings.HasSuffix(rest, "/categories"):
		f.write(w, page(f.categories[strings.Split(rest, "/")[2]]))
	case strings.HasSuffix(rest, "/terms"):
		f.write(w, page(f.terms[strings.Split(rest, "/")[2]]))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func page(list []map[string]any) []map[string]any {
	if list == nil {
		return []map[string]any{}
	}
	return list
}

func (f *fakeAtlas) write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeAtlas) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL
}

// requestsTo returns the requests made to paths ending in suffix.
func (f *fakeAtlas) requestsTo(suffix string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if strings.HasSuffix(r.path, suffix) {
			out = append(out, r)
		}
	}
	return out
}

// staticCredential stands in for Entra ID.
type staticCredential struct{ scopes []string }

func (s *staticCredential) GetToken(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	s.scopes = opts.Scopes
	return azcore.AccessToken{Token: "purview-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func discoverAtlas(t *testing.T, f *fakeAtlas, extra pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := discoverAtlasErr(t, f, extra)
	require.NoError(t, err)
	return res
}

func discoverAtlasErr(t *testing.T, f *fakeAtlas, extra pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	raw := pluginsdk.RawConfig{"url": f.start(t), "username": "marmot", "password": "s3cret"}
	for k, v := range extra {
		raw[k] = v
	}
	return (&Source{}).Discover(context.Background(), raw)
}

func discoverPurview(t *testing.T, f *fakeAtlas, cred *staticCredential, extra pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	raw := pluginsdk.RawConfig{
		"flavor": "purview", "account": "contoso", "tenant_id": "7c1e0f2a-0000-4000-8000-0000000000aa",
		"client_id": "7c1e0f2a-0000-4000-8000-0000000000bb", "client_secret": "e2e-secret",
	}
	for k, v := range extra {
		raw[k] = v
	}
	return (&Source{credential: cred, purviewBase: f.start(t)}).Discover(context.Background(), raw)
}

// Builders for entities in the shapes Atlas's bulk endpoint returns.

func ref(guid, typeName, qn string) map[string]any {
	return map[string]any{"guid": guid, "typeName": typeName, "uniqueAttributes": map[string]any{"qualifiedName": qn}}
}

func hiveDB(guid, db, cluster string) map[string]any {
	return map[string]any{
		"guid": guid, "typeName": "hive_db", "status": "ACTIVE",
		"attributes": map[string]any{"qualifiedName": db + "@" + cluster, "name": db, "clusterName": cluster, "owner": "etl_svc", "description": "Shop database"},
	}
}

func hiveColumn(guid, table, name, typ string, pos int) map[string]any {
	return map[string]any{
		"guid": guid, "typeName": "hive_column", "status": "ACTIVE",
		"attributes": map[string]any{"qualifiedName": table + "." + name, "name": name, "type": typ, "position": pos, "comment": name + " column"},
	}
}

func hiveTable(guid, db, table, cluster string, cols []map[string]any, extra map[string]any) map[string]any {
	colRefs := make([]any, 0, len(cols))
	for _, c := range cols {
		colRefs = append(colRefs, map[string]any{"guid": c["guid"], "typeName": "hive_column", "displayText": c["attributes"].(map[string]any)["name"], "relationshipStatus": "ACTIVE"})
	}
	attrs := map[string]any{"qualifiedName": db + "." + table + "@" + cluster, "name": table, "tableType": "MANAGED_TABLE"}
	rel := map[string]any{"columns": colRefs, "db": ref("db-"+db, "hive_db", db+"@"+cluster)}
	for k, v := range extra {
		if strings.HasPrefix(k, "rel:") {
			rel[strings.TrimPrefix(k, "rel:")] = v
			continue
		}
		attrs[k] = v
	}
	return map[string]any{"guid": guid, "typeName": "hive_table", "status": "ACTIVE", "attributes": attrs, "relationshipAttributes": rel}
}
