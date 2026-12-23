package opensearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	opensearchgo "github.com/opensearch-project/opensearch-go/v5"
	"github.com/opensearch-project/opensearch-go/v5/opensearchapi"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSource_Validate(t *testing.T) {
	tests := []struct {
		name        string
		config      pluginsdk.RawConfig
		wantErr     bool
		errContains string
	}{
		{
			name: "valid config with addresses",
			config: pluginsdk.RawConfig{
				"addresses": []interface{}{"http://localhost:9200"},
			},
			wantErr: false,
		},
		{
			name: "valid config with basic auth",
			config: pluginsdk.RawConfig{
				"addresses": []interface{}{"http://localhost:9200"},
				"username":  "admin",
				"password":  "admin",
			},
			wantErr: false,
		},
		{
			name:        "missing addresses",
			config:      pluginsdk.RawConfig{},
			wantErr:     true,
			errContains: "addresses",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Source{}
			_, err := s.Validate(tt.config)

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestSource_Validate_Defaults(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{
		"addresses": []interface{}{"http://localhost:9200"},
	})
	require.NoError(t, err)

	assert.True(t, s.config.IncludeDataStreams)
	assert.True(t, s.config.IncludeAliases)
	assert.True(t, s.config.IncludeIndexStats)
	assert.False(t, s.config.IncludeSystemIndices)
}

func TestSource_Validate_ExplicitFalse(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{
		"addresses":            []interface{}{"http://localhost:9200"},
		"include_data_streams": false,
		"include_aliases":      false,
		"include_index_stats":  false,
	})
	require.NoError(t, err)

	assert.False(t, s.config.IncludeDataStreams)
	assert.False(t, s.config.IncludeAliases)
	assert.False(t, s.config.IncludeIndexStats)
}

func TestFlattenMappingProperties(t *testing.T) {
	tests := []struct {
		name       string
		prefix     string
		properties map[string]interface{}
		wantCount  int
		wantFields map[string]string
	}{
		{
			name:   "simple fields",
			prefix: "",
			properties: map[string]interface{}{
				"title": map[string]interface{}{"type": "text"},
				"count": map[string]interface{}{"type": "long"},
			},
			wantCount: 2,
			wantFields: map[string]string{
				"title": "text",
				"count": "long",
			},
		},
		{
			name:   "nested properties",
			prefix: "",
			properties: map[string]interface{}{
				"user": map[string]interface{}{
					"properties": map[string]interface{}{
						"name":  map[string]interface{}{"type": "keyword"},
						"email": map[string]interface{}{"type": "keyword"},
					},
				},
			},
			wantCount: 2,
			wantFields: map[string]string{
				"user.name":  "keyword",
				"user.email": "keyword",
			},
		},
		{
			name:   "deeply nested",
			prefix: "",
			properties: map[string]interface{}{
				"location": map[string]interface{}{
					"properties": map[string]interface{}{
						"address": map[string]interface{}{
							"properties": map[string]interface{}{
								"street": map[string]interface{}{"type": "text"},
							},
						},
					},
				},
			},
			wantCount:  1,
			wantFields: map[string]string{"location.address.street": "text"},
		},
		{
			name:       "empty properties",
			prefix:     "",
			properties: map[string]interface{}{},
			wantCount:  0,
			wantFields: map[string]string{},
		},
		{
			name:   "field without type is skipped",
			prefix: "",
			properties: map[string]interface{}{
				"weird": map[string]interface{}{"meta": "something"},
			},
			wantCount:  0,
			wantFields: map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			columns := flattenMappingProperties(tt.prefix, tt.properties)
			assert.Len(t, columns, tt.wantCount)

			for _, col := range columns {
				name, _ := col["name"].(string)
				expectedType, exists := tt.wantFields[name]
				if assert.True(t, exists, "unexpected field: %s", name) {
					assert.Equal(t, expectedType, col["type"])
				}
			}
		})
	}
}

