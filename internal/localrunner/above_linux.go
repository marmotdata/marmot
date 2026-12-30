package localrunner

import "golang.org/x/sys/unix"

// mountRoot reports whether path is where something is mounted, which a link to such a place is not. The kernel is asked first, since a bind mount can be on the same file system as what is around it; Linux before 5.8 cannot say.
func mountRoot(path string) bool {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, 0, &st); err == nil && st.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 {
		return st.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
	}
	return onOtherDevice(path)
}
