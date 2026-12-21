package install

import (
	"context"
	"encoding/json"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2/content/memory"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The gallery lists every pinned plugin before it is installed, so each pin carries the summary tools/plugin-pin writes.
func TestEveryPinHasASummary(t *testing.T) {
	m, err := CoreManifest()
	require.NoError(t, err)
	for name, pin := range m.Plugins {
		if assert.NotNil(t, pin.Summary, "%s has no summary: run go run ./tools/plugin-pin %s", name, name) {
			assert.NotEmpty(t, pin.Summary.Name, name)
			assert.NotEmpty(t, pin.Summary.Category, name)
		}
	}
}

func TestSummariseReadsCatalogsAndLineage(t *testing.T) {
	s := Summarise(pluginsdk.Meta{
		Name:          "PostgreSQL",
		Category:      "database",
		Features:      []string{"Lineage", "Query"},
		SupportsQuery: true,
		AssetSchemas:  []pluginsdk.AssetSchema{{DisplayName: "Table"}, {DisplayName: "table"}, {DisplayName: " "}, {DisplayName: "View"}},
	})
	assert.Equal(t, []string{"Table", "View"}, s.Catalogs)
	assert.True(t, s.ProducesLineage)
	assert.True(t, s.SupportsQuery)
}

func pushReferrer(t *testing.T, store *memory.Store, subject ocispec.Descriptor, meta pluginsdk.Meta) {
	t.Helper()
	body, err := json.Marshal(meta)
	require.NoError(t, err)
	layer := push(t, store, MetadataMediaType, body)
	config := push(t, store, ocispec.MediaTypeEmptyJSON, []byte("{}"))
	manifest, err := json.Marshal(ocispec.Manifest{
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: InfoArtifactType,
		Config:       config,
		Layers:       []ocispec.Descriptor{layer},
		Subject:      &subject,
	})
	require.NoError(t, err)
	push(t, store, ocispec.MediaTypeImageManifest, manifest)
}

// A plugin released after this Marmot gets its gallery entry from the metadata its release attached, found by the digest the signed index gives.
func TestSummaryFromInfoReferrer(t *testing.T) {
	store := memory.New()
	index := pushIndex(t, store, "1.0.0", pushPluginArtifact(t, store, "linux", "amd64", []byte("bin")))
	require.NoError(t, store.Tag(context.Background(), index, index.Digest.String()))
	pushReferrer(t, store, index, pluginsdk.Meta{ID: "newdb", Name: "New DB", Category: "database"})

	s, err := summaryFrom(context.Background(), store, "newdb", index.Digest.String())
	require.NoError(t, err)
	assert.Equal(t, "New DB", s.Name)
	assert.Equal(t, "database", s.Category)
}

// Metadata naming another plugin is never shown for this one.
func TestSummaryFromInfoReferrerChecksTheID(t *testing.T) {
	store := memory.New()
	index := pushIndex(t, store, "1.0.0", pushPluginArtifact(t, store, "linux", "amd64", []byte("bin")))
	require.NoError(t, store.Tag(context.Background(), index, index.Digest.String()))
	pushReferrer(t, store, index, pluginsdk.Meta{ID: "other", Name: "Other"})

	_, err := summaryFrom(context.Background(), store, "newdb", index.Digest.String())
	require.Error(t, err)
}
