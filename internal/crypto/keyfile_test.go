package crypto

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateKeyFileIsPrivateAndReadBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "encryption.key")
	_, err := ReadKeyFile(path)
	require.ErrorIs(t, err, ErrNoKeyFile)

	made, created, err := CreateKeyFile(path)
	require.NoError(t, err)
	assert.True(t, created)
	_, err = DecodeKey(made)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	read, err := ReadKeyFile(path)
	require.NoError(t, err)
	assert.Equal(t, made, read)
	again, created, err := CreateKeyFile(path)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, made, again, "an existing file is never replaced")

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left")
}

func TestCreateKeyFileTogetherEndsWithOneKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "encryption.key")
	keys := make([]string, 32)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Go(func() {
			key, _, err := CreateKeyFile(path)
			assert.NoError(t, err)
			keys[i] = key
		})
	}
	wg.Wait()
	stored, err := ReadKeyFile(path)
	require.NoError(t, err)
	for _, key := range keys {
		assert.Equal(t, stored, key)
	}
}

func TestReadKeyFileRefusesWhatIsNoKey(t *testing.T) {
	for name, content := range map[string]string{
		"empty":     "",
		"blank":     " \n",
		"not a key": "hunter2-is-my-secret",
		"too short": EncodeKey(make([]byte, 16)),
		"too long":  EncodeKey(make([]byte, 32)) + strings.Repeat("\n", maxSecretFileBytes),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "encryption.key")
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			_, err := ReadKeyFile(path)
			require.ErrorContains(t, err, path)
			assert.NotErrorIs(t, err, ErrNoKeyFile)
			assert.NotContains(t, err.Error(), "hunter2")
			_, _, err = CreateKeyFile(path)
			require.Error(t, err)
			left, err := os.ReadFile(path) //nolint:gosec // G304: this test's own file
			require.NoError(t, err)
			assert.Equal(t, content, string(left), "the file is left as it was")
		})
	}
	_, err := ReadKeyFile(t.TempDir())
	require.ErrorContains(t, err, "is not a file")
}

func TestKeyFileLinks(t *testing.T) {
	dir := t.TempDir()
	key, _, err := CreateKeyFile(filepath.Join(dir, "real.key"))
	require.NoError(t, err)
	require.NoError(t, os.Symlink("real.key", filepath.Join(dir, "linked.key")))
	read, err := ReadKeyFile(filepath.Join(dir, "linked.key"))
	require.NoError(t, err)
	assert.Equal(t, key, read)

	require.NoError(t, os.Symlink("gone.key", filepath.Join(dir, "dangling.key")))
	_, _, err = CreateKeyFile(filepath.Join(dir, "dangling.key"))
	require.ErrorContains(t, err, "a link to a file that does not exist")
}

func TestCreateKeyFileNeedsAFolderItCanWrite(t *testing.T) {
	_, _, err := CreateKeyFile(filepath.Join(t.TempDir(), "missing", "encryption.key"))
	require.ErrorContains(t, err, "check that its folder exists")
}

func TestRemoveUnfinishedKeyFilesLeavesEverythingElse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "encryption.key")
	_, _, err := CreateKeyFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Link(path, filepath.Join(dir, ".encryption.key.new-123")))
	for _, name := range []string{".other.key.new-123", "encryption.key.bak"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	RemoveUnfinishedKeyFiles(path)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.ElementsMatch(t, []string{"encryption.key", ".other.key.new-123", "encryption.key.bak"}, names)
}
