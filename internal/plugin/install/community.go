package install

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
)

// DefaultMaxBinaryBytes is how large a community plugin binary may be unless the operator sets plugins.community.limits.max_binary_bytes: well above any plugin seen, cgo engines included, and far below what would fill a disk.
const DefaultMaxBinaryBytes int64 = 1 << 30

// maxManifestBytes caps the platform manifest read on the way to a binary; a real one is under a kilobyte.
const maxManifestBytes = 1 << 20

// maxIndexBytes caps the image index read on the way to a platform's manifest, as the review of a community plugin caps it.
const maxIndexBytes = 4 << 20

var (
	// ErrTooLarge is returned, wrapped, for a plugin binary above the size limit.
	ErrTooLarge = errors.New("plugin binary is larger than allowed")
	// ErrCacheMismatch is returned, wrapped, when a download kept in the cache no longer matches the digest its signed image names.
	ErrCacheMismatch = errors.New("cached plugin download does not match its signed image")
)

// VerifiedPull is how PullVerifiedBinary fetches a binary.
type VerifiedPull struct {
	// MaxBytes caps the binary, compressed and as written; zero takes DefaultMaxBinaryBytes.
	MaxBytes int64
	// Setting names the setting that raises MaxBytes, for the error.
	Setting string
}

// PullVerifiedBinary writes the binary for this platform of the image digest names in target to dest and returns its sha256. Every step hangs off digest: the platform manifest is fetched by the digest the index names and the layer by the digest that manifest names, so the sum returned is that of exactly the bytes the signed index stands for, and the caller pins every later run to it. The layer as downloaded is kept beside dest and checked against its digest each time, so a cache someone changed is refused rather than trusted; dest is written again from it every time.
func PullVerifiedBinary(ctx context.Context, target oras.ReadOnlyTarget, ref, dest string, opts VerifiedPull) ([]byte, error) {
	limit := opts.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxBinaryBytes
	}
	tooLarge := func(what string) error {
		setting := opts.Setting
		if setting == "" {
			setting = "the size limit"
		}
		return fmt.Errorf("%w: the binary for %s/%s %s, above %s (%d bytes); an operator can raise %s", ErrTooLarge, runtime.GOOS, runtime.GOARCH, what, setting, limit, setting)
	}

	desc, err := target.Resolve(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", ref, err)
	}
	manifestDesc, err := resolvePlatform(ctx, target, desc)
	if err != nil {
		return nil, err
	}
	if manifestDesc.Size > maxManifestBytes {
		return nil, fmt.Errorf("the plugin manifest for %s/%s is %d bytes, more than a plugin's needs", runtime.GOOS, runtime.GOARCH, manifestDesc.Size)
	}
	manifestData, err := content.FetchAll(ctx, target, manifestDesc)
	if err != nil {
		return nil, fmt.Errorf("fetching plugin manifest: %w", err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, fmt.Errorf("parsing plugin manifest: %w", err)
	}
	layer, err := pickBinaryLayer(manifest)
	if err != nil {
		return nil, err
	}
	if layer.Size > limit {
		return nil, tooLarge(fmt.Sprintf("is %d bytes compressed", layer.Size))
	}
	if err := layer.Digest.Validate(); err != nil || layer.Digest.Algorithm() != digest.SHA256 {
		return nil, fmt.Errorf("the plugin layer's digest %q is not a sha256 digest", layer.Digest)
	}

	blobPath := filepath.Join(filepath.Dir(dest), "layer-"+layer.Digest.Encoded())
	blob, err := cachedBlob(blobPath, layer)
	if err != nil {
		return nil, err
	}
	if blob == nil {
		if blob, err = content.FetchAll(ctx, target, layer); err != nil {
			return nil, fmt.Errorf("fetching plugin binary: %w", err)
		}
		if err := writeFile(blobPath, blob, 0o644); err != nil {
			return nil, err
		}
	}

	var binary io.Reader = bytes.NewReader(blob)
	if strings.HasSuffix(layer.MediaType, "+gzip") {
		gz, err := gzip.NewReader(bytes.NewReader(blob))
		if err != nil {
			return nil, fmt.Errorf("decompressing plugin binary: %w", err)
		}
		defer gz.Close()
		binary = gz
	}
	data, err := io.ReadAll(io.LimitReader(binary, limit+1))
	if err != nil {
		return nil, fmt.Errorf("decompressing plugin binary: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, tooLarge(fmt.Sprintf("is more than %d bytes", limit))
	}
	if err := writeAtomic(dest, data); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}

// cachedBlob returns the layer kept at path when there is one, or nil, refusing one whose bytes are not those its digest names.
func cachedBlob(path string, layer ocispec.Descriptor) ([]byte, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: a path in Marmot's own plugin cache, named by a validated digest
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the cached plugin download: %w", err)
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != layer.Size || hex.EncodeToString(sum[:]) != layer.Digest.Encoded() {
		return nil, fmt.Errorf("%w: %s is not the %s its signed image names, so it was not used. Something changed it after it was downloaded; delete it and Marmot downloads it again", ErrCacheMismatch, path, layer.Digest)
	}
	return data, nil
}

// writeFile writes data to path through a temporary file and a rename, so a reader never sees part of it.
func writeFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating plugin cache directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".marmot-plugin-*")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing plugin download: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing plugin download: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing plugin download: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("moving plugin download into cache: %w", err)
	}
	return nil
}
