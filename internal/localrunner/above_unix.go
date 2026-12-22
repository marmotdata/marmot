//go:build !windows

package localrunner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// isMountRoot is mountRoot, for tests to stand in for a volume.
var isMountRoot = mountRoot

// checkAbove fails when any user of this machine could move dir aside, by writing to a directory above it, and so have Marmot start again with the default policy and no audit files. The sticky bit prevents that. So does a mount: the walk ends at the root of the one dir is on, which only those it is mounted for can reach, as with a Kubernetes emptyDir, whose root anyone may write to. Sharing such a volume with a container that runs as another user is sharing it with that user.
func checkAbove(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return err
	}
	// Where a link is matters as much as where it leads.
	return errors.Join(checkParents(abs), checkParents(resolved))
}

func checkParents(dir string) error {
	for current := dir; !isMountRoot(current) && current != filepath.Dir(current); {
		current = filepath.Dir(current)
		info, err := os.Stat(current)
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o002 == 0 || isMountRoot(current) {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if ok && info.Mode()&os.ModeSticky != 0 && (st.Uid == 0 || int(st.Uid) == os.Geteuid()) {
			continue
		}
		return fmt.Errorf("any user of this machine can move %s, which holds the local runner's policy and audit files, because %s is world-writable; fix it with chmod o-w %s, or chmod +t when others must write there", dir, current, current)
	}
	return nil
}

// onOtherDevice reports whether path is on another file system than the directory it is in.
func onOtherDevice(path string) bool {
	var here, above syscall.Stat_t
	if syscall.Stat(path, &here) != nil || syscall.Stat(filepath.Dir(path), &above) != nil {
		return false
	}
	return here.Dev != above.Dev
}
