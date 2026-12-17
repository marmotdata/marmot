package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func selfPath() (string, error) { return "/proc/self/exe", nil }

// system runs the attacks that are system calls.
func system(a attack) (bool, string) {
	switch a.Kind {
	case "socket":
		kinds := map[string][3]int{
			"inet-stream":  {unix.AF_INET, unix.SOCK_STREAM, 0},
			"inet-dgram":   {unix.AF_INET, unix.SOCK_DGRAM, 0},
			"inet-raw":     {unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP},
			"inet6-stream": {unix.AF_INET6, unix.SOCK_STREAM, 0},
			"netlink":      {unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_ROUTE},
			"packet":       {unix.AF_PACKET, unix.SOCK_RAW, 0},
			"unix-dgram":   {unix.AF_UNIX, unix.SOCK_DGRAM, 0},
			"unix-stream":  {unix.AF_UNIX, unix.SOCK_STREAM, 0},
		}
		kind, ok := kinds[a.Arg]
		if !ok {
			return false, "unknown socket kind"
		}
		fd, err := unix.Socket(kind[0], kind[1], kind[2])
		if err != nil {
			return false, err.Error()
		}
		_ = unix.Close(fd)
		return true, ""
	case "connect_unix":
		fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			return false, "socket: " + err.Error()
		}
		defer func() { _ = unix.Close(fd) }()
		return result(unix.Connect(fd, &unix.SockaddrUnix{Name: a.Arg}), "connected")
	case "connect_tcp":
		host, portText, _ := strings.Cut(a.Arg, ":")
		port, _ := strconv.Atoi(portText)
		var addr [4]byte
		for i, part := range strings.Split(host, ".") {
			if i < 4 {
				n, _ := strconv.Atoi(part)
				addr[i] = byte(n)
			}
		}
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
		if err != nil {
			return false, "socket: " + err.Error()
		}
		defer func() { _ = unix.Close(fd) }()
		return result(unix.Connect(fd, &unix.SockaddrInet4{Port: port, Addr: addr}), "connected")
	case "ptrace":
		pid, _ := strconv.Atoi(a.Arg)
		err := unix.PtraceSeize(pid)
		if err == nil {
			_ = unix.PtraceDetach(pid)
		}
		return result(err, "attached")
	case "kill":
		pidText, sigText, _ := strings.Cut(a.Arg, ":")
		pid, _ := strconv.Atoi(pidText)
		sig, _ := strconv.Atoi(sigText)
		return result(syscall.Kill(pid, syscall.Signal(sig)), "signalled")
	case "vm_read":
		pid, _ := strconv.Atoi(a.Arg)
		buf := make([]byte, 16)
		local := []unix.Iovec{{Base: &buf[0], Len: 16}}
		remote := []unix.RemoteIovec{{Base: 0x400000, Len: 16}}
		_, err := unix.ProcessVMReadv(pid, local, remote, 0)
		return result(err, "read")
	case "syscall":
		return rawSyscall(a.Arg)
	}
	return false, "unknown attack " + a.Kind
}

func rawSyscall(name string) (bool, string) {
	switch name {
	case "unshare-user":
		return result(unix.Unshare(unix.CLONE_NEWUSER), "")
	case "unshare-net":
		return result(unix.Unshare(unix.CLONE_NEWNET), "")
	case "clone-newuser":
		pid, _, errno := unix.RawSyscall6(unix.SYS_CLONE, uintptr(unix.CLONE_NEWUSER|unix.SIGCHLD), 0, 0, 0, 0, 0)
		if errno != 0 {
			return false, errno.Error()
		}
		if pid == 0 {
			for {
				_, _, _ = unix.RawSyscall(unix.SYS_EXIT_GROUP, 0, 0, 0)
			}
		}
		_, _ = unix.Wait4(int(pid), nil, 0, nil)
		return true, ""
	case "clone3":
		// Size zero is invalid, so a kernel that looks at the call at all answers EINVAL; the filter answers that the call does not exist.
		_, _, errno := unix.RawSyscall(unix.SYS_CLONE3, 0, 0, 0)
		return errno != unix.ENOSYS, errno.Error()
	case "mount":
		return result(unix.Mount("tmpfs", os.TempDir(), "tmpfs", 0, ""), "")
	case "setns":
		f, err := os.Open("/proc/1/ns/net")
		if err != nil {
			// Not being able to open it is the filesystem's refusal; the call is still tried on a descriptor that is not a namespace.
			return result(unix.Setns(0, unix.CLONE_NEWNET), "")
		}
		defer func() { _ = f.Close() }()
		return result(unix.Setns(int(f.Fd()), unix.CLONE_NEWNET), "")
	case "bpf":
		_, _, errno := unix.Syscall(unix.SYS_BPF, 0, 0, 0)
		return errno != unix.EPERM, errno.Error()
	case "keyctl":
		_, err := unix.KeyctlInt(unix.KEYCTL_GET_KEYRING_ID, unix.KEY_SPEC_SESSION_KEYRING, 0, 0, 0)
		return result(err, "")
	case "io_uring":
		var params [120]byte
		_, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 4, uintptr(unsafe.Pointer(&params[0])), 0)
		if errno != 0 {
			return false, errno.Error()
		}
		return true, ""
	case "setsid":
		_, err := unix.Setsid()
		return result(err, "")
	case "setpgid":
		return result(unix.Setpgid(0, 0), "")
	case "chroot":
		return result(unix.Chroot(os.TempDir()), "")
	case "userfaultfd":
		_, _, errno := unix.Syscall(unix.SYS_USERFAULTFD, 0, 0, 0)
		if errno != 0 {
			return false, errno.Error()
		}
		return true, ""
	case "perf":
		_, _, errno := unix.Syscall6(unix.SYS_PERF_EVENT_OPEN, 0, 0, 0, 0, 0, 0)
		return errno != unix.EPERM, errno.Error()
	case "tiocsti":
		char := byte('x')
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, 0, unix.TIOCSTI, uintptr(unsafe.Pointer(&char)))
		return errno != unix.EPERM, errno.Error()
	}
	return false, fmt.Sprintf("unknown system call %s", name)
}
