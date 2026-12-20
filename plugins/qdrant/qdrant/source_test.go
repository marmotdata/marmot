package qdrant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := []struct {
		name    string
		config  pluginsdk.RawConfig
		wantErr string
	}{
		{"missing url", pluginsdk.RawConfig{}, "url is required"},
		{"not http", pluginsdk.RawConfig{"url": "ftp://qdrant.example.com"}, "http or https"},
		{"no host", pluginsdk.RawConfig{"url": "https://"}, "http or https"},
		{"credentials in url", pluginsdk.RawConfig{"url": "https://key@qdrant.example.com"}, "credentials"},
		{"bad tools collection", pluginsdk.RawConfig{"url": "https://qdrant.example.com", "tools": map[string]any{"collections": []any{"a/b"}}}, "tools.collections"},
		{"bad tools alias", pluginsdk.RawConfig{"url": "https://qdrant.example.com", "tools": map[string]any{"aliases": []any{"a b"}}}, "tools.aliases"},
		{"valid", pluginsdk.RawConfig{"url": "https://qdrant.example.com:6333/", "api_key": "k"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Validate(tc.config)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// R-PLUGIN-3: include_aliases and include_snapshots default to true only when absent.
func TestBoolDefaults(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"url": "http://localhost:6333"})
	require.NoError(t, err)
	assert.True(t, c.IncludeAliases)
	assert.True(t, c.IncludeSnapshots)
	assert.Equal(t, "http://localhost:6333", c.URL)

	c, err = loadConfig(pluginsdk.RawConfig{"url": "http://localhost:6333", "include_aliases": false, "include_snapshots": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeAliases)
	assert.False(t, c.IncludeSnapshots)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.apiKey = "secret"
	f.aliases["reviews_current"] = "reviews"
	result, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"api_key": "secret", "zone": "prod"}))
	require.NoError(t, err)

	assert.Equal(t, []string{
		"mrn://asset/alias/qdrant@prod/products",
		"mrn://asset/alias/qdrant@prod/reviews_current",
		"mrn://asset/collection/qdrant@prod/products_v1",
		"mrn://asset/collection/qdrant@prod/products_v2",
		"mrn://asset/collection/qdrant@prod/reviews",
	}, sortedMRNs(result))
	assets := assetsByMRN(result)

	v1 := assets["mrn://asset/collection/qdrant@prod/products_v1"]
	assert.Equal(t, collectionType, v1.Type)
	assert.Equal(t, []string{provider}, v1.Providers)
	meta, _ := json.Marshal(v1.Metadata)
	assert.JSONEq(t, `{
		"collection_name": "products_v1",
		"vectors": {"text": {"size": 4, "distance": "Cosine", "on_disk": true}, "image": {"size": 3, "distance": "Euclid"}},
		"sparse_vectors": {"keywords": {"modifier": "idf"}},
		"shard_number": 1, "replication_factor": 1, "write_consistency_factor": 1, "on_disk_payload": true,
		"hnsw_config": {"m": 16, "ef_construct": 100, "full_scan_threshold": 10000, "max_indexing_threads": 0, "on_disk": false},
		"optimizer_config": {"deleted_threshold": 0.2, "indexing_threshold": 10000},
		"quantization_config": {"scalar": {"type": "int8", "quantile": 0.99, "always_ram": true}},
		"aliases": ["products"],
		"created_at": "2026-12-20T15:39:03.343Z"
	}`, string(meta))
	assert.JSONEq(t, `[
		{"column_name": "category", "data_type": "keyword", "is_nullable": true},
		{"column_name": "tenant", "data_type": "keyword", "is_nullable": true, "index_params": {"is_tenant": true}}
	]`, v1.Schema["columns"])

	reviews := assets["mrn://asset/collection/qdrant@prod/reviews"]
	assert.Equal(t, map[string]any{defaultVectorName: map[string]any{"size": float64(8), "distance": "Dot"}}, reviews.Metadata["vectors"])
	assert.Equal(t, []string{"reviews-1.snapshot", "reviews-2.snapshot"}, reviews.Metadata["snapshots"])
	assert.NotContains(t, reviews.Metadata, "quantization_config")
	assert.NotContains(t, reviews.Metadata, "sparse_vectors")

	v2 := assets["mrn://asset/collection/qdrant@prod/products_v2"]
	assert.NotContains(t, v2.Metadata, "aliases")
	assert.NotContains(t, v2.Schema, "columns")
	for _, a := range result.Assets {
		for _, drifting := range []string{"points_count", "segments_count", "status", "optimizer_status", "indexed_vectors_count"} {
			assert.NotContains(t, a.Metadata, drifting, *a.MRN)
		}
	}

	alias := assets["mrn://asset/alias/qdrant@prod/products"]
	assert.Equal(t, aliasType, alias.Type)
	assert.Equal(t, map[string]any{"alias_name": "products", "collection_name": "products_v1"}, alias.Metadata)
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/alias/qdrant@prod/products", Target: "mrn://asset/collection/qdrant@prod/products_v1", Type: "REFERENCES"},
		{Source: "mrn://asset/alias/qdrant@prod/reviews_current", Target: "mrn://asset/collection/qdrant@prod/reviews", Type: "REFERENCES"},
	}, result.Lineage)

	assert.Contains(t, result.Statistics, pluginsdk.Statistic{AssetMRN: "mrn://asset/collection/qdrant@prod/reviews", MetricName: pointsMetric, Value: 3})
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	first, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	second, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	assert.JSONEq(t, string(a), string(b))
}

