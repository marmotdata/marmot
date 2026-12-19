//go:build unix

package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A path the plugin may change but that sits on a read-only mount, such as a Run volume left at readOnly, is refused before the plugin starts with what to change, and only once the pipeline's owner has allowed it.
func TestResolveFilesRefusesChangingAReadOnlyMount(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mount := filepath.Join(base, "data")
	require.NoError(t, os.MkdirAll(mount, 0o755))
	db := filepath.Join(mount, "kelp.duckdb")
	require.NoError(t, os.WriteFile(db, []byte("db"), 0o644))

	readOnly := map[string]bool{mount: true, db: true}
	previous := readOnlyFilesystem
	readOnlyFilesystem = func(p string) bool { return readOnly[p] }
	t.Cleanup(func() { readOnlyFilesystem = previous })

	read := pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path"}}}
	write := pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path", Access: pluginsdk.FileAccessReadWrite}}}
	resolve := func(perms pluginsdk.Permissions, path string, allowed ...string) ([]FileGrant, error) {
		run := NewRun("kelp-warehouse")
		run.AllowedPaths = allowed
		return ResolveFiles(perms, pluginsdk.RawConfig{"path": path}, run, nil)
	}

	t.Run("reading a read-only mount is allowed", func(t *testing.T) {
		grants, err := resolve(read, db, db)
		require.NoError(t, err)
		require.Len(t, grants, 1)
		assert.False(t, grants[0].Write)
	})

	t.Run("an unallowed path asks for approval first", func(t *testing.T) {
		_, err := resolve(write, db)
		var approval *ApprovalError
		require.ErrorAs(t, err, &approval)
		assert.Contains(t, err.Error(), "needs approval to change "+db)
	})

	t.Run("changing a file on a read-only mount is refused", func(t *testing.T) {
		_, err := resolve(write, db, db)
		require.Error(t, err)
		var approval *ApprovalError
		assert.False(t, errors.As(err, &approval), "allowing the path again cannot help: %v", err)
		assert.Contains(t, err.Error(), db+", which the plugin's permissions let it change, but it is on a read-only filesystem")
		assert.Contains(t, err.Error(), "readOnly: false")
	})

	t.Run("creating a file on a read-only mount is refused and creates nothing", func(t *testing.T) {
		fresh := filepath.Join(mount, "new.duckdb")
		_, err := resolve(write, fresh, fresh)
		require.ErrorContains(t, err, "read-only filesystem")
		_, statErr := os.Stat(fresh)
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("changing a file on a writable mount is allowed", func(t *testing.T) {
		readOnly = map[string]bool{}
		grants, err := resolve(write, db, db)
		require.NoError(t, err)
		require.Len(t, grants, 1)
		assert.True(t, grants[0].Write)
	})
}

func TestOnReadOnlyFilesystemSeesAWritableDirectory(t *testing.T) {
	assert.False(t, onReadOnlyFilesystem(t.TempDir()))
}