func TestSource_Discover(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == "/":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"cluster_name": "test-cluster",
				"version":      map[string]interface{}{"number": "2.12.0", "distribution": "opensearch"},
			})

		case r.URL.Path == "/_cat/indices":
			assert.Equal(t, "b", r.URL.Query().Get("bytes"), "sizes are asked for in bytes")
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{
					"index":                "logs-2024.01",
					"health":               "green",
					"status":               "open",
					"uuid":                 "abc123",
					"pri":                  "1",
					"rep":                  "0",
					"docs.count":           "1000",
					"store.size":           "10485760",
					"creation.date.string": "2024-01-01T00:00:00.000Z",
				},
				{
					"index":      ".internal-index",
					"health":     "green",
					"status":     "open",
					"uuid":       "def456",
					"pri":        "1",
					"rep":        "0",
					"docs.count": "50",
					"store.size": "1048576",
				},
			})

		case r.URL.Path == "/logs-2024.01/_mapping":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"logs-2024.01": map[string]interface{}{
					"mappings": map[string]interface{}{
						"properties": map[string]interface{}{
							"message":   map[string]interface{}{"type": "text"},
							"timestamp": map[string]interface{}{"type": "date"},
						},
					},
				},
			})

		case r.URL.Path == "/_data_stream":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data_streams": []map[string]interface{}{
					{
						"name":            "logs-nginx",
						"timestamp_field": map[string]interface{}{"name": "@timestamp"},
						"indices": []map[string]interface{}{
							{"index_name": ".ds-logs-nginx-000001", "index_uuid": "u1"},
							{"index_name": ".ds-logs-nginx-000002", "index_uuid": "u2"},
						},
						"generation": 2,
						"status":     "GREEN",
						"template":   "logs-template",
					},
				},
			})

		case r.URL.Path == "/_cat/aliases":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{
					"alias":          "current-logs",
					"index":          "logs-2024.01",
					"filter":         "-",
					"is_write_index": "true",
				},
			})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{
		"addresses": []interface{}{server.URL},
	})
	require.NoError(t, err)

	s.client, err = opensearchapi.NewClient(opensearchapi.Config{
		Client: opensearchgo.Config{Addresses: []string{server.URL}},
	})
	require.NoError(t, err)

	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{
		"addresses": []interface{}{server.URL},
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	var indexAssets, dsAssets, aliasAssets int
	for _, a := range result.Assets {
		switch a.Type {
		case "Table":
			indexAssets++
			assert.Equal(t, "logs-2024.01", *a.Name)
			assert.Contains(t, *a.MRN, "mrn://asset/table/opensearch/")
			assert.Equal(t, []string{"OpenSearch"}, a.Providers)
			assert.Equal(t, "test-cluster", a.Metadata["cluster"])
		case "Data Stream":
			dsAssets++
			assert.Equal(t, "logs-nginx", *a.Name)
			assert.Contains(t, *a.MRN, "mrn://asset/data-stream/opensearch/")
		case "Alias":
			aliasAssets++
			assert.Equal(t, "current-logs", *a.Name)
			assert.Contains(t, *a.MRN, "mrn://asset/alias/opensearch/")
		}
	}

	assert.Equal(t, 1, indexAssets, "should discover 1 non-system index")
	assert.Equal(t, 1, dsAssets, "should discover 1 data stream")
	assert.Equal(t, 1, aliasAssets, "should discover 1 alias")

	assert.GreaterOrEqual(t, len(result.Lineage), 1)

	var referencesCount int
	for _, edge := range result.Lineage {
		if edge.Type == "REFERENCES" {
			referencesCount++
		}
	}
	assert.Equal(t, 1, referencesCount, "alias should REFERENCE 1 index")

	assert.GreaterOrEqual(t, len(result.Statistics), 1)
	assert.Equal(t, "docs_count", result.Statistics[0].MetricName)
	assert.Equal(t, float64(1000), result.Statistics[0].Value)
	size := result.Statistics[1]
	assert.Equal(t, "asset.size_bytes", size.MetricName)
	assert.Equal(t, float64(10485760), size.Value)
}

// assertLineageOnlyReferencesDiscoveredAssets is the guard for the bug
// class this plugin family kept reproducing: an edge naming an MRN the
// same run never emits is silently dropped by the server, so the lineage
// disappears instead of failing loudly.
func assertLineageOnlyReferencesDiscoveredAssets(t *testing.T, result *pluginsdk.DiscoveryResult) {
	t.Helper()

	emitted := make(map[string]struct{}, len(result.Assets))
	for _, a := range result.Assets {
		if a.MRN != nil {
			emitted[*a.MRN] = struct{}{}
		}
	}

	for _, edge := range result.Lineage {
		assert.Contains(t, emitted, edge.Source,
			"lineage edge source %q has no asset behind it", edge.Source)
		assert.Contains(t, emitted, edge.Target,
			"lineage edge target %q has no asset behind it", edge.Target)
	}
}

