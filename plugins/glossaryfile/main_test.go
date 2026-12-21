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

	var cash, clv pluginsdk.GlossaryTerm
	for _, term := range result.GlossaryTerms {
		switch term.Name {
		case "Cash":
			cash = term
		case "Customer lifetime value":
			clv = term
		}
	}
	assert.Equal(t, "Asset", cash.Parent)
	assert.Equal(t, []string{"Cash and equivalents"}, cash.Synonyms)
	assert.Equal(t, []string{"Liability"}, cash.RelatedTerms, "related terms cross the wire as links")
	assert.Equal(t, []string{"mrn://asset/table/snowflake/analytics.marts.fct_clv"}, clv.AssetMRNs, "asset links cross the wire")

	_, err = bin.Discover(ctx, pluginsdk.RawConfig{"path": filepath.Join(dir, "missing")})
	assert.Error(t, err)
}
