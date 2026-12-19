//go:build amd64 || arm64

package sandbox

import (
	"fmt"
	"unsafe"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

// The seccomp filter of a confined plugin. It allows by default and refuses what would let the plugin reach beyond its sandbox: any socket that is not a connected Unix stream, connect itself (the plugin only ever listens; the host connects to it and carries its traffic), tracing, reading or tuning other processes, mounting, new namespaces, kernel interfaces with a history of escapes, watching files, System V IPC and leaving its process group. Child processes inherit the filter, so running them is allowed.

// seccompData offsets, little endian.
const (
	seccompNr   = 0
	seccompArch = 4
	seccompArgs = 16
)

const (
	retAllow = uint32(unix.SECCOMP_RET_ALLOW)
	retKill  = uint32(unix.SECCOMP_RET_KILL_PROCESS)
)

func retErrno(errno unix.Errno) uint32 {
	return uint32(unix.SECCOMP_RET_ERRNO) | uint32(errno) //nolint:gosec // G115: an errno is a small number
}

// namespaceFlags are the clone flags that make a new namespace.
const namespaceFlags = unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWNET | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWTIME

// deniedSyscalls are refused outright with EPERM.
var deniedSyscalls = []uintptr{
	// The plugin is only ever connected to. Refusing connect closes every path to a socket of the host, by name, by file or abstract, whatever the filesystem rules say.
	unix.SYS_CONNECT,
	// Other processes.
	unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_KCMP, unix.SYS_PIDFD_GETFD, unix.SYS_PROCESS_MADVISE, unix.SYS_MOVE_PAGES, unix.SYS_MIGRATE_PAGES,
	// Leaving the process group the host stops the plugin by.
	unix.SYS_SETSID, unix.SYS_SETPGID,
	// The filesystem tree and namespaces.
	unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_CHROOT, unix.SYS_MOVE_MOUNT, unix.SYS_OPEN_TREE, unix.SYS_FSOPEN, unix.SYS_FSCONFIG, unix.SYS_FSMOUNT, unix.SYS_FSPICK, unix.SYS_MOUNT_SETATTR, unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_NAME_TO_HANDLE_AT,
	// Kernel interfaces a plugin has no use for.
	unix.SYS_BPF, unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER, unix.SYS_PERF_EVENT_OPEN, unix.SYS_USERFAULTFD, unix.SYS_KEXEC_LOAD, unix.SYS_KEXEC_FILE_LOAD, unix.SYS_INIT_MODULE, unix.SYS_FINIT_MODULE, unix.SYS_DELETE_MODULE, unix.SYS_SWAPON, unix.SYS_SWAPOFF, unix.SYS_REBOOT, unix.SYS_ACCT, unix.SYS_QUOTACTL, unix.SYS_SYSLOG, unix.SYS_VHANGUP,
	// The machine's clock and name.
	unix.SYS_SETTIMEOFDAY, unix.SYS_CLOCK_SETTIME, unix.SYS_CLOCK_ADJTIME, unix.SYS_ADJTIMEX, unix.SYS_SETHOSTNAME, unix.SYS_SETDOMAINNAME,
	// Watching files and directories, which needs only the right to look a path up, so it would show activity in directories of the host's the plugin cannot open.
	unix.SYS_INOTIFY_ADD_WATCH, unix.SYS_FANOTIFY_INIT, unix.SYS_FANOTIFY_MARK,
	// System V IPC objects outlive the process that made them and hold memory the plugin's limits do not count.
	unix.SYS_SHMGET, unix.SYS_SEMGET, unix.SYS_MSGGET,
}

// metadataSyscalls change the mode, owner, times, extended attributes or inode flags of a file. Landlock does not cover them, so where the plugin shares the host's filesystem they are refused: they would reach any file of the host's user the plugin can name. Inside its own filesystem they reach only its scratch directory and the paths granted to it, which are mounted read-only unless granted for writing.
var metadataSyscalls = append([]uintptr{
	unix.SYS_FCHMOD, unix.SYS_FCHMODAT, unix.SYS_FCHMODAT2, unix.SYS_FCHOWN, unix.SYS_FCHOWNAT, unix.SYS_UTIMENSAT,
	unix.SYS_SETXATTR, unix.SYS_LSETXATTR, unix.SYS_FSETXATTR, unix.SYS_SETXATTRAT, unix.SYS_REMOVEXATTR, unix.SYS_LREMOVEXATTR, unix.SYS_FREMOVEXATTR, unix.SYS_REMOVEXATTRAT,
	unix.SYS_FILE_SETATTR,
}, legacyMetadataSyscalls...)

// metadataIoctls are the ioctl requests that change a file's inode flags or extended flags, refused with metadataSyscalls since they work on a file opened only for reading. The system package does not name them; the 32-bit form of the flags request is refused too, in case a filesystem takes it from a 64-bit program.
var metadataIoctls = []uint32{
	0x40086602, // FS_IOC_SETFLAGS
	0x40046602, // FS_IOC32_SETFLAGS
	0x401c5820, // FS_IOC_FSSETXATTR
}

// signalSyscalls are refused as well when nothing else keeps the plugin's signals inside its sandbox; see buildFilter.
var signalSyscalls = []uintptr{unix.SYS_TKILL, unix.SYS_PIDFD_OPEN}

// fioSetOwn is FIOSETOWN, which the system package does not name: like fcntl's F_SETOWN it makes a process the owner of a file, which the kernel signals when the file is ready.
const fioSetOwn = 0x8901

// Whom setpriority and ioprio_set act on: every process of a user is never the plugin's own.
const (
	prioUser      = 2
	ioprioWhoUser = 3
)

// filterOptions are what the filter is built for.
type filterOptions struct {
	// self is the process id of the plugin's first process, which leads its process group.
	self int
	// confineSignals limits the plugin's signals to itself and its own process group, for kernels where neither a PID namespace nor Landlock keeps them in. It costs child processes the ability to signal each other by process id.
	confineSignals bool
	// sharedFilesystem is set where the plugin sees the host's filesystem, held only by Landlock.
	sharedFilesystem bool
}

// block is the check of one system call's arguments. Its instructions jump to labelAllow or labelDeny, which the assembler places after them.
type block struct {
	nr   uintptr
	body []step
}

const (
	labelAllow = iota
	labelDeny
)

// step is one instruction of a block, with the label it jumps to when its test holds; ops without a test set label to -1.
type step struct {
	ins   bpf.Instruction
	label int
}

func loadArg(index uint32) step {
	return step{ins: bpf.LoadAbsolute{Off: seccompArgs + 8*index, Size: 4}, label: -1}
}

func mask(value uint32) step {
	return step{ins: bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: value}, label: -1}
}

