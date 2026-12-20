package main

import (
	"context"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the metadata and the terms of a discovery survive the
// gRPC boundary and the SDK's own checks.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "glossaryfile", meta.ID)
	assert.False(t, meta.SupportsTools)

	dir, err := filepath.Abs(filepath.Join("glossaryfile", "testdata", "glossaries"))
	require.NoError(t, err)
	result, err := bin.Discover(ctx, pluginsdk.RawConfig{"path": dir})
	require.NoError(t, err)
	assert.Empty(t, result.Assets)
	require.Len(t, result.GlossaryTerms, 14)

	var cash pluginsdk.GlossaryTerm
	for _, term := range result.GlossaryTerms {
		if term.Name == "Cash" {
			cash = term
		}
	}
	assert.Equal(t, "Asset", cash.Parent)
	assert.Equal(t, []string{"Cash and equivalents"}, cash.Synonyms)
	assert.Equal(t, []any{"Liability"}, cash.Metadata["related_terms"])

	_, err = bin.Discover(ctx, pluginsdk.RawConfig{"path": filepath.Join(dir, "missing")})
	assert.Error(t, err)
}
