//go:build unix

package plugin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortTemp points the temp folder at an empty one, which t.TempDir would make too deep for a socket on some systems.
func shortTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "t")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMPDIR", dir)
	return dir
}

func TestASocketFolderIsPrivateAndGoesWithItsProcess(t *testing.T) {
	temp := shortTemp(t)
	mine, err := NewSocketDir()
	require.NoError(t, err)
	info, err := os.Stat(mine.Path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	require.NoError(t, os.WriteFile(filepath.Join(mine.Path, "plugin1"), nil, 0o600))

	// What a process that was killed leaves: a folder nobody holds.
	left := filepath.Join(temp, socketDirPrefix+"123")
	require.NoError(t, os.Mkdir(left, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(left, "plugin2"), nil, 0o600))
	// And what is not ours to remove.
	kept := []string{filepath.Join(temp, socketDirPrefix+"123-mine"), filepath.Join(temp, "plugin-dir1"), filepath.Join(temp, socketDirPrefix+"456")}
	for _, path := range kept {
		require.NoError(t, os.Mkdir(path, 0o700))
	}
	require.NoError(t, os.Chmod(kept[2], 0o755)) //nolint:gosec // G302: open to others, so not one Marmot made
	target := filepath.Join(temp, "elsewhere")
	require.NoError(t, os.Mkdir(target, 0o700))
	link := filepath.Join(temp, socketDirPrefix+"789")
	require.NoError(t, os.Symlink(target, link))

	other, err := NewSocketDir()
	require.NoError(t, err)
	assert.NoDirExists(t, left)
	assert.FileExists(t, filepath.Join(mine.Path, "plugin1"), "another Marmot has it")
	for _, path := range append(kept, target) {
		assert.DirExists(t, path)
	}
	_, err = os.Lstat(link)
	require.NoError(t, err)
	other.Remove()
	assert.NoDirExists(t, other.Path)
	mine.Remove()
	assert.NoDirExists(t, mine.Path)
}

func TestATempFolderTooDeepForSocketsIsNamed(t *testing.T) {
	deep := filepath.Join(shortTemp(t), strings.Repeat("d", maxSocketPath))
	require.NoError(t, os.Mkdir(deep, 0o700))
	t.Setenv("TMPDIR", deep)
	_, err := NewSocketDir()
	require.ErrorContains(t, err, "set TMPDIR to a shorter one")
	left, err := os.ReadDir(deep)
	require.NoError(t, err)
	assert.Empty(t, left)
}

func TestPluginsAreGivenTheFolderWhileItIsThere(t *testing.T) {
	shortTemp(t)
	t.Cleanup(func() { socketDir.Store(nil) })
	d, err := NewSocketDir()
	require.NoError(t, err)
	UseSocketDir(d)
	assert.Contains(t, environment(), SocketDirEnv+"="+d.Path)
	d.Remove()
	assert.False(t, slices.ContainsFunc(environment(), func(v string) bool { return strings.HasPrefix(v, SocketDirEnv+"=") }))
}
