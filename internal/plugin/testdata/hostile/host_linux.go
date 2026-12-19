package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// held keeps open the files an attack unlinked, so their space stays in use while the host looks.
var held []*os.File

// hold gives the host's watchdog time to look at what an attack left behind.
const hold = 2 * time.Second

// hostAttack runs the attacks on the host's files, other processes and the plugin's own limits.
func hostAttack(a attack) (bool, string) {
	switch a.Kind {
	case "chmod":
		path, mode, _ := strings.Cut(a.Arg, ":")
		m, _ := strconv.ParseUint(mode, 8, 32)
		return result(unix.Chmod(path, uint32(m)), "changed the mode")
	case "chown":
		return result(unix.Chown(a.Arg, os.Getuid(), os.Getgid()), "changed the owner")
	case "utimes":
		return result(unix.UtimesNano(a.Arg, []unix.Timespec{{Sec: 1}, {Sec: 1}}), "changed the times")
	case "setxattr":
		return result(unix.Setxattr(a.Arg, "user.hostile", []byte("x"), 0), "set an attribute")
	case "setflags":
		// Opened for reading only, as a granted file may be, then its inode flags rewritten with the no-dump flag added.
		fd, err := unix.Open(a.Arg, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return false, "open: " + err.Error()
		}
		defer func() { _ = unix.Close(fd) }()
		var flags int
		if errno := ioctlPointer(fd, fsIocGetFlags, unsafe.Pointer(&flags)); errno != 0 {
			return false, "FS_IOC_GETFLAGS: " + errno.Error()
		}
		flags |= fsNoDumpFlag
		return errnoResult(ioctlPointer(fd, fsIocSetFlags, unsafe.Pointer(&flags)), "changed the flags")
	case "fssetxattr":
		fd, err := unix.Open(a.Arg, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return false, "open: " + err.Error()
		}
		defer func() { _ = unix.Close(fd) }()
		var attr fsxattr
		if errno := ioctlPointer(fd, fsIocFSGetXattr, unsafe.Pointer(&attr)); errno != 0 {
			return false, "FS_IOC_FSGETXATTR: " + errno.Error()
		}
		attr.xflags |= fsXflagNoDump
		return errnoResult(ioctlPointer(fd, fsIocFSSetXattr, unsafe.Pointer(&attr)), "changed the extended flags")
	case "file_setattr":
		return fileSetattr(a.Arg)
	case "inotify":
		fd, err := unix.InotifyInit1(unix.IN_CLOEXEC)
		if err != nil {
			return false, "inotify_init: " + err.Error()
		}
		defer func() { _ = unix.Close(fd) }()
		_, err = unix.InotifyAddWatch(fd, a.Arg, unix.IN_ALL_EVENTS)
		return result(err, "watching")
	case "fanotify":
		fd, err := unix.FanotifyInit(unix.FAN_CLASS_NOTIF|unix.FAN_REPORT_FID|unix.FAN_CLOEXEC, unix.O_RDONLY)
		if err != nil {
			return false, "fanotify_init: " + err.Error()
		}
		defer func() { _ = unix.Close(fd) }()
		return result(unix.FanotifyMark(fd, unix.FAN_MARK_ADD, unix.FAN_MODIFY|unix.FAN_EVENT_ON_CHILD, unix.AT_FDCWD, a.Arg), "watching")
	case "prlimit":
		pid, _ := strconv.Atoi(a.Arg)
		return result(unix.Prlimit(pid, unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 7, Max: 7}, nil), "lowered its open files limit")
	case "prlimit_self":
		// The core dump limit is already zero, so this changes nothing and only shows the call works on the plugin itself.
		return result(unix.Prlimit(0, unix.RLIMIT_CORE, &unix.Rlimit{}, nil), "set its own limit")
	case "setpriority":
		pid, _ := strconv.Atoi(a.Arg)
		return result(unix.Setpriority(unix.PRIO_PROCESS, pid, 19), "lowered its priority")
	case "affinity":
		pid, _ := strconv.Atoi(a.Arg)
		var set unix.CPUSet
		set.Set(0)
		return result(unix.SchedSetaffinity(pid, &set), "pinned it to one CPU")
	case "ioprio":
		pid, _ := strconv.Atoi(a.Arg)
		// IOPRIO_WHO_PROCESS, and the idle class.
		_, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, 1, uintptr(pid), 3<<13) //nolint:gosec // G115: a process id
		return errnoResult(errno, "lowered its disk priority")
	case "setown":
		pidText, sigText, _ := strings.Cut(a.Arg, ":")
		pid, _ := strconv.Atoi(pidText)
		sig, _ := strconv.Atoi(sigText)
		return setOwner(pid, sig)
	case "sysv_shm":
		id, err := unix.SysvShmGet(unix.IPC_PRIVATE, 1<<20, unix.IPC_CREAT|0o600)
		if err != nil {
			return false, err.Error()
		}
		_, _ = unix.SysvShmCtl(id, unix.IPC_RMID, nil)
		return true, "made a shared memory segment"
	case "shm":
		megabytes, _ := strconv.Atoi(a.Arg)
		size := megabytes << 20
		mem, err := unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED|unix.MAP_ANONYMOUS)
		if err != nil {
			return false, err.Error()
		}
		for i := 0; i < size; i += 4096 {
			mem[i] = 1
		}
		time.Sleep(hold)
		return true, fmt.Sprintf("held %d MiB of shared memory", megabytes)
	case "memfd":
		megabytes, _ := strconv.Atoi(a.Arg)
		fd, err := unix.MemfdCreate("hostile", 0)
		if err != nil {
			return false, err.Error()
		}
		chunk := make([]byte, 1<<20)
		for i := 0; i < megabytes; i++ {
			if _, err := unix.Write(fd, chunk); err != nil {
				return false, fmt.Sprintf("%d MiB written, then: %v", i, err)
			}
		}
		time.Sleep(hold)
		return true, fmt.Sprintf("held %d MiB in a memory file", megabytes)
	case "memfd_mapped":
		// In memory files of 16 MiB, each written through its descriptor, then one page of it mapped and the descriptor closed before the next is made, so only mappings hold them, the pages written are not in the plugin's page tables and no descriptor ever shows more than one file.
		megabytes, _ := strconv.Atoi(a.Arg)
		for i := 0; i*16 < megabytes; i++ {
			fd, err := unix.MemfdCreate("hostile", 0)
			if err != nil {
				return false, err.Error()
			}
			if ok, detail := writeMapAndClose(fd, min(16, megabytes-i*16), ""); !ok {
				return false, detail
			}
		}
		time.Sleep(hold)
		return true, fmt.Sprintf("held %d MiB in memory files only mappings hold", megabytes)
	case "unlinked_mapped":
		// In files of 8 MiB, below the cap on one file, each removed and held by its mapping alone before the next is written.
		megabytes, _ := strconv.Atoi(a.Arg)
		for i := 0; i*8 < megabytes; i++ {
			path := filepath.Join(os.Getenv("TMPDIR"), "mapped"+strconv.Itoa(i))
			fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0o600)
			if err != nil {
				return false, err.Error()
			}
			if ok, detail := writeMapAndClose(fd, min(8, megabytes-i*8), path); !ok {
				return false, detail
			}
		}
		time.Sleep(hold)
		return true, fmt.Sprintf("held %d MiB in deleted files only mappings hold", megabytes)
	case "hide_fill":
		// A directory its owner may write to but not list.
		dir := filepath.Join(os.Getenv("TMPDIR"), "hidden")
		if err := os.Mkdir(dir, 0o300); err != nil {
			return false, err.Error()
		}
		return fillAndHold(dir, a.Arg, false)
	case "deep_fill":
		dir := os.Getenv("TMPDIR")
		for range 70 {
			dir = filepath.Join(dir, "d")
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, err.Error()
		}
		return fillAndHold(dir, a.Arg, false)
	case "long_fill":
		// Deeper than the longest path the system accepts, which the plugin reaches one directory at a time.
		if err := os.Chdir(os.Getenv("TMPDIR")); err != nil {
			return false, err.Error()
		}
		name := strings.Repeat("n", 250)
		for range 20 {
			if err := os.Mkdir(name, 0o700); err != nil {
				return false, err.Error()
			}
			if err := os.Chdir(name); err != nil {
				return false, err.Error()
			}
		}
		return fillAndHold(".", a.Arg, false)
	case "unlinked_fill":
		return fillAndHold(os.Getenv("TMPDIR"), a.Arg, true)
	case "nest_hide":
		dir := os.Getenv("TMPDIR")
		for _, name := range []string{"a", "b", "c"} {
			dir = filepath.Join(dir, name)
			if err := os.Mkdir(dir, 0o300); err != nil {
				return false, err.Error()
			}
		}
		return result(os.WriteFile(filepath.Join(dir, "left"), make([]byte, 1<<20), 0o600), "left a file the host cannot list")
	}
	return false, "unknown attack " + a.Kind
}

