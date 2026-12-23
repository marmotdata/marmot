package crypto

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrNoKeyFile is returned by ReadKeyFile when there is no file at the path.
var ErrNoKeyFile = errors.New("there is no encryption key file")

// maxKeyFileBytes is well over the 44 characters of a key, so a wrong path never reads a large file into memory.
const maxKeyFileBytes = 1024

// ReadKeyFile returns the encoded key the file holds, following links as a mounted secret needs. No error quotes what is in the file.
func ReadKeyFile(path string) (string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w at %s", ErrNoKeyFile, path)
	}
	if err != nil {
		return "", fmt.Errorf("the encryption key file cannot be read: %w", err)
	}
	// Opening a named pipe would wait for ever.
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("the encryption key file %s is not a file", path)
	}
	f, err := os.Open(path) //nolint:gosec // G304: the path is the administrator's own setting
	if err != nil {
		return "", fmt.Errorf("the encryption key file cannot be read: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("the encryption key file cannot be read: %w", err)
	}
	encoded := strings.TrimSpace(string(data))
	if encoded == "" {
		return "", fmt.Errorf("the encryption key file %s is empty: put the key back from your backup, or remove the file and Marmot makes a key if none was in use", path)
	}
	if _, err := DecodeKey(encoded); err != nil || len(data) > maxKeyFileBytes {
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
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, unfinishedPrefix(path)+"*")
	if err != nil {
		return "", false, fmt.Errorf("the encryption key file cannot be written, so check that its folder exists and that Marmot's user may write to it: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.WriteString(encoded + "\n")
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", false, fmt.Errorf("the encryption key file cannot be written: %w", err)
	}

	// A link, unlike a rename, fails when the name is taken, so of two servers starting together one makes the file and both use it.
	switch err := os.Link(tmp.Name(), path); {
	case errors.Is(err, fs.ErrExist):
		encoded, err = ReadKeyFile(path)
		if errors.Is(err, ErrNoKeyFile) {
			return "", false, fmt.Errorf("%s is a link to a file that does not exist", path)
		}
		return encoded, false, err
	case err != nil:
		// A server that found the finished file may have cleared this one's unfinished file away.
		if made, readErr := ReadKeyFile(path); readErr == nil {
			return made, false, nil
		}
		return "", false, fmt.Errorf("the encryption key file cannot be made in this folder, so make a key with `marmot generate-encryption-key` and put it in the file yourself: %w", err)
	}
	// Without this a power cut could lose the file after the database has been encrypted with its key.
	if err := syncDir(dir); err != nil {
		return "", false, fmt.Errorf("the encryption key file cannot be saved: %w", err)
	}
	return encoded, true, nil
}

// unfinishedPrefix starts the names of the files CreateKeyFile writes before it puts one at path.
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
