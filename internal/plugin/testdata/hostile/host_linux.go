package main

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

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
