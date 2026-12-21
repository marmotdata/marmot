package install

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFakeBinary(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755))
}

func testManifest(plugins map[string]ManifestPlugin) *Manifest {
	return &Manifest{Registry: "ghcr.io/example/plugins", Plugins: plugins}
}

func TestPinnedPathsReturnsCachedPinnedBinary(t *testing.T) {
	opts := Options{CacheDir: t.TempDir()}
	manifest := testManifest(map[string]ManifestPlugin{"gcs": {Version: "1.2.0"}})

	pinned := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0")
	writeFakeBinary(t, pinned)

	assert.Equal(t, []string{pinned}, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

func TestPinnedPathsSkipsUncachedPlugins(t *testing.T) {
	opts := Options{CacheDir: t.TempDir()}
	manifest := testManifest(map[string]ManifestPlugin{
		"gcs": {Version: "1.2.0"},
		"s3":  {Version: "2.0.0"},
	})

	pinned := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0")
	writeFakeBinary(t, pinned)

	assert.Equal(t, []string{pinned}, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

func TestPinnedPathsIgnoresOtherCachedVersions(t *testing.T) {
	opts := Options{CacheDir: t.TempDir()}
	manifest := testManifest(map[string]ManifestPlugin{"gcs": {Version: "1.2.0"}})

	// A lexically earlier version left behind by another binary sharing
	// the cache must not be picked up.
	writeFakeBinary(t, CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.10.0"))
	pinned := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0")
	writeFakeBinary(t, pinned)

	assert.Equal(t, []string{pinned}, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

func TestPinnedPathsUsesRegistryOverride(t *testing.T) {
	opts := Options{CacheDir: t.TempDir(), Registry: "mirror.internal/plugins"}
	manifest := testManifest(map[string]ManifestPlugin{"gcs": {Version: "1.2.0"}})

	// Only the binary cached under the manifest's default registry
	// exists; with an override in effect it must not be loaded.
	writeFakeBinary(t, CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0"))

	assert.Empty(t, pinnedPaths(opts, manifest, manifestNames(manifest)))

	pinned := CachedPath(opts.CacheDir, opts.Registry, "gcs", "1.2.0")
	writeFakeBinary(t, pinned)

	assert.Equal(t, []string{pinned}, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

func TestPinnedPathsSkipsNonExecutableFile(t *testing.T) {
	opts := Options{CacheDir: t.TempDir()}
	manifest := testManifest(map[string]ManifestPlugin{"gcs": {Version: "1.2.0"}})

	pinned := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0")
	require.NoError(t, os.MkdirAll(filepath.Dir(pinned), 0o755))
	require.NoError(t, os.WriteFile(pinned, []byte("not executable"), 0o644))

	assert.Empty(t, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

func TestLoadLocalPluginsMissingDirIsNotAnError(t *testing.T) {
	require.NoError(t, loadLocalPlugins(filepath.Join(t.TempDir(), "does-not-exist")))
}

func TestPinnedPathsSortsByPluginName(t *testing.T) {
	opts := Options{CacheDir: t.TempDir()}
	manifest := testManifest(map[string]ManifestPlugin{
		"s3":  {Version: "2.0.0"},
		"gcs": {Version: "1.2.0"},
	})

	gcs := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0")
	s3 := CachedPath(opts.CacheDir, manifest.Registry, "s3", "2.0.0")
	writeFakeBinary(t, gcs)
	writeFakeBinary(t, s3)

	assert.Equal(t, []string{gcs, s3}, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

type staticPins map[string]ManifestPlugin

func (p staticPins) Pin(name string) (ManifestPlugin, bool) {
	pin, ok := p[name]
	return pin, ok
}

func TestPinnedPathsPrefersOverride(t *testing.T) {
	opts := Options{CacheDir: t.TempDir(), Pins: staticPins{"gcs": {Version: "1.3.0"}}}
	manifest := testManifest(map[string]ManifestPlugin{"gcs": {Version: "1.2.0"}})

	writeFakeBinary(t, CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0"))
	override := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.3.0")
	writeFakeBinary(t, override)

	assert.Equal(t, []string{override}, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

func TestPinnedPathsFallsBackToReleasePinWhenOverrideMissing(t *testing.T) {
	opts := Options{CacheDir: t.TempDir(), Pins: staticPins{"gcs": {Version: "1.3.0"}}}
	manifest := testManifest(map[string]ManifestPlugin{"gcs": {Version: "1.2.0"}})

	release := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0")
	writeFakeBinary(t, release)

	assert.Equal(t, []string{release}, pinnedPaths(opts, manifest, manifestNames(manifest)))
}

func manifestNames(m *Manifest) []string {
	names := make([]string, 0, len(m.Plugins))
	for name := range m.Plugins {
		names = append(names, name)
	}
	return names
}

func TestPinnedPathsLoadsOnlyNamedPlugins(t *testing.T) {
	opts := Options{CacheDir: t.TempDir()}
	manifest := testManifest(map[string]ManifestPlugin{
		"gcs": {Version: "1.2.0"},
		"s3":  {Version: "2.0.0"},
	})
	gcs := CachedPath(opts.CacheDir, manifest.Registry, "gcs", "1.2.0")
	writeFakeBinary(t, gcs)
	writeFakeBinary(t, CachedPath(opts.CacheDir, manifest.Registry, "s3", "2.0.0"))

	assert.Equal(t, []string{gcs}, pinnedPaths(opts, manifest, []string{"gcs", "not-pinned"}))
	assert.Empty(t, pinnedPaths(opts, manifest, nil))
}
