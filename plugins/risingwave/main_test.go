package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, and Validate must refuse a config without a host or with a malformed tool entry.
func TestBinary(t *testing.T) {
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "risingwave", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.True(t, meta.SupportsQuery)
	assert.True(t, meta.SupportsDataPreview)
	assert.Len(t, meta.Tools, 5)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"user": "root"})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"host": "rw", "user": "root", "tools": map[string]any{"sources": []any{"clicks"}}})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"host": "rw", "user": "root"})
	assert.NoError(t, err)
}
