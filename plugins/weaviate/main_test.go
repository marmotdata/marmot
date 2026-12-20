package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests and the sign-in methods, and Validate must refuse a config without a URL.
func TestBinary(t *testing.T) {
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "weaviate", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.True(t, meta.SupportsDataPreview)
	assert.False(t, meta.SupportsQuery)
	assert.Len(t, meta.Tools, 8)
	assert.Len(t, meta.SignIn, 3)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"api_key": "key"})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"url": "http://localhost:8080", "api_key": "key"})
	assert.NoError(t, err)
}