func ifEqual(value uint32, label int) step {
	return step{ins: bpf.JumpIf{Cond: bpf.JumpEqual, Val: value}, label: label}
}

func ifAnyBit(value uint32, label int) step {
	return step{ins: bpf.JumpIf{Cond: bpf.JumpBitsSet, Val: value}, label: label}
}

func jump(label int) step {
	return step{ins: bpf.Jump{}, label: label}
}

// assemble lays a block out as: skip unless the call is nr, the body, return allow, return deny.
func (b block) assemble(deny uint32) []bpf.Instruction {
	out := make([]bpf.Instruction, 0, len(b.body)+3)
	out = append(out, bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: uint32(b.nr), SkipTrue: uint8(len(b.body) + 2)}) //nolint:gosec // G115: system call numbers and block sizes are small constants
	allowAt := len(b.body)
	for i, s := range b.body {
		to := allowAt
		if s.label == labelDeny {
			to = allowAt + 1
		}
		skip := to - i - 1
		switch ins := s.ins.(type) {
		case bpf.JumpIf:
			ins.SkipTrue = uint8(skip) //nolint:gosec // G115: a block holds a handful of instructions
			out = append(out, ins)
		case bpf.Jump:
			ins.Skip = uint32(skip) //nolint:gosec // G115: a block holds a handful of instructions
			out = append(out, ins)
		default:
			out = append(out, s.ins)
		}
	}
	return append(out, bpf.RetConstant{Val: retAllow}, bpf.RetConstant{Val: deny})
}

