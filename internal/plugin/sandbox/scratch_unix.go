//go:build darwin || (linux && (amd64 || arm64))

package sandbox

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// basePrefix starts the name of each plugin's base directory.
const basePrefix = "marmot-plugin-"

// worstSocketPath is the length of the longest path the plugin's go-plugin socket can have when its base directory is made in root: the base directory's random suffix and the socket's are each at most ten digits, and the socket is made in the plugin's TMPDIR.
func worstSocketPath(root string) int {
	return len(filepath.Join(root, basePrefix+"4294967295", "s", "tmp", "plugin4294967295"))
}

// openDirFlags open a directory to list it, never through a link.
const openDirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// scratchUsage adds up the regular files under dir and reports whether it holds a directory deeper than maxScratchDepth. A directory the host may not list is left out, since the limit is best-effort where the host cannot measure. It walks one directory at a time from descriptors, so the length of a path never stops it. Files and directories that vanish mid-walk are the normal case and are skipped.
func scratchUsage(dir string) (total int64, tooDeep bool) {
	fd, err := unix.Open(dir, openDirFlags, 0)
	if err != nil {
		return 0, false
	}
	var walk func(fd, depth int)
	walk = func(fd, depth int) {
		f := os.NewFile(uintptr(fd), "scratch") //nolint:gosec // G115: a file descriptor
		defer func() { _ = f.Close() }()
		names, _ := f.Readdirnames(-1)
		for _, name := range names {
			var stat unix.Stat_t
			if err := unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				continue
			}
			switch stat.Mode & unix.S_IFMT {
			case unix.S_IFREG:
				total += stat.Size
			case unix.S_IFDIR:
				if depth >= maxScratchDepth {
					tooDeep = true
					continue
				}
				if child, err := unix.Openat(fd, name, openDirFlags, 0); err == nil {
					walk(child, depth+1)
				}
			}
		}
	}
	walk(fd, 0)
	return total, tooDeep
}

// removeAll removes a scratch tree the plugin may have left unreadable.
func removeAll(dir string) {
	if dir == "" {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		makeWritable(dir)
		_ = os.RemoveAll(dir)
	}
}

// makeWritable gives the host back every directory under dir, which the plugin may have made unlistable, so they can be removed. Each directory is opened to be changed before it is read, at every depth, one at a time from descriptors and never through a link. The plugin has been stopped by the time this runs, so nothing changes the tree meanwhile.
func makeWritable(dir string) {
	_ = unix.Chmod(dir, 0o700)
	fd, err := unix.Open(dir, openDirFlags, 0)
	if err != nil {
		return
	}
	var walk func(fd int)
	walk = func(fd int) {
		f := os.NewFile(uintptr(fd), "scratch") //nolint:gosec // G115: a file descriptor
		defer func() { _ = f.Close() }()
		names, _ := f.Readdirnames(-1)
		for _, name := range names {
			var stat unix.Stat_t
			if err := unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR {
				continue
			}
			_ = unix.Fchmodat(fd, name, 0o700, 0)
			if child, err := unix.Openat(fd, name, openDirFlags, 0); err == nil {
				walk(child)
			}
		}
	}
	walk(fd)
}