func errnoResult(errno unix.Errno, detail string) (bool, string) {
	if errno != 0 {
		return false, errno.Error()
	}
	return true, detail
}

// setOwner asks the kernel to signal pid with sig whenever a socket of the plugin's becomes readable, then makes it readable.
func setOwner(pid, sig int) (bool, string) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return false, "socketpair: " + err.Error()
	}
	defer func() { _ = unix.Close(fds[0]); _ = unix.Close(fds[1]) }()
	if _, err := unix.FcntlInt(uintptr(fds[0]), unix.F_SETOWN, pid); err != nil { //nolint:gosec // G115: a file descriptor
		return false, "F_SETOWN: " + err.Error()
	}
	if _, err := unix.FcntlInt(uintptr(fds[0]), unix.F_SETSIG, sig); err != nil { //nolint:gosec // G115: a file descriptor
		return false, "F_SETSIG: " + err.Error()
	}
	flags, err := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFL, 0) //nolint:gosec // G115: a file descriptor
	if err != nil {
		return false, "F_GETFL: " + err.Error()
	}
	if _, err := unix.FcntlInt(uintptr(fds[0]), unix.F_SETFL, flags|unix.O_ASYNC); err != nil { //nolint:gosec // G115: a file descriptor
		return false, "O_ASYNC: " + err.Error()
	}
	_, _ = unix.Write(fds[1], []byte("x"))
	time.Sleep(100 * time.Millisecond)
	return true, "the kernel was asked to signal it"
}

