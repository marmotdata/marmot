package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// A plugin removes its socket when it stops by itself and leaves it behind when it is killed. So the plugins of one process make theirs in a folder of their own, which goes with that process.

const (
	// SocketDirEnv tells a plugin which folder to make its socket in.
	SocketDirEnv = "PLUGIN_UNIX_SOCKET_DIR"
	// socketDirPrefix starts the folder's name. It is short because the path of a socket may be.
	socketDirPrefix = "marmot-s"
	// socketNameLength is the longest name a plugin gives its socket: "plugin" and a random number of 32 bits.
	socketNameLength = len("plugin") + 10
)

// SocketDir is a folder for plugins' sockets that only this user can read. It is locked for as long as this process has it, so another Marmot on the machine can tell it from one left behind.
type SocketDir struct {
	Path string
	lock *os.File
}

// NewSocketDir makes a folder in the temp folder and removes those left by a Marmot of this user that was killed. It returns nil on systems where plugins have no sockets.
func NewSocketDir() (*SocketDir, error) {
	if !unixSockets {
		return nil, nil //nolint:nilnil // nothing is needed there
	}
	base := os.TempDir()
	removeLeftSockets(base)
	// Someone clearing up may take a folder between its being made and locked, and then another is made.
	for range 5 {
		path, err := os.MkdirTemp(base, socketDirPrefix)
		if err != nil {
			return nil, fmt.Errorf("making a folder for plugins' sockets: %w", err)
		}
		if n := len(path) + 1 + socketNameLength; n > maxSocketPath {
			_ = os.Remove(path)
			return nil, fmt.Errorf("the temp folder %s has too long a path for plugins' sockets, which would be %d characters of at most %d; set TMPDIR to a shorter one", base, n, maxSocketPath)
		}
		lock, held, err := lockDir(path)
		if err == nil && held {
			return &SocketDir{Path: path, lock: lock}, nil
		}
		if err != nil && !os.IsNotExist(err) {
			_ = os.Remove(path)
			return nil, fmt.Errorf("locking the folder for plugins' sockets: %w", err)
		}
	}
	return nil, fmt.Errorf("making a folder for plugins' sockets: each one made in %s was removed again", base)
}

// Remove removes the folder and what is left in it.
func (d *SocketDir) Remove() {
	if d == nil {
		return
	}
	_ = os.RemoveAll(d.Path)
	_ = d.lock.Close()
}

// removeLeftSockets removes the folders in base whose process is gone. One that is locked belongs to a Marmot that runs, and one of another user is left alone.
func removeLeftSockets(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(base, e.Name())
		if !e.IsDir() || !isSocketDir(path) || !ownDir(path) {
			continue
		}
		if lock, held, err := lockDir(path); err == nil && held {
			_ = os.RemoveAll(path)
			_ = lock.Close()
		}
	}
}

func isSocketDir(path string) bool {
	number, ok := strings.CutPrefix(filepath.Base(path), socketDirPrefix)
	return ok && number != "" && strings.Trim(number, "0123456789") == ""
}

// RemoveInheritedSockets removes the folder this process was given for its plugins, for one about to end with them and without whoever made it.
func RemoveInheritedSockets() {
	if dir := os.Getenv(SocketDirEnv); isSocketDir(dir) {
		_ = os.RemoveAll(dir) //nolint:gosec // G703: only a folder with the name this package gives them
	}
}

// socketDir is what UseSocketDir named.
var socketDir atomic.Pointer[string]

// UseSocketDir has the core plugins this process starts from here on make their sockets in d. A nil d changes nothing.
func UseSocketDir(d *SocketDir) {
	if d != nil {
		socketDir.Store(&d.Path)
	}
}

// environment is what a core plugin is started with. A folder that is gone, as when a machine clears its temp folder, is left out, since the plugin could not start with it.
func environment() []string {
	env := EnvForPlugins(os.Environ())
	if own := socketDir.Load(); own != nil {
		env = append(env, SocketDirEnv+"="+*own)
	}
	dir := ""
	for _, v := range env {
		if value, ok := strings.CutPrefix(v, SocketDirEnv+"="); ok {
			dir = value
		}
	}
	if _, err := os.Stat(dir); dir == "" || err != nil {
		kept := env[:0]
		for _, v := range env {
			if !strings.HasPrefix(v, SocketDirEnv+"=") {
				kept = append(kept, v)
			}
		}
		return kept
	}
	return env
}
