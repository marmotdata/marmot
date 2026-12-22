//go:build unix

package plugin

import (
	"errors"
	"os"
	"syscall"
)

const unixSockets = true

// maxSocketPath is the longest path a socket can have, without the zero that ends it.
const maxSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// lockDir locks the folder at path itself, which also keeps systemd from clearing it away for its age. held is false when another process has it or it is no longer at path. A lock that ends with its process is what tells a folder in use from one left behind.
func lockDir(path string) (f *os.File, held bool, err error) {
	if f, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0); err != nil { //nolint:gosec // G304: a folder this package named
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // G115: a file descriptor
	if err == nil {
		var mine, there os.FileInfo
		if mine, err = f.Stat(); err == nil {
			if there, err = os.Lstat(path); err == nil && os.SameFile(mine, there) {
				return f, true, nil
			}
		}
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || os.IsNotExist(err) {
		err = nil
	}
	return nil, false, err
}

// ownDir reports whether path is a folder of this user's that nobody else can use.
func ownDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