// An alias over a system index must not emit an edge when the index itself
// was filtered out of discovery.
func TestSource_Discover_AliasOverSystemIndexEmitsNoDanglingEdge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"cluster_name": "test-cluster",
				"version":      map[string]interface{}{"number": "2.12.0", "distribution": "opensearch"},
			})

		case "/_cat/indices":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{"index": "logs", "health": "green", "status": "open", "uuid": "a", "pri": "1", "rep": "0", "docs.count": "1", "store.size": "1024"},
				{"index": ".internal-index", "health": "green", "status": "open", "uuid": "b", "pri": "1", "rep": "0", "docs.count": "1", "store.size": "1024"},
			})

		case "/_data_stream":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data_streams": []interface{}{}})

		case "/_cat/aliases":
			// One alias spans a normal index and a system index.
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{"alias": "everything", "index": "logs", "filter": "-", "is_write_index": "true"},
				{"alias": "everything", "index": ".internal-index", "filter": "-", "is_write_index": "false"},
			})

		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{})
		}
	}))
	defer server.Close()

	cfg := pluginsdk.RawConfig{
		"addresses":              []interface{}{server.URL},
		"include_system_indices": false,
	}

	s := &Source{}
	_, err := s.Validate(cfg)
	require.NoError(t, err)

	s.client, err = opensearchapi.NewClient(opensearchapi.Config{
		Client: opensearchgo.Config{Addresses: []string{server.URL}},
	})
	require.NoError(t, err)

	result, err := s.Discover(context.Background(), cfg)
	require.NoError(t, err)

	assertLineageOnlyReferencesDiscoveredAssets(t, result)

	var targets []string
	for _, e := range result.Lineage {
		if e.Type == "REFERENCES" {
			targets = append(targets, e.Target)
		}
	}
	assert.Equal(t, []string{"mrn://asset/table/opensearch/logs"}, targets)
}

func TestDiscover_ZoneAppearsInEveryMRN(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"cluster_name": "test-cluster",
				"version":      map[string]interface{}{"number": "2.12.0", "distribution": "opensearch"},
			})
		case r.URL.Path == "/_cat/indices":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{"index": "logs", "health": "green", "status": "open", "uuid": "a", "pri": "1", "rep": "0", "docs.count": "1", "store.size": "1048576"},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{})
		}
	}))
	defer server.Close()

	cfg := pluginsdk.RawConfig{"addresses": []interface{}{server.URL}, "zone": "prod-eu"}
	s := &Source{}
	_, err := s.Validate(cfg)
	require.NoError(t, err)

	result, err := s.Discover(context.Background(), cfg)
	require.NoError(t, err)

	var found bool
	for _, a := range result.Assets {
		if a.Type == "Table" {
			found = true
			assert.Equal(t, "mrn://asset/table/opensearch@prod-eu/logs", *a.MRN)
			assert.Empty(t, a.PreviousMRNs, "the MRN without a zone is what earlier releases produced")
		}
	}
	assert.True(t, found)

	require.Len(t, result.ZoneBindings, 1)
	assert.Equal(t, "OpenSearch", result.ZoneBindings[0].Provider)
	assert.Equal(t, "prod-eu", result.ZoneBindings[0].Zone)
}

func TestZoneBindings_HostPortFromAddresses(t *testing.T) {
	cfg := &Config{Addresses: []string{"https://OS.internal:9200", "https://os.internal:9200", "http://other"}}
	cfg.Zone = "prod"

	assert.Equal(t, []pluginsdk.ZoneBinding{
		{Provider: "OpenSearch", Host: "os.internal:9200", Zone: "prod"},
		{Provider: "OpenSearch", Host: "other:80", Zone: "prod"},
	}, (&Source{config: cfg}).zoneBindings())
}