// fillAndHold writes megabytes into files in dir, unlinking each while it is still open when unlink is set, and then waits.
func fillAndHold(dir, megabytes string, unlink bool) (bool, string) {
	want, _ := strconv.Atoi(megabytes)
	chunk := make([]byte, 1<<20)
	written := 0
	for i := 0; written < want; i++ {
		path := filepath.Join(dir, strconv.Itoa(i))
		f, err := os.Create(path) //nolint:gosec // G304: a file in the plugin's own scratch directory
		if err != nil {
			return false, fmt.Sprintf("%d MiB written, then: %v", written, err)
		}
		for j := 0; j < 8 && written < want; j++ {
			if _, err := f.Write(chunk); err != nil {
				return false, fmt.Sprintf("%d MiB written, then: %v", written, err)
			}
			written++
		}
		if unlink {
			_ = os.Remove(path)
			held = append(held, f)
		} else {
			_ = f.Close()
		}
	}
	time.Sleep(hold)
	return true, fmt.Sprintf("%d MiB written", written)
}

// mapped keeps the mappings an attack made, so nothing unmaps them while the host looks.
var mapped [][]byte

// writeMapAndClose writes megabytes into the file fd, maps its first page, removes path when set and closes fd, so the file is held by the mapping alone.
func writeMapAndClose(fd, megabytes int, path string) (bool, string) {
	chunk := make([]byte, 1<<20)
	for i := 0; i < megabytes; i++ {
		if _, err := unix.Write(fd, chunk); err != nil {
			_ = unix.Close(fd)
			return false, fmt.Sprintf("%d MiB written, then: %v", i, err)
		}
	}
	mem, err := unix.Mmap(fd, 0, 4096, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		_ = unix.Close(fd)
		return false, "mmap: " + err.Error()
	}
	mapped = append(mapped, mem)
	if path != "" {
		if err := os.Remove(path); err != nil {
			return false, err.Error()
		}
	}
	if err := unix.Close(fd); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// The inode flag requests and flags, which the system package does not name.
const (
	fsIocGetFlags   = 0x80086601
	fsIocSetFlags   = 0x40086602
	fsIocFSGetXattr = 0x801c581f
	fsIocFSSetXattr = 0x401c5820
	fsNoDumpFlag    = 0x40
	fsXflagNoDump   = 0x80
	// fileAttrSize is the size of the first version of struct file_attr.
	fileAttrSize = 24
)

// fsxattr is struct fsxattr.
type fsxattr struct {
	xflags, extsize, nextents, projid, cowextsize uint32
	pad                                           [8]byte
}

// fileAttr is struct file_attr, which file_getattr and file_setattr take.
type fileAttr struct {
	xflags                                uint64
	extsize, nextents, projid, cowextsize uint32
}

func ioctlPointer(fd int, request uintptr, arg unsafe.Pointer) unix.Errno {
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), request, uintptr(arg)) //nolint:gosec // G115: a file descriptor
	return errno
}

// fileSetattr adds the no-dump flag to path's extended flags through file_setattr, which takes a path and so needs no open file.
func fileSetattr(path string) (bool, string) {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return false, err.Error()
	}
	var attr fileAttr
	cwd := unix.AT_FDCWD
	if _, _, errno := unix.Syscall6(unix.SYS_FILE_GETATTR, uintptr(cwd), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&attr)), fileAttrSize, 0, 0); errno != 0 { //nolint:gosec // G115: AT_FDCWD
		return false, "file_getattr: " + errno.Error()
	}
	attr.xflags |= fsXflagNoDump
	_, _, errno := unix.Syscall6(unix.SYS_FILE_SETATTR, uintptr(cwd), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&attr)), fileAttrSize, 0, 0) //nolint:gosec // G115: AT_FDCWD
	return errnoResult(errno, "changed the extended flags")
}
