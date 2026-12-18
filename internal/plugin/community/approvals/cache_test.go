//go:build (linux && (amd64 || arm64)) || darwin

package approvals_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// cachedFile returns the one file in dir whose name starts with prefix.
func cachedFile(t *testing.T, dir, prefix string) string {
	t.Helper()
	var found []string
	require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), prefix) {
			found = append(found, path)
		}
		return err
	}))
	require.Len(t, found, 1, "files starting %s in the cache", prefix)
	return found[0]
}

func TestBinaryAboveTheSizeLimitIsRefused(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	e.settings.Limits.MaxBinaryBytes = "64KiB"
	m := e.manager()

	review, err := m.Resolve(context.Background(), img.ref, identity)
	require.NoError(t, err)
	_, err = m.Approve(context.Background(), approvals.ApproveRequest{Ref: img.ref, Identity: identity, Digest: review.Digest, Permissions: review.Permissions}, "admin")
	require.ErrorIs(t, err, install.ErrTooLarge)
	assert.ErrorContains(t, err, "plugins.community.limits.max_binary_bytes (65536 bytes)")
	_, err = e.registry.Get(pluginID)
	assert.Error(t, err, "nothing is registered")

	t.Run("a size that is not one is refused", func(t *testing.T) {
		e.settings.Limits.MaxBinaryBytes = "lots"
		assert.False(t, e.manager().Status().Ready)
	})
}

func TestBinaryChangedOnDiskIsRefusedBeforeTheRun(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	m := e.manager()
	ctx := context.Background()
	approve(t, m, img.ref)
	require.NoError(t, m.EnsureCurrent(ctx, pluginID))

	binary := cachedFile(t, e.cfg.CacheDir, "marmot-plugin-")
	require.NoError(t, os.WriteFile(binary, []byte("#!/bin/sh\necho replaced\n"), 0o755))

	err := m.EnsureCurrent(ctx, pluginID)
	require.ErrorIs(t, err, sandbox.ErrBinaryChanged)
	assert.ErrorContains(t, err, "was not run")
	_, err = e.registry.Get(pluginID)
	assert.Error(t, err, "the changed binary is taken out of the registry")
	events, err := m.Events(ctx, pluginID, 1)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, approvals.ActionRefused, events[0].Action)

	// The next run installs it again from the download, which still matches its signed image.
	require.NoError(t, m.EnsureCurrent(ctx, pluginID))
	written, err := os.ReadFile(binary)
	require.NoError(t, err)
	assert.Equal(t, fixture(t), written)
}

func TestCachedDownloadChangedOnDiskIsRefused(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	ctx := context.Background()
	approve(t, e.manager(), img.ref)

	layer := cachedFile(t, e.cfg.CacheDir, "layer-")
	data, err := os.ReadFile(layer)
	require.NoError(t, err)
	data[len(data)/2] ^= 0xff
	require.NoError(t, os.WriteFile(layer, data, 0o644)) //nolint:gosec // G703: a file the test itself found in its temporary cache

	// Another replica, or this one after a restart, installs the plugin from the cache.
	e.registry = plugin.NewRegistry()
	e.cfg.Registry = e.registry
	err = e.manager().EnsureCurrent(ctx, pluginID)
	require.ErrorIs(t, err, install.ErrCacheMismatch)
	assert.ErrorContains(t, err, "delete it and Marmot downloads it again")
	_, err = e.registry.Get(pluginID)
	assert.Error(t, err)

	require.NoError(t, os.Remove(layer))
	require.NoError(t, e.manager().EnsureCurrent(ctx, pluginID))
}