func TestDiscoverFilters(t *testing.T) {
	f := newFake(t)
	result, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{
		"collections": []any{"products_v2", "reviews"}, "include_snapshots": false,
	}))
	require.NoError(t, err)
	// The products alias points at products_v1, which is left out, so it is left out too.
	assert.Equal(t, []string{"mrn://asset/collection/qdrant/products_v2", "mrn://asset/collection/qdrant/reviews"}, sortedMRNs(result))
	assert.Empty(t, result.Lineage)
	assert.NotContains(t, assetsByMRN(result)["mrn://asset/collection/qdrant/reviews"].Metadata, "snapshots")
	assert.Zero(t, f.served("GET /collections/reviews/snapshots"))
	assert.Zero(t, f.served("GET /collections/products_v1"))

	result, err = (&Source{}).Discover(context.Background(), f.config(map[string]any{"include_aliases": false}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 3)
	assert.Empty(t, result.Lineage)
}

// R-PLUGIN-8: a collection that cannot be read fails the run rather than being sent half empty or skipped.
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, req := range []string{"GET /collections/products_v2", "GET /collections/reviews/snapshots", "GET /aliases", "GET /collections"} {
		t.Run(req, func(t *testing.T) {
			f := newFake(t)
			f.fail[req] = http.StatusInternalServerError
			_, err := (&Source{}).Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "injected")
		})
	}
	t.Run("forbidden", func(t *testing.T) {
		f := newFake(t)
		f.fail["GET /collections/reviews"] = http.StatusForbidden
		_, err := (&Source{}).Discover(context.Background(), f.config(nil))
		require.Error(t, err)
		// A 403 is not retried.
		assert.Equal(t, 1, f.served("GET /collections/reviews"))
	})
}

func TestDiscoverSkipsCollectionDeletedMidRun(t *testing.T) {
	f := newFake(t)
	f.fail["GET /collections/products_v2"] = http.StatusNotFound
	result, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.NotContains(t, sortedMRNs(result), "mrn://asset/collection/qdrant/products_v2")
}

func TestDiscoverSendsAPIKey(t *testing.T) {
	f := newFake(t)
	f.apiKey = "secret"
	_, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"api_key": "wrong"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestFetchSampleData(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	columns, rows, err := s.FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: collectionType, Metadata: map[string]any{"collection_name": "products_v1"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"id", "details", "name", "price"}, columns)
	assert.Equal(t, [][]any{
		{float64(1), nil, "Kettle", 25.0},
		{"5c56c793-69f3-4fbf-87e6-c4bf54c28c26", `{"colour":"white"}`, "Lamp", nil},
	}, rows)
	body, _ := json.Marshal(f.bodies["POST /collections/products_v1/points/scroll"])
	assert.JSONEq(t, `{"limit": 10, "with_payload": true, "with_vector": false}`, string(body))

	// An alias previews the collection it points at.
	_, rows, err = s.FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: aliasType, Metadata: map[string]any{"alias_name": "products"}})
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	assert.Equal(t, 1, f.served("POST /collections/products/points/scroll"))

	_, _, err = s.FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Table"})
	require.Error(t, err)
}