// buildFilter returns the filter for opts.
func buildFilter(opts filterOptions) []bpf.Instruction {
	eperm, enosys := retErrno(unix.EPERM), retErrno(unix.ENOSYS)
	program := []bpf.Instruction{
		// A call made through another architecture's entry point would be judged by the wrong numbers, so there are none.
		bpf.LoadAbsolute{Off: seccompArch, Size: 4},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: auditArch, SkipTrue: 1},
		bpf.RetConstant{Val: retKill},
		bpf.LoadAbsolute{Off: seccompNr, Size: 4},
	}
	program = append(program, archPrelude(enosys)...)

	denied := append([]uintptr{}, deniedSyscalls...)
	if opts.confineSignals {
		denied = append(denied, signalSyscalls...)
	}
	if opts.sharedFilesystem {
		denied = append(denied, metadataSyscalls...)
	}
	for _, nr := range denied {
		program = append(program,
			bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: uint32(nr), SkipTrue: 1}, //nolint:gosec // G115: a system call number
			bpf.RetConstant{Val: eperm},
		)
	}
	// clone3 hides its flags behind a pointer the filter cannot follow. Answering that it does not exist makes every C library fall back to clone, whose flags are checked below.
	program = append(program,
		bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: uint32(unix.SYS_CLONE3), SkipTrue: 1},
		bpf.RetConstant{Val: enosys},
	)

	selfPID := uint32(opts.self) //nolint:gosec // G115: a process id
	// The plugin's own process, named by 0 or by its id.
	ownProcess := func(arg uint32) []step {
		return []step{loadArg(arg), ifEqual(0, labelAllow), ifEqual(selfPID, labelAllow), jump(labelDeny)}
	}
	ioctlDenied := []uint32{unix.TIOCSTI, unix.TIOCLINUX}
	if opts.confineSignals {
		ioctlDenied = append(ioctlDenied, fioSetOwn, unix.SIOCSPGRP)
	}
	if opts.sharedFilesystem {
		ioctlDenied = append(ioctlDenied, metadataIoctls...)
	}
	ioctlBody := []step{loadArg(1)}
	for _, request := range ioctlDenied {
		ioctlBody = append(ioctlBody, ifEqual(request, labelDeny))
	}
	ioctlBody = append(ioctlBody, jump(labelAllow))

	blocks := []block{
		// Sockets: Unix stream and sequenced-packet sockets only. A datagram socket could send to a socket of the host without connecting.
		{nr: unix.SYS_SOCKET, body: []step{
			loadArg(0), ifEqual(unix.AF_UNIX, labelDeny).negate(),
			loadArg(1), mask(0xf), ifEqual(unix.SOCK_STREAM, labelAllow), ifEqual(unix.SOCK_SEQPACKET, labelAllow),
			jump(labelDeny),
		}},
		{nr: unix.SYS_SOCKETPAIR, body: []step{loadArg(0), ifEqual(unix.AF_UNIX, labelAllow), jump(labelDeny)}},
		// Threads and processes, but no new namespaces.
		{nr: unix.SYS_CLONE, body: []step{loadArg(0), ifAnyBit(namespaceFlags, labelDeny), jump(labelAllow)}},
		// No typing into a terminal, without other confinement of signals no making another process the owner of a file, and on the host's filesystem no changing a file's inode flags.
		{nr: unix.SYS_IOCTL, body: ioctlBody},
		// Only the default execution domain, or asking what it is.
		{nr: unix.SYS_PERSONALITY, body: []step{loadArg(0), ifEqual(0, labelAllow), ifEqual(0xffffffff, labelAllow), jump(labelDeny)}},
		// Limits, scheduling and priority of the plugin's own process only: those of another, such as a CPU time limit set on the Marmot server, would reach outside the sandbox.
		{nr: unix.SYS_PRLIMIT64, body: ownProcess(0)},
		{nr: unix.SYS_SCHED_SETAFFINITY, body: ownProcess(0)},
		{nr: unix.SYS_SCHED_SETSCHEDULER, body: ownProcess(0)},
		{nr: unix.SYS_SCHED_SETPARAM, body: ownProcess(0)},
		{nr: unix.SYS_SCHED_SETATTR, body: ownProcess(0)},
		// Its own process or process group, never every process of the user.
		{nr: unix.SYS_SETPRIORITY, body: append([]step{loadArg(0), ifEqual(prioUser, labelDeny)}, ownProcess(1)...)},
		{nr: unix.SYS_GETPRIORITY, body: append([]step{loadArg(0), ifEqual(prioUser, labelDeny)}, ownProcess(1)...)},
		{nr: unix.SYS_IOPRIO_SET, body: append([]step{loadArg(0), ifEqual(ioprioWhoUser, labelDeny)}, ownProcess(1)...)},
	}
	if opts.confineSignals {
		for _, nr := range []uintptr{unix.SYS_KILL, unix.SYS_RT_SIGQUEUEINFO} {
			blocks = append(blocks, block{nr: nr, body: []step{loadArg(0), ifEqual(selfPID, labelAllow), ifEqual(0, labelAllow), jump(labelDeny)}})
		}
		for _, nr := range []uintptr{unix.SYS_TGKILL, unix.SYS_RT_TGSIGQUEUEINFO} {
			blocks = append(blocks, block{nr: nr, body: []step{loadArg(0), ifEqual(selfPID, labelAllow), jump(labelDeny)}})
		}
		// The kernel signals the owner of a file when it is ready, so the owner may be only the plugin itself, and the signal it sends is not the plugin's to choose.
		blocks = append(blocks, block{nr: unix.SYS_FCNTL, body: []step{
			loadArg(1), ifEqual(unix.F_SETSIG, labelDeny), ifEqual(unix.F_SETOWN_EX, labelDeny), ifEqual(unix.F_SETOWN, labelAllow).negate(),
			loadArg(2), ifEqual(0, labelAllow), ifEqual(selfPID, labelAllow), jump(labelDeny),
		}})
	}
	for _, b := range blocks {
		program = append(program, b.assemble(eperm)...)
	}
	return append(program, bpf.RetConstant{Val: retAllow})
}

// negate turns "jump when equal" into "jump when not equal".
func (s step) negate() step {
	if ins, ok := s.ins.(bpf.JumpIf); ok && ins.Cond == bpf.JumpEqual {
		ins.Cond = bpf.JumpNotEqual
		s.ins = ins
	}
	return s
}

// loadFilter installs the filter on every thread of this process.
func loadFilter(program []bpf.Instruction) error {
	raw, err := bpf.Assemble(program)
	if err != nil {
		return fmt.Errorf("assembling the seccomp filter: %w", err)
	}
	filter := make([]unix.SockFilter, len(raw))
	for i, ins := range raw {
		filter[i] = unix.SockFilter{Code: ins.Op, Jt: ins.Jt, Jf: ins.Jf, K: ins.K}
	}
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]} //nolint:gosec // G115: the filter is a few hundred instructions
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("setting no_new_privs: %w", err)
	}
	tid, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog))) //nolint:gosec // G103: the seccomp system call takes a pointer to the program
	if errno != 0 {
		return fmt.Errorf("installing the seccomp filter: %w", errno)
	}
	if tid != 0 {
		return fmt.Errorf("installing the seccomp filter: thread %d could not take it", tid)
	}
	return nil
}
