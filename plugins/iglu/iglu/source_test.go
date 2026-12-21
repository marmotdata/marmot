package iglu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testKey = "5fb3cf95-4a5f-4d0d-9b5c-1ad1f8d6e7a2"

func schemaBody(vendor, name, version, extra string) string {
	return `{"$schema":"http://iglucentral.com/schemas/com.snowplowanalytics.self-desc/schema/jsonschema/1-0-0#","self":{"vendor":"` + vendor + `","name":"` + name + `","format":"jsonschema","version":"` + version + `"},"description":"` + name + ` ` + version + `","type":"object","properties":{"id":{"type":"string"}` + extra + `},"required":["id"],"examples":[{"id":"x","email":"jane.doe@example.com"}]}`
}

func withMeta(body string, public bool, created string) string {
	pub := "false"
	if public {
		pub = "true"
	}
	return strings.Replace(body, `"description"`, `"metadata":{"createdAt":"`+created+`","updatedAt":"`+created+`","isPublic":`+pub+`},"description"`, 1)
}

// newServer fakes an Iglu Server's GET /api/schemas?repr=meta: public schemas for anyone, private ones too for the API key.
func newServer(t *testing.T) *httptest.Server {
	public := []string{
		withMeta(schemaBody("com.acme", "checkout", "1-0-0", ""), true, "2026-01-01T00:00:00Z"),
		withMeta(schemaBody("com.acme", "checkout", "1-0-1", `,"email":{"type":"string","examples":["jane.doe@example.com"]}`), true, "2026-02-01T00:00:00Z"),
	}
	private := withMeta(schemaBody("com.acme.internal", "payroll", "1-0-0", ""), false, "2026-03-01T00:00:00Z")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/schemas" || r.URL.Query().Get("repr") != "meta" {
			http.NotFound(w, r)
			return
		}
		items := public
		if r.Header.Get("apikey") == testKey {
			items = append(append([]string{}, public...), private)
		}
		_, _ = w.Write([]byte("[" + strings.Join(items, ",") + "]"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func discover(t *testing.T, config map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(context.Background(), config)
	require.NoError(t, err)
	return res
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestDiscoverServer(t *testing.T) {
	srv := newServer(t)

	anon := discover(t, map[string]any{"url": srv.URL + "/api/"})
	assert.Len(t, anon.Assets, 2)

	res := discover(t, map[string]any{"url": srv.URL, "api_key": testKey, "tags": []any{"snowplow"},
		"warehouse": map[string]any{"technology": "snowflake", "database": "snowplow"}})
	assets := byMRN(res)
	require.Len(t, assets, 5)

	checkout := assets[`mrn://asset/schema/iglu/"com.acme".checkout.jsonschema`]
	require.NotNil(t, checkout.MRN)
	assert.Equal(t, "com.acme/checkout", *checkout.Name)
	assert.Equal(t, "checkout 1-0-1", *checkout.Description)
	assert.Equal(t, []string{"snowplow"}, checkout.Tags)
	assert.Equal(t, map[string]any{
		"vendor": "com.acme", "schema_name": "checkout", "format": "jsonschema",
		"latest_version": "1-0-1", "versions": []string{"1-0-0", "1-0-1"}, "iglu_uri": "iglu:com.acme/checkout/jsonschema/1-0-1",
		"is_public": true, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-02-01T00:00:00Z",
	}, checkout.Metadata)
	var cols []column
	require.NoError(t, json.Unmarshal([]byte(checkout.Schema["columns"]), &cols))
	assert.Equal(t, []column{{Name: "id", DataType: "string"}, {Name: "email", DataType: "string", Nullable: true}}, cols)

	payroll := assets[`mrn://asset/schema/iglu/"com.acme.internal".payroll.jsonschema`]
	require.NotNil(t, payroll.MRN)
	assert.Equal(t, false, payroll.Metadata["is_public"])

	vendor := assets["mrn://asset/vendor/iglu/com.acme"]
	require.NotNil(t, vendor.MRN)
	assert.Equal(t, map[string]any{"vendor": "com.acme", "schema_count": 1}, vendor.Metadata)

	events := assets["mrn://asset/table/snowflake/snowplow.atomic.events"]
	require.NotNil(t, events.MRN)
	assert.Equal(t, []string{"Snowflake"}, events.Providers)
	assert.Equal(t, "EVENTS", *events.Name)

	var feeds []pluginsdk.LineageEdge
	for _, e := range res.Lineage {
		if e.Type == "FEEDS" {
			feeds = append(feeds, e)
		}
	}
	require.Len(t, feeds, 2)
	assert.Equal(t, `mrn://asset/schema/iglu/"com.acme".checkout.jsonschema`, feeds[0].Source)
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"id", "email"}, ToColumn: "UNSTRUCT_EVENT_COM_ACME_CHECKOUT_1"},
		{FromColumns: []string{"id", "email"}, ToColumn: "CONTEXTS_COM_ACME_CHECKOUT_1"},
	}, feeds[0].ColumnLineage)
	assert.Len(t, res.Lineage, 4)

	out, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "jane.doe@example.com")
	assert.NotContains(t, string(out), testKey)

	filtered := discover(t, map[string]any{"url": srv.URL, "api_key": testKey, "filter": map[string]any{"exclude": []any{"^com\\.acme\\.internal/"}}})
	assert.Len(t, filtered.Assets, 2)

	again := discover(t, map[string]any{"url": srv.URL, "api_key": testKey, "warehouse": map[string]any{"technology": "snowflake", "database": "snowplow"}})
	assert.Equal(t, res.Lineage, again.Lineage)
}

func TestDiscoverServerFailsOnErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Not enough permissions"}`))
	}))
	defer srv.Close()
	_, err := (&Source{}).Discover(context.Background(), map[string]any{"url": srv.URL, "api_key": testKey})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.Contains(t, err.Error(), "check api_key")
}

func newStatic(t *testing.T, index bool, served map[string]string) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("apikey") != "" {
			t.Errorf("a static repository was sent an API key")
		}
		if r.URL.Path == "/schemas" && index {
			var uris []string
			for k := range served {
				uris = append(uris, "iglu:"+k)
			}
			_ = json.NewEncoder(w).Encode(uris)
			return
		}
		if body, ok := served[strings.TrimPrefix(r.URL.Path, "/schemas/")]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestDiscoverStatic(t *testing.T) {
	served := map[string]string{
		"com.acme/checkout/jsonschema/1-0-0": schemaBody("com.acme", "checkout", "1-0-0", ""),
		"com.acme/checkout/jsonschema/2-0-0": schemaBody("com.acme", "checkout", "2-0-0", `,"total":{"type":"number"}`),
		"com.other/page/jsonschema/1-0-0":    schemaBody("com.other", "page", "1-0-0", ""),
	}
	srv, _ := newStatic(t, true, served)
	res := discover(t, map[string]any{"registry_type": "static", "url": srv.URL + "/",
		"warehouse": map[string]any{"technology": "redshift", "database": "dev"}})
	assets := byMRN(res)
	assert.Len(t, assets, 7)
	checkout := assets[`mrn://asset/schema/iglu/"com.acme".checkout.jsonschema`]
	require.NotNil(t, checkout.MRN)
	assert.Equal(t, []string{"1-0-0", "2-0-0"}, checkout.Metadata["versions"])
	assert.NotContains(t, checkout.Metadata, "is_public")
	assert.NotContains(t, checkout.Metadata, "created_at")
	assert.Contains(t, assets, "mrn://asset/table/redshift/dev.atomic.com_acme_checkout_1")
	assert.Contains(t, assets, "mrn://asset/table/redshift/dev.atomic.com_acme_checkout_2")
	assert.Contains(t, assets, "mrn://asset/table/redshift/dev.atomic.com_other_page_1")

	srv, calls := newStatic(t, false, served)
	res = discover(t, map[string]any{"registry_type": "static", "url": srv.URL, "schema_keys": []any{"iglu:com.other/page/jsonschema/1-0-0"}})
	assert.Len(t, res.Assets, 2)
	assert.Equal(t, int32(1), calls.Load())

	_, err := (&Source{}).Discover(context.Background(), map[string]any{"registry_type": "static", "url": srv.URL})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "schema_keys")

	_, err = (&Source{}).Discover(context.Background(), map[string]any{"registry_type": "static", "url": srv.URL, "schema_keys": []any{"com.other/page/jsonschema/1-0-0", "com.other/gone/jsonschema/1-0-0"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "com.other/gone")
}

func TestDiscoverDirectory(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(dir, "schemas", filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	write("com.acme/checkout/jsonschema/1-0-0", schemaBody("com.acme", "checkout", "1-0-0", ""))
	write("com.acme/checkout/jsonschema/1-1-0", schemaBody("com.acme", "checkout", "1-1-0", ""))
	write("com.acme/checkout/jsonschema/README.md", "not a schema")
	write("README.md", "not a schema")

	res := discover(t, map[string]any{"registry_type": "directory", "directory": dir, "warehouse": map[string]any{"technology": "bigquery", "database": "proj", "legacy_column_names": true}})
	assets := byMRN(res)
	require.Len(t, assets, 3)
	assert.Equal(t, "1-1-0", assets[`mrn://asset/schema/iglu/"com.acme".checkout.jsonschema`].Metadata["latest_version"])
	var cols []string
	for _, e := range res.Lineage {
		for _, c := range e.ColumnLineage {
			cols = append(cols, c.ToColumn)
		}
	}
	assert.Equal(t, []string{"unstruct_event_com_acme_checkout_1_0_0", "contexts_com_acme_checkout_1_0_0", "unstruct_event_com_acme_checkout_1_1_0", "contexts_com_acme_checkout_1_1_0"}, cols)

	_, err := (&Source{}).Discover(context.Background(), map[string]any{"registry_type": "directory", "directory": filepath.Join(dir, "schemas"), "schema_keys": []any{"com.acme/checkout/jsonschema/2-0-0"}})
	assert.ErrorContains(t, err, "not in")

	write("com.acme/broken/jsonschema/1-0-0", "{")
	_, err = (&Source{}).Discover(context.Background(), map[string]any{"registry_type": "directory", "directory": dir})
	assert.ErrorContains(t, err, "not JSON")
}

func TestValidate(t *testing.T) {
	good := []map[string]any{
		{"url": "https://iglu.example.com"},
		{"registry_type": "static", "url": "https://iglucentral.com"},
		{"registry_type": "directory", "directory": "/srv/iglu"},
	}
	for _, c := range good {
		_, err := (&Source{}).Validate(c)
		assert.NoError(t, err, "%v", c)
	}
	bad := []map[string]any{
		{},
		{"url": "ftp://iglu"},
		{"url": "https://iglu", "schema_keys": []any{"com.a/b/jsonschema/1-0-0"}},
		{"registry_type": "static", "url": "https://iglu", "api_key": "k"},
		{"registry_type": "static", "url": "https://iglu", "schema_keys": []any{"nope"}},
		{"registry_type": "directory"},
		{"registry_type": "directory", "directory": "/x", "url": "https://iglu"},
		{"registry_type": "server", "url": "https://iglu", "directory": "/x"},
		{"registry_type": "s3", "url": "https://iglu"},
		{"url": "https://iglu", "warehouse": map[string]any{"technology": "snowflake"}},
	}
	for _, c := range bad {
		_, err := (&Source{}).Validate(c)
		assert.Error(t, err, "%v", c)
	}
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "iglu", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	assert.True(t, m.Federates)
	for _, s := range m.AssetSchemas {
		assert.NotEmpty(t, s.Fields, s.DisplayName)
	}
}
