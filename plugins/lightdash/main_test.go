package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, and Validate must refuse a config without a token, with a plain http address off this machine or with an unknown write tool.
func TestBinary(t *testing.T) {
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "lightdash", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 6)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"base_url": "https://app.lightdash.cloud"})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"base_url": "http://lightdash.example.com", "api_token": "t"})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"base_url": "https://app.lightdash.cloud", "api_token": "t", "tools": map[string]any{"allowed_writes": []any{"drop"}}})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"base_url": "https://app.lightdash.cloud", "api_token": "t", "tools": map[string]any{"allowed_writes": []any{"move_chart"}}})
	assert.NoError(t, err)
}
