package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, and Validate must refuse a config with neither server.
func TestBinary(t *testing.T) {
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "argo", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 14)
	assert.Len(t, meta.Triggers, 2)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"argocd_url": "https://argocd.example.com"})
	assert.Error(t, err, "argocd_url needs a token")
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"workflows_url": "https://argo.example.com"})
	assert.NoError(t, err)
}
