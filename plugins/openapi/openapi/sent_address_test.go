package openapi

import (
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServersAreSentWithoutSecrets(t *testing.T) {
	dir := t.TempDir()
	spec := "openapi: 3.0.0\ninfo:\n  title: shop\n  version: \"1\"\nservers:\n  - url: https://u:p4ss@h.example.com:8443/x?t=p4ss\n  - url: https://{region}.example.com/v1\n  - url: /v1\npaths: {}\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "shop.yaml"), []byte(spec), 0o600))
	result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"spec_path": dir})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://h.example.com:8443/x", "https://{region}.example.com/v1", "/v1"}, result.Assets[0].Metadata["servers"])
}
