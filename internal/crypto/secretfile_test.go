package crypto

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureSecretFileMakesItOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "database-password")
	created, err := EnsureSecretFile(path)
	require.NoError(t, err)
	assert.True(t, created)
	made, err := ReadSecretFile(path)
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{64}$`, made)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	created, err = EnsureSecretFile(path)
	require.NoError(t, err)
	assert.False(t, created)
	again, err := ReadSecretFile(path)
	require.NoError(t, err)
	assert.Equal(t, made, again)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left")
}

func TestEnsureSecretFileTogetherMakesOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database-password")
	var made atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			created, err := EnsureSecretFile(path)
			assert.NoError(t, err)
			if created {
				made.Add(1)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, int32(1), made.Load())
}

func TestEnsureSecretFileInAFolderItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "database-password")
	require.NoError(t, os.Chmod(dir, 0o500)) //nolint:gosec // G302: a folder needs its execute bit
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // G302: as above
	_, err := EnsureSecretFile(path)
	require.ErrorContains(t, err, "Marmot's user may write to it")

	require.NoError(t, os.Chmod(dir, 0o700)) //nolint:gosec // G302: as above
	_, err = EnsureSecretFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(dir, 0o500)) //nolint:gosec // G302: as above
	created, err := EnsureSecretFile(path)
	require.NoError(t, err, "a file already made needs no writing")
	assert.False(t, created)
}

func TestEnsureSecretFileLeavesAnEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database-password")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	_, err := EnsureSecretFile(path)
	require.ErrorContains(t, err, "is empty")
	link := filepath.Join(filepath.Dir(path), "link")
	require.NoError(t, os.Symlink("gone", link))
	_, err = EnsureSecretFile(link)
	require.ErrorContains(t, err, "a link to a file that does not exist")
	left, err := os.ReadFile(path) //nolint:gosec // G304: this test's own file
	require.NoError(t, err)
	assert.Empty(t, left)
}

func TestReadSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(path, []byte(" with spaces \n"), 0o600))
	secret, err := ReadSecretFile(path)
	require.NoError(t, err)
	assert.Equal(t, " with spaces ", secret)
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("hunter2", 1000)), 0o600))
	_, err = ReadSecretFile(path)
	require.ErrorContains(t, err, "too large")
	assert.NotContains(t, err.Error(), "hunter2")
	_, err = ReadSecretFile(t.TempDir())
	require.ErrorContains(t, err, "is not a file")
}
