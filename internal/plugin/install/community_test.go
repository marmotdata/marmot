package install

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/content/memory"
)

// pushBinary stores binary gzipped as a one-platform plugin image and returns the image index digest.
func pushBinary(t *testing.T, store *memory.Store, binary []byte) string {
	t.Helper()
	ctx := context.Background()
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, err := w.Write(binary)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	layer := content.NewDescriptorFromBytes(LayerMediaType, gz.Bytes())
	require.NoError(t, store.Push(ctx, layer, bytes.NewReader(gz.Bytes())))
	manifest, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, ArtifactType, oras.PackManifestOptions{Layers: []ocispec.Descriptor{layer}})
	require.NoError(t, err)
	manifest.Platform = &ocispec.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH}
	index := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{manifest}}
	index.SchemaVersion = 2
	data, err := json.Marshal(index)
	require.NoError(t, err)
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, data)
	require.NoError(t, store.Push(ctx, desc, bytes.NewReader(data)))
	require.NoError(t, store.Tag(ctx, desc, desc.Digest.String()))
	return desc.Digest.String()
}

func TestPullVerifiedBinary(t *testing.T) {
	store := memory.New()
	binary := bytes.Repeat([]byte("plugin"), 1000)
	digest := pushBinary(t, store, binary)
	dest := filepath.Join(t.TempDir(), "marmot-plugin-x")

	sum, err := PullVerifiedBinary(context.Background(), store, digest, dest, VerifiedPull{})
	require.NoError(t, err)
	want := sha256.Sum256(binary)
	assert.Equal(t, want[:], sum)
	written, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, binary, written)

	t.Run("a binary that inflates past the limit is refused", func(t *testing.T) {
		bomb := pushBinary(t, store, make([]byte, 1<<20))
		_, err := PullVerifiedBinary(context.Background(), store, bomb, filepath.Join(t.TempDir(), "b"), VerifiedPull{MaxBytes: 64 << 10, Setting: "the setting"})
		require.ErrorIs(t, err, ErrTooLarge)
		assert.ErrorContains(t, err, "is more than 65536 bytes, above the setting")
	})
	t.Run("the binary is written again from the kept download", func(t *testing.T) {
		require.NoError(t, os.WriteFile(dest, []byte("changed"), 0o755))
		_, err := PullVerifiedBinary(context.Background(), store, digest, dest, VerifiedPull{})
		require.NoError(t, err)
		written, err := os.ReadFile(dest)
		require.NoError(t, err)
		assert.Equal(t, binary, written)
	})
}

// hugeIndex is a registry that says an image's index is far larger than any index, and counts what is fetched from it.
type hugeIndex struct {
	oras.ReadOnlyTarget
	fetched int
}

func (h *hugeIndex) Resolve(context.Context, string) (ocispec.Descriptor, error) {
	return ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex, Digest: digest.Digest("sha256:" + strings.Repeat("a", 64)), Size: 1 << 40}, nil
}

func (h *hugeIndex) Fetch(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
	h.fetched++
	return nil, errors.New("fetched")
}

func TestPullVerifiedBinaryRefusesAnOversizedIndexBeforeReadingIt(t *testing.T) {
	target := &hugeIndex{ReadOnlyTarget: memory.New()}
	_, err := PullVerifiedBinary(context.Background(), target, "ghcr.io/kelp-data/warehouse:v1.0.0", filepath.Join(t.TempDir(), "b"), VerifiedPull{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "plugin index is 1099511627776 bytes")
	assert.Zero(t, target.fetched)
}
