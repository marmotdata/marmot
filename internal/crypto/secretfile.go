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

// maxSecretFileBytes is well over any key or password, so a wrong path never reads a large file into memory.
const maxSecretFileBytes = 1024

// errNotSaved is a file that was made but may not outlive a power cut, so its secret must not be used yet.
var errNotSaved = errors.New("the file cannot be saved")

// ReadSecretFile returns what a small file holds without the line breaks at its end, following links as a mounted secret needs. No error quotes what is in the file, and one for a file that is not there wraps fs.ErrNotExist.
func ReadSecretFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("the file cannot be read: %w", err)
	}
	// Opening a named pipe would wait for ever.
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", path)
	}
	f, err := os.Open(path) //nolint:gosec // G304: the path is the administrator's own setting
	if err != nil {
		return "", fmt.Errorf("the file cannot be read: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxSecretFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("the file cannot be read: %w", err)
	}
	if len(data) > maxSecretFileBytes {
		return "", fmt.Errorf("the file %s is too large to hold one secret", path)
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

// CreateSecretFile writes a secret to path readable by this user only. The file appears whole or not at all and is never overwritten: a name already taken is an error that wraps fs.ErrExist.
func CreateSecretFile(path, secret string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, unfinishedPrefix(path)+"*")
	if err != nil {
		return fmt.Errorf("the file cannot be written, so check that its folder exists and that Marmot's user may write to it: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.WriteString(secret + "\n")
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("the file cannot be written: %w", err)
	}
	// A link, unlike a rename, fails when the name is taken, so of two processes starting together one makes the file and both use it.
	if err := os.Link(tmp.Name(), path); err != nil {
		return fmt.Errorf("the file cannot be made in this folder: %w", err)
	}
	// Without this a power cut could lose the file after its secret has been used.
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("%w: %w", errNotSaved, err)
	}
	return nil
}

// EnsureSecretFile makes a file holding a random secret at path, or leaves the one that is there and reports false. It fails on a file that is there and holds nothing.
func EnsureSecretFile(path string) (created bool, err error) {
	secret, err := GenerateKey()
	if err != nil {
		return false, err
	}
	// Looked for first, so a folder that is read-only once the file is made is no error.
	held, err := ReadSecretFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		createErr := CreateSecretFile(path, fmt.Sprintf("%x", secret))
		if createErr == nil {
			return true, nil
		}
		// Another process may have made it meanwhile, and cleared this one's unfinished file away.
		held, err = ReadSecretFile(path)
		if errors.Is(err, fs.ErrNotExist) && errors.Is(createErr, fs.ErrExist) {
			return false, fmt.Errorf("%s is a link to a file that does not exist", path)
		}
		if err != nil || errors.Is(createErr, errNotSaved) {
			return false, createErr
		}
	}
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(held) == "" {
		return false, fmt.Errorf("the file %s is empty: put back what it held, or remove it if it was never used", path)
	}
	RemoveUnfinishedKeyFiles(path)
	return false, nil
}