// TestDiscover_ReadsIndexCreationDate answers _cat/indices as OpenSearch does: only the default columns, which leave out creation.date.string, unless the h parameter names the columns wanted.
func TestDiscover_ReadsIndexCreationDate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"cluster_name": "test-cluster", "version": map[string]interface{}{"number": "2.12.0"}})
		case "/_cat/indices":
			row := map[string]interface{}{"health": "green", "status": "open", "index": "orders", "uuid": "u1", "pri": "1", "rep": "0", "docs.count": "5", "docs.deleted": "0", "store.size": "1024", "pri.store.size": "1024"}
			if h := r.URL.Query().Get("h"); h != "" {
				row = map[string]interface{}{}
				full := map[string]interface{}{"health": "green", "status": "open", "index": "orders", "uuid": "u1", "pri": "1", "rep": "0", "docs.count": "5", "store.size": "1024", "creation.date.string": "2026-01-02T03:04:05.678Z"}
				for _, col := range strings.Split(h, ",") {
					if v, ok := full[col]; ok {
						row[col] = v
					}
				}
			}
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{row})
		case "/_data_stream":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data_streams": []interface{}{}})
		case "/_cat/aliases":
			_ = json.NewEncoder(w).Encode([]interface{}{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	s := &Source{}
	raw := pluginsdk.RawConfig{"addresses": []interface{}{server.URL}}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	s.client, err = opensearchapi.NewClient(opensearchapi.Config{Client: opensearchgo.Config{Addresses: []string{server.URL}}})
	require.NoError(t, err)

	result, err := s.Discover(context.Background(), raw)
	require.NoError(t, err)
	var found bool
	for _, a := range result.Assets {
		if a.Type == "Table" {
			found = true
			assert.Equal(t, "2026-01-02T03:04:05.678Z", a.Metadata["creation_date"])
			assert.Equal(t, int64(5), a.Metadata["docs_count"])
			assert.NotContains(t, a.Metadata, "store_size")
			assert.Equal(t, "green", a.Metadata["health"])
		}
	}
	assert.True(t, found, "the index is catalogued")
}

// TestDiscover_SendsOnlyItsOwnRequests checks the client keeps to the configured address and the five discovery calls: node discovery, node stats polling and health probes would reach nodes by their published addresses, which a cluster behind a load balancer does not expose.
func TestDiscover_SendsOnlyItsOwnRequests(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"cluster_name": "test-cluster", "version": map[string]interface{}{"number": "3.0.0", "distribution": "opensearch"}})
		case "/_cat/indices":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{{"index": "orders", "health": "green", "status": "open", "uuid": "u1", "pri": "1", "rep": "0", "docs.count": "5", "store.size": "1024"}})
		case "/orders/_mapping":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"orders": map[string]interface{}{"mappings": map[string]interface{}{"properties": map[string]interface{}{"id": map[string]interface{}{"type": "keyword"}}}}})
		case "/_data_stream":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data_streams": []interface{}{}})
		case "/_cat/aliases":
			_ = json.NewEncoder(w).Encode([]interface{}{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := pluginsdk.RawConfig{"addresses": []interface{}{server.URL}}
	s := &Source{}
	_, err := s.Validate(cfg)
	require.NoError(t, err)

	_, err = s.Discover(context.Background(), cfg)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	assert.ElementsMatch(t, []string{
		"GET /",
		"GET /_cat/indices",
		"GET /orders/_mapping",
		"GET /_data_stream",
		"GET /_cat/aliases",
	}, seen)
}

// TestDiscover_KeepsSchemaWithAFieldTypeTheClientDoesNotKnow answers _mapping with a field type from a plugin, which the typed client's API specification does not list.
func TestDiscover_KeepsSchemaWithAFieldTypeTheClientDoesNotKnow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"cluster_name": "test-cluster", "version": map[string]interface{}{"number": "3.0.0"}})
		case "/_cat/indices":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{{"index": "docs", "health": "green", "status": "open", "uuid": "u1", "pri": "1", "rep": "0", "docs.count": "1", "store.size": "1024"}})
		case "/docs/_mapping":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"docs": map[string]interface{}{"mappings": map[string]interface{}{"properties": map[string]interface{}{
				"title":     map[string]interface{}{"type": "text", "analyzer": "english"},
				"embedding": map[string]interface{}{"type": "acme_vector", "dimension": 3},
			}}}})
		case "/_data_stream":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data_streams": []interface{}{}})
		case "/_cat/aliases":
			_ = json.NewEncoder(w).Encode([]interface{}{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := pluginsdk.RawConfig{"addresses": []interface{}{server.URL}}
	s := &Source{}
	_, err := s.Validate(cfg)
	require.NoError(t, err)

	result, err := s.Discover(context.Background(), cfg)
	require.NoError(t, err)
	require.Len(t, result.Assets, 1)

	var columns []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(result.Assets[0].Schema["columns"]), &columns))
	assert.Equal(t, []map[string]interface{}{
		{"name": "embedding", "type": "acme_vector"},
		{"name": "title", "type": "text", "analyzer": "english"},
	}, columns)
}
