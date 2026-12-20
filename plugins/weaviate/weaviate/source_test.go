package weaviate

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
	tests := []struct {
		name    string
		raw     pluginsdk.RawConfig
		wantErr string
	}{
		{"anonymous", pluginsdk.RawConfig{"url": "http://localhost:8080"}, ""},
		{"api key", pluginsdk.RawConfig{"url": "https://x.weaviate.cloud", "api_key": "k"}, ""},
		{"oidc", pluginsdk.RawConfig{"url": "https://x", "oidc_client_id": "c", "oidc_client_secret": "s"}, ""},
		{"no url", pluginsdk.RawConfig{}, "url is required"},
		{"bad scheme", pluginsdk.RawConfig{"url": "grpc://x"}, "http or https"},
		{"credentials in url", pluginsdk.RawConfig{"url": "http://u:p@x"}, "must not hold credentials"},
		{"both", pluginsdk.RawConfig{"url": "http://x", "api_key": "k", "oidc_client_id": "c", "oidc_client_secret": "s"}, "not both"},
		{"oidc without secret", pluginsdk.RawConfig{"url": "http://x", "oidc_client_id": "c"}, "oidc_client_secret"},
		{"oidc without id", pluginsdk.RawConfig{"url": "http://x", "oidc_scopes": []any{"a"}}, "oidc_client_id"},
		{"max tenants", pluginsdk.RawConfig{"url": "http://x", "max_tenants": 20000}, "max_tenants"},
		{"bad tools collection", pluginsdk.RawConfig{"url": "http://x", "tools": map[string]any{"collections": []any{"a/b"}}}, "tools.collections"},
		{"bad backend", pluginsdk.RawConfig{"url": "http://x", "tools": map[string]any{"backup_backend": "S3/x"}}, "tools.backup_backend"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := (&Source{}).Validate(tt.raw)
			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
		})
	}
}

func TestDefaults(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"url": "http://x"})
	require.NoError(t, err)
	assert.True(t, c.IncludeAliases)
	assert.True(t, c.IncludeTenants)
	assert.Equal(t, defaultMaxTenants, c.MaxTenants)

	c, err = loadConfig(pluginsdk.RawConfig{"url": "http://x", "include_aliases": false, "include_tenants": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeAliases)
	assert.False(t, c.IncludeTenants)
}

func TestNewClientBaseURL(t *testing.T) {
	for _, in := range []string{"http://h:8080", "http://h:8080/", "http://h:8080/v1", "http://h:8080/v1/"} {
		assert.Equal(t, "http://h:8080/v1", newClient(&http.Client{}, in, auth{}).baseURL, in)
	}
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.seed()
	res, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"zone": "prod", "tags": []any{"vector"}}))
	require.NoError(t, err)

	assets := byMRN(res)
	require.Len(t, assets, 4)
	author := assets["mrn://asset/collection/weaviate@prod/author"]
	article := assets["mrn://asset/collection/weaviate@prod/article"]
	ticket := assets["mrn://asset/collection/weaviate@prod/ticket"]
	writers := assets["mrn://asset/alias/weaviate@prod/writers"]

	assert.Equal(t, "Collection", author.Type)
	assert.Equal(t, []string{"Weaviate"}, author.Providers)
	assert.Equal(t, "People who write articles", *author.Description)
	assert.Equal(t, []string{"vector"}, []string(author.Tags))
	assert.Nil(t, article.Description)
	assert.Equal(t, map[string]any{
		"collection_name": "Author",
		"vectorizer":      "text2vec-openai",
		"vector_index": map[string]any{
			"index_type": "hnsw", "distance": "cosine", "quantization": "pq",
			"max_connections": int64(32), "ef_construction": int64(128), "ef": int64(-1),
		},
		// baseURL can hold a credential, so only the model settings are kept.
		"modules":            map[string]any{"text2vec-openai": map[string]any{"model": "text-embedding-3-small", "vectorizeClassName": false}},
		"multi_tenancy":      false,
		"shard_count":        2,
		"sharding_key":       "_id",
		"sharding_strategy":  "hash",
		"replication_factor": 3,
		"async_replication":  true,
		"deletion_strategy":  "TimeBasedResolution",
		"aliases":            []string{"Writers"},
	}, author.Metadata)

	assert.Equal(t, map[string]any{
		"title_vec": map[string]any{"index_type": "hnsw", "distance": "dot", "quantization": "none", "max_connections": int64(16), "ef_construction": int64(64), "ef": int64(-1), "vectorizer": "none"},
		"body_vec": map[string]any{"index_type": "flat", "distance": "cosine", "quantization": "bq", "vectorizer": "text2vec-cohere",
			"vectorizer_settings": map[string]any{"model": "embed-v4", "properties": []any{"body"}}},
	}, article.Metadata["named_vectors"])
	assert.NotContains(t, article.Metadata, "vectorizer")
	assert.NotContains(t, article.Metadata, "vector_index")
	assert.Equal(t, []string{"Author"}, article.Metadata["references"])

	assert.Equal(t, true, ticket.Metadata["multi_tenancy"])
	assert.Equal(t, false, ticket.Metadata["auto_tenant_activation"])
	assert.Equal(t, []string{"acme", "globex"}, ticket.Metadata["tenants"])
	assert.Equal(t, map[string]any{"acme": "HOT", "globex": "COLD"}, ticket.Metadata["tenant_activity"])
	assert.NotContains(t, ticket.Metadata, "shard_count")

	assert.Equal(t, "Alias", writers.Type)
	assert.Equal(t, map[string]any{"alias_name": "Writers", "collection_name": "Author"}, writers.Metadata)

	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(article.Schema["columns"]), &cols))
	names := []string{}
	for _, c := range cols {
		names = append(names, c["column_name"].(string))
	}
	assert.Equal(t, []string{"title", "published", "featured", "writtenBy", "meta", "meta.source"}, names)
	assert.Equal(t, map[string]any{
		"column_name": "writtenBy", "data_type": "cross-reference", "is_nullable": true, "description": "Author of the article",
		"index_filterable": true, "index_searchable": false, "index_range_filters": false, "references": []any{"Author"},
	}, cols[3])
	assert.Equal(t, "field", cols[0]["tokenization"])

	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/collection/weaviate@prod/author", Target: "mrn://asset/collection/weaviate@prod/article", Type: "DEPENDS_ON"},
		{Source: "mrn://asset/alias/weaviate@prod/writers", Target: "mrn://asset/collection/weaviate@prod/author", Type: "REFERENCES"},
	}, res.Lineage)

	// A second run over the same instance sends the same result.
	again, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"zone": "prod", "tags": []any{"vector"}}))
	require.NoError(t, err)
	assert.Equal(t, res, again)
}

