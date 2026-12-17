package install

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A community plugin's "<owner>/<name>" is one directory and one file name in the cache, so the binary is named after the whole ID and two IDs never share a path.
func TestCachedPathOfACommunityIDIsOneElement(t *testing.T) {
	cache := t.TempDir()
	got := CachedPath(cache, "ghcr.io/alice", "alice/foo", "v1.0.0")
	want := filepath.Join(cache, "ghcr.io", "alice", "alice@foo", "v1.0.0", runtime.GOOS+"_"+runtime.GOARCH, "marmot-plugin-alice@foo")
	assert.Equal(t, want, got)
	assert.NotEqual(t, CachedPath(cache, "r", "alice/foo-bar", "v1"), CachedPath(cache, "r", "alice-foo/bar", "v1"))
	// A core plugin's path is what it always was.
	assert.Equal(t, filepath.Join(cache, "r", "postgresql", "v1", runtime.GOOS+"_"+runtime.GOARCH, "marmot-plugin-postgresql"), CachedPath(cache, "r", "postgresql", "v1"))
}

// A name that is not a plugin ID is never joined into the path, so it cannot climb out of the cache.
func TestCachedPathNeverJoinsAnInvalidName(t *testing.T) {
	cache := t.TempDir()
	for _, name := range []string{"../../etc", "/etc/passwd", "a/b/c", "alice/../../x", ""} {
		got := CachedPath(cache, "r", name, "v1")
		rel, err := filepath.Rel(cache, got)
		assert.NoError(t, err)
		assert.False(t, strings.HasPrefix(rel, ".."), "%q escaped to %s", name, got)
		assert.NotContains(t, filepath.Base(got), "..", name)
		assert.Contains(t, got, "invalid-", name)
	}
}

// The local plugins directory runs binaries with Marmot's own rights, so a community ID is never looked up there, even when a file of that name exists, and neither is a name that is not an ID.
func TestHasLocalOverrideIgnoresCommunityAndInvalidIDs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(plugin.PluginsDirEnvVar, dir)
	writeFakeBinary(t, filepath.Join(dir, "marmot-plugin-postgresql"))
	writeFakeBinary(t, filepath.Join(dir, "marmot-plugin-alice@foo"))
	writeFakeBinary(t, filepath.Join(dir, "marmot-plugin-alice", "foo"))
	assert.True(t, HasLocalOverride("postgresql"))
	assert.False(t, HasLocalOverride("alice/foo"))
	assert.False(t, HasLocalOverride("alice@foo"))
	assert.False(t, HasLocalOverride("../marmot-plugin-postgresql"))
}
