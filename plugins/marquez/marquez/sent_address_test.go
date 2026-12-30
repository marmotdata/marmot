package marquez

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJobIsSentWithoutSecrets(t *testing.T) {
	location := "https://u:p4ss@h.example.com:8443/x?t=p4ss"
	asset := jobAsset(job{Name: "orders", Namespace: "shop", Location: &location, Facets: map[string]any{
		"sourceCodeLocation": map[string]any{"url": "https://u:p4ss@h.example.com:8443/x?t=p4ss", "repoUrl": "https://u:p4ss@h.example.com:8443/x?t=p4ss"},
	}}, false, "")
	for _, key := range []string{"location", "source_code_url", "source_code_repo_url"} {
		assert.Equal(t, "https://h.example.com:8443/x", asset.Metadata[key], key)
	}
	for _, link := range asset.ExternalLinks {
		assert.NotContains(t, link.URL, "p4ss")
	}
}

func TestNamespacesAreSentWithoutSecrets(t *testing.T) {
	result := marquezWith(t, "postgres://u:p4ss@db:5432", "https://h/x?page=1&token=p4ss")
	require.Len(t, result.Assets, 4)
	sent, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(sent), "p4ss")
	assert.Contains(t, string(sent), "postgres://db:5432")
}
