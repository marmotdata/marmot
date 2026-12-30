package marquez

import (
	"testing"

	"github.com/stretchr/testify/assert"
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