func TestDiscoverTenantOptions(t *testing.T) {
	f := newFake(t)
	f.seed()
	f.findClass("Ticket")["multiTenancyConfig"] = map[string]any{"enabled": true, "autoTenantActivation": true}
	res, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"max_tenants": 1}))
	require.NoError(t, err)
	ticket := byMRN(res)["mrn://asset/collection/weaviate/ticket"]
	assert.Equal(t, []string{"acme"}, ticket.Metadata["tenants"])
	// Reads activate tenants on this collection, so their status would drift.
	assert.NotContains(t, ticket.Metadata, "tenant_activity")

	res, err = (&Source{}).Discover(context.Background(), f.config(map[string]any{"include_tenants": false, "include_aliases": false}))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 3)
	assert.NotContains(t, byMRN(res)["mrn://asset/collection/weaviate/ticket"].Metadata, "tenants")
	assert.NotContains(t, byMRN(res)["mrn://asset/collection/weaviate/author"].Metadata, "aliases")
}

func TestDiscoverWithoutAliasesAPI(t *testing.T) {
	f := newFake(t)
	f.seed()
	f.noAlias = true
	res, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 3)
}

// A failed tenant read fails the run rather than sending the collection with its tenants empty (R-PLUGIN-8).
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	f := newFake(t)
	f.seed()
	f.fail["/schema/Ticket/tenants"] = http.StatusForbidden
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tenants of Weaviate collection Ticket")

	f2 := newFake(t)
	f2.fail["/aliases"] = http.StatusInternalServerError
	_, err = (&Source{}).Discover(context.Background(), f2.config(nil))
	require.Error(t, err)
}

func TestAPIKeyIsSent(t *testing.T) {
	f := newFake(t)
	f.seed()
	f.apiKey = "secret-key"
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret-key")
	_, err = (&Source{}).Discover(context.Background(), f.config(map[string]any{"api_key": "secret-key"}))
	require.NoError(t, err)
}

func TestFetchSampleData(t *testing.T) {
	f := newFake(t)
	f.seed()
	s := &Source{}
	cols, rows, err := s.FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Collection", Metadata: map[string]any{"collection_name": "Article"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"_id", "title", "published", "featured", "writtenBy", "meta"}, cols)
	assert.Equal(t, [][]any{{"a-1", "Hello", nil, nil, []any{"weaviate://localhost/Author/x"}, nil}}, rows)

	// A multi-tenant collection is read tenant by tenant, skipping cold ones.
	cols, rows, err = s.FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Collection", Metadata: map[string]any{"collection_name": "Ticket"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"_id", "_tenant", "subject"}, cols)
	assert.Equal(t, [][]any{{"t-1", "acme", "Broken"}}, rows)
	for _, r := range f.requests {
		assert.NotContains(t, r, "globex")
	}

	_, _, err = s.FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Alias"})
	assert.ErrorIs(t, err, errNotCollection)
}
