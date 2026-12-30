//go:build !windows

package localrunner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLinks is how many links may lead to one directory, as many as Linux follows.
const maxLinks = 40

// isMountRoot is mountRoot, for tests to stand in for a volume.
var isMountRoot = mountRoot

// checkAbove fails when any user of this machine could move dir aside, by writing to a directory above it, and so have Marmot start again with the default policy and no audit files. The sticky bit prevents that. So does a mount: the walk ends at the root of the one dir is on, which only those it is mounted for can reach, as with a Kubernetes emptyDir, whose root anyone may write to. Sharing such a volume with a container that runs as another user is sharing it with that user.
func checkAbove(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	// Where a link is matters as much as where it leads, so each one on the way is followed by hand, and real never has one in it.
	real, todo := "/", strings.Split(abs, "/")
	for links := 0; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		next := filepath.Join(real, name)
		info, err := os.Lstat(next)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			real = next
			continue
		}
		if links++; links > maxLinks {
			return fmt.Errorf("%s leads through too many links", dir)
		}
		if err := checkParents(next, true); err != nil {
			return err
		}
		leads, err := os.Readlink(next)
		if err != nil {
			return err
		}
		if filepath.IsAbs(leads) {
			real = "/"
		}
		todo = append(strings.Split(leads, "/"), todo...)
	}
	return checkParents(real, false)
}

// checkParents checks the directories above dir, which has no link on the way to it. When dir is a link itself, what is mounted where it leads says nothing about where it is.
func checkParents(dir string, link bool) error {
	for current := dir; (link && current == dir || !isMountRoot(current)) && current != filepath.Dir(current); {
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

// onOtherDevice reports whether path is on another file system than the directory it is in. A link is where it is and not where it leads.
func onOtherDevice(path string) bool {
	var here, above syscall.Stat_t
	if syscall.Lstat(path, &here) != nil || syscall.Stat(filepath.Dir(path), &above) != nil {
		return false
	}
	return here.Dev != above.Dev
}
