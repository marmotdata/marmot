package crypto

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrNoKeyFile is returned by ReadKeyFile when there is no file at the path.
var ErrNoKeyFile = errors.New("there is no encryption key file")

// ReadKeyFile returns the encoded key the file holds, following links as a mounted secret needs. No error quotes what is in the file.
func ReadKeyFile(path string) (string, error) {
	held, err := ReadSecretFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w at %s", ErrNoKeyFile, path)
	}
	if err != nil {
		return "", fmt.Errorf("the encryption key: %w. Check that Marmot's user can read the file, or put the key back from your backup", err)
	}
	encoded := strings.TrimSpace(held)
	if encoded == "" {
		return "", fmt.Errorf("the encryption key file %s is empty: put the key back from your backup, or remove the file and Marmot makes a key if none was in use", path)
	}
	if _, err := DecodeKey(encoded); err != nil {
		return "", fmt.Errorf("the encryption key file %s does not hold an encryption key: put the key back from your backup", path)
	}
	return encoded, nil
}

// CreateKeyFile makes a key, writes it to path readable by this user only and returns it encoded. The file appears whole or not at all and is never overwritten: when another server made it first, that server's key is returned and created is false.
func CreateKeyFile(path string) (encoded string, created bool, err error) {
	key, err := GenerateKey()
	if err != nil {
		return "", false, err
	}
	encoded = EncodeKey(key)
	err = CreateSecretFile(path, encoded)
	if err == nil {
		return encoded, true, nil
	}
	if errors.Is(err, errNotSaved) {
		return "", false, fmt.Errorf("the encryption key: %w", err)
	}
	// Another server may have made the file first, and then cleared this one's unfinished file away.
	made, readErr := ReadKeyFile(path)
	switch {
	case readErr == nil:
		return made, false, nil
	case !errors.Is(err, fs.ErrExist):
		return "", false, fmt.Errorf("the encryption key was not saved, so if this folder cannot hold it, make a key with `marmot generate-encryption-key` and put it in the file yourself: %w", err)
	case errors.Is(readErr, ErrNoKeyFile):
		return "", false, fmt.Errorf("%s is a link to a file that does not exist", path)
	}
	return "", false, readErr
}

// unfinishedPrefix starts the names of the files CreateSecretFile writes before it puts one at path.
func unfinishedPrefix(path string) string {
	return "." + filepath.Base(path) + ".new-"
}

// RemoveUnfinishedKeyFiles removes what a server that was killed while making the file at path left beside it. Call it only once that file has been read: a leftover may be a second name of it, and is of no other use.
func RemoveUnfinishedKeyFiles(path string) {
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), unfinishedPrefix(path)) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // G304: the folder of the administrator's own setting
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
