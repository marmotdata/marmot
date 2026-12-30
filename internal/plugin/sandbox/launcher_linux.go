//go:build amd64 || arm64

package sandbox

import (
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsyscall "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

// IsLauncher reports whether this process was started as the launcher of a confined plugin, or as the check that runs inside one.
func IsLauncher(args []string) bool {
	return len(args) > 1 && (args[1] == LauncherArg || args[1] == checkArg)
}

// RunLauncher is the whole life of a launcher process: it confines itself as the host asked and then becomes the plugin. It never returns.
func RunLauncher() {
	if len(os.Args) > 1 && os.Args[1] == checkArg {
		runCheck()
	}
	// Capabilities, no_new_privs and the final exec belong to one thread, so everything runs on this one.
	runtime.LockOSThread()
	err := launch()
	fmt.Fprintln(os.Stderr, launcherPrefix+err.Error())
	os.Exit(126)
}

// libraryDirs hold the dynamic loader and the system's shared libraries. A plugin linked against them may read and run what is there; they hold no secrets.
var libraryDirs = []string{"/lib", "/lib64", "/usr/lib", "/usr/lib64", "/usr/local/lib"}

// libraryFiles are single files the dynamic loader reads.
var libraryFiles = []string{"/etc/ld.so.cache"}

// devices are the device files a confined plugin keeps.
var readDevices = []string{"/dev/zero", "/dev/random", "/dev/urandom"}

const nullDevice = "/dev/null"

// Landlock access sets.
const (
	accessReadFile  = landlock.AccessFSSet(llsyscall.AccessFSReadFile)
	accessReadDir   = accessReadFile | landlock.AccessFSSet(llsyscall.AccessFSReadDir)
	accessWriteFile = accessReadFile | landlock.AccessFSSet(llsyscall.AccessFSWriteFile|llsyscall.AccessFSTruncate)
	accessWriteDir  = accessReadDir | accessWriteFile | landlock.AccessFSSet(llsyscall.AccessFSRemoveDir|llsyscall.AccessFSRemoveFile|llsyscall.AccessFSMakeDir|llsyscall.AccessFSMakeReg|llsyscall.AccessFSMakeSym)
	accessLoader    = accessReadFile | landlock.AccessFSSet(llsyscall.AccessFSExecute)
	accessScratch   = accessWriteDir | landlock.AccessFSSet(llsyscall.AccessFSMakeSock|llsyscall.AccessFSMakeFifo)
)

func launch() error {
	raw, err := io.ReadAll(io.LimitReader(os.NewFile(configFD, "config"), 1<<20))
	if err != nil {
		return fmt.Errorf("reading the launch configuration: %w", err)
	}
	var cfg launcherConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("reading the launch configuration: %w", err)
	}
	if cfg.JoinCgroup {
		// Before anything of the plugin's runs, so all of it is held by the cgroup; writing 0 moves the writer with every one of its threads.
		if _, err := unix.Write(cgroupFD, []byte("0")); err != nil {
			return fmt.Errorf("joining the plugin's cgroup: %w", err)
		}
		_ = unix.Close(cgroupFD)
	}
	abi, _ := llsyscall.LandlockGetABIVersion()
	if abi < 1 {
		return errors.New("this kernel has no Landlock, which the plugin sandbox needs (Linux 5.13 or later with Landlock enabled)")
	}

	// The plugin never reads the host's terminal or whatever else its standard input was.
	null, err := unix.Open(nullDevice, unix.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("opening %s: %w", nullDevice, err)
	}
	if err := unix.Dup3(null, 0, 0); err != nil {
		return fmt.Errorf("replacing standard input: %w", err)
	}
	_ = unix.Close(null)

	// If memory runs out, the kernel takes the plugin before it takes Marmot.
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0o600)

	if cfg.Level == LevelNamespaces {
		if err := mapUser(cfg.UID, cfg.GID); err != nil {
			return err
		}
		if err := buildRoot(cfg); err != nil {
			return err
		}
	}
	if err := unix.Chdir(cfg.Scratch); err != nil {
		return fmt.Errorf("entering the scratch directory: %w", err)
	}
	unix.Umask(0o077)
	if err := setLimits(cfg); err != nil {
		return err
	}
	dropCapabilities()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("setting no_new_privs: %w", err)
	}
	if err := restrictFiles(cfg); err != nil {
		return err
	}

	// Every descriptor but the standard three closes when the plugin starts, the binary's own included.
	if err := unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return fmt.Errorf("closing inherited file descriptors: %w", err)
	}

	// The kernel ends the plugin when Marmot dies, however it dies. It is asked for last, as a change of user or capabilities clears it.
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return fmt.Errorf("tying the plugin to Marmot: %w", err)
	}

	// Inside a PID namespace no other process is visible, and from Landlock 6 the kernel keeps signals inside the sandbox. Without either the filter does it.
	opts := filterOptions{self: os.Getpid(), confineSignals: cfg.Level != LevelNamespaces && abi < 6, sharedFilesystem: cfg.Level != LevelNamespaces}
	if err := loadFilter(buildFilter(opts)); err != nil {
		return err
	}

	args := append([]string{cfg.Name}, cfg.Args...)
	return execFD(binaryFD, args, filterEnv(os.Environ()))
}

// mapUser gives this process's new user namespace its one user and group, the ones it already runs as. Setting groups is given up first, without which the kernel takes no group map from an unprivileged process.
func mapUser(uid, gid int) error {
	for _, step := range []struct{ file, content string }{
		{"uid_map", fmt.Sprintf("%d %d 1\n", uid, uid)},
		{"setgroups", "deny"},
		{"gid_map", fmt.Sprintf("%d %d 1\n", gid, gid)},
	} {
		if err := os.WriteFile("/proc/self/"+step.file, []byte(step.content), 0); err != nil {
			return fmt.Errorf("mapping the plugin's user: %w", err)
		}
	}
	return nil
}

// execFD replaces this process with the program open on fd. Running the descriptor and not a path means the bytes that run are the ones the host hashed.
func execFD(fd int, args, env []string) error {
	argv, err := syscall.SlicePtrFromStrings(args)
	if err != nil {
		return err
	}
	envv, err := syscall.SlicePtrFromStrings(env)
	if err != nil {
		return err
	}
	empty, _ := unix.BytePtrFromString("")
	_, _, errno := unix.Syscall6(unix.SYS_EXECVEAT, uintptr(fd), uintptr(unsafe.Pointer(empty)), uintptr(unsafe.Pointer(&argv[0])), uintptr(unsafe.Pointer(&envv[0])), unix.AT_EMPTY_PATH, 0) //nolint:gosec // G103: execveat takes pointers to its arguments
	return fmt.Errorf("starting the plugin binary: %w", errno)
}

// tasksCount is what measureTasks and the process that counts for it share.
type tasksCount struct {
	limit unix.Rlimit
	// tasks is the count, or 0 while it is not known.
	tasks uint64
}

// measureTasks finds how many processes and threads the kernel counts for this user, which nothing reports and which is more than /proc shows. A process of its own finds it out by lowering its limit, never this one: under a lowered limit Go cannot start a thread, and it ends a process in which it needs one.
func measureTasks() (uint64, error) {
	shared, err := unix.Mmap(-1, 0, int(unsafe.Sizeof(tasksCount{})), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED|unix.MAP_ANONYMOUS)
	if err != nil {
		return 0, err
	}
	defer func() { _ = unix.Munmap(shared) }()
	count := (*tasksCount)(unsafe.Pointer(&shared[0])) //nolint:gosec // G103: the mapping has the size of the struct and starts on a page
	// Again if the count was cut short or cannot be right, as when many processes started or ended meanwhile. Without one the plugin does not start, as its limit would be a guess.
	for try := range 20 {
		if try > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if err := unix.Getrlimit(unix.RLIMIT_NPROC, &count.limit); err != nil {
			return 0, err
		}
		pid, errno := startCounting(count)
		if errno != 0 {
			err = fmt.Errorf("starting a process to count them: %w", errno)
			continue
		}
		var status unix.WaitStatus
		for {
			if _, err = unix.Wait4(pid, &status, 0, nil); !errors.Is(err, unix.EINTR) {
				break
			}
		}
		if err == nil && status.Exited() && count.tasks > 0 {
			return count.tasks, nil
		}
		err = errors.New("this user is already at its process limit, or its processes could not be counted")
	}
	return 0, err
}

// countMargin is how far off a count may be, well within processSlack.
const countMargin = 256

// startCounting starts the process that counts. It is a copy of this thread alone, in which nothing of Go's runtime runs: it may only make raw system calls, those of syscall as unix wraps them once more, and may neither allocate nor grow its stack.
//
//go:noinline
//go:norace
//go:nosplit
func startCounting(count *tasksCount) (int, unix.Errno) {
	pid, _, errno := syscall.RawSyscall6(unix.SYS_CLONE, uintptr(unix.SIGCHLD), 0, 0, 0, 0, 0)
	if errno != 0 || pid != 0 {
		return int(pid), errno //nolint:gosec // G115: a process id
	}
	// It holds the plugin's output open, so it may not outlive the launcher, for instance when it was stopped.
	_, _, _ = syscall.RawSyscall6(unix.SYS_PRCTL, unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0, 0)
	low, high := uint64(0), uint64(1<<22)
	if count.limit.Max < high {
		high = count.limit.Max
	}
	if canFork(count, high) {
		for high-low > 1 {
			if middle := low + (high-low)/2; canFork(count, middle) {
				high = middle
			} else {
				low = middle
			}
		}
		// A start also fails while the cgroup is full, which would make the count far too high, so what was found is tried on both sides. The user's other processes may come and go meanwhile.
		above := high + countMargin
		if above > count.limit.Max {
			above = count.limit.Max
		}
		if canFork(count, above) && (high <= countMargin || !canFork(count, high-countMargin)) && canFork(count, above) {
			// The process that counts is one of those it counted. No other number may come out as 0, which means not known.
			if high > 1 {
				high--
			}
			count.tasks = high
		}
	}
	for {
		_, _, _ = syscall.RawSyscall6(unix.SYS_EXIT_GROUP, 0, 0, 0, 0, 0, 0)
	}
}

// canFork reports whether this process can start another one under limit. It runs in the process that counts, so what is said there holds here.
//
//go:norace
//go:nosplit
func canFork(count *tasksCount, limit uint64) bool {
	count.limit.Cur = limit
	if _, _, errno := syscall.RawSyscall6(unix.SYS_PRLIMIT64, 0, unix.RLIMIT_NPROC, uintptr(unsafe.Pointer(&count.limit)), 0, 0, 0); errno != 0 { //nolint:gosec // G103: prlimit takes a pointer to the limit
		return false
	}
	// It sends no signal when it ends, as Go's handler must not run here.
	pid, _, errno := syscall.RawSyscall6(unix.SYS_CLONE, 0, 0, 0, 0, 0, 0)
	if errno != 0 {
		return false
	}
	for pid == 0 {
		_, _, _ = syscall.RawSyscall6(unix.SYS_EXIT_GROUP, 0, 0, 0, 0, 0, 0)
	}
	for {
		if _, _, errno := syscall.RawSyscall6(unix.SYS_WAIT4, pid, 0, unix.WALL, 0, 0, 0); errno != unix.EINTR {
			return true
		}
	}
}

// dataLimit is the cap on the plugin's data segment for a memory limit: twice the limit plus dataReserve, so it never stops a plugin the cgroup or the watchdog would let run, and only stops one that grows faster than the watchdog looks where neither holds it. Address space is not capped, because a Go binary reserves far more of it than it uses.
func dataLimit(memory uint64) uint64 {
	if memory > (^uint64(0)-dataReserve)/2 {
		return ^uint64(0)
	}
	return 2*memory + dataReserve
}

// dataReserve is the room the data segment cap leaves for memory a program maps writable but never uses, which the kernel counts against the cap and the watchdog does not count as memory. A Go program maps about 85MiB of it before it allocates anything, most of it a buffer of the FIPS random number generator and an index of its heap; the launcher, which is Marmot's own binary, maps more, and a C library maps a stack for each thread. Without it a launcher or a plugin far below a small memory limit dies at the cap and is reported as over the limit.
const dataReserve = 512 << 20

func setLimits(cfg launcherConfig) error {
	limits := cfg.Limits.withDefaults()
	if cfg.Level != LevelNamespaces {
		// Outside a user namespace the process limit counts everything this user runs, so the cap is set above that; the host's watchdog holds the plugin to its own number.
		running, err := measureTasks()
		if err != nil {
			return fmt.Errorf("counting the processes this user runs, which the plugin's own limit is added to: %w", err)
		}
		limits.Processes += running + processSlack
	}
	set := func(name string, resource int, value uint64) error {
		if err := unix.Setrlimit(resource, &unix.Rlimit{Cur: value, Max: value}); err != nil {
			return fmt.Errorf("setting the %s limit: %w", name, err)
		}
		return nil
	}
	steps := []struct {
		name     string
		resource int
		value    uint64
	}{
		{"core dump", unix.RLIMIT_CORE, 0},
		{"file size", unix.RLIMIT_FSIZE, uint64(limits.ScratchBytes)}, //nolint:gosec // G115: withDefaults makes it positive
		{"open files", unix.RLIMIT_NOFILE, limits.OpenFiles},
		{"locked memory", unix.RLIMIT_MEMLOCK, 0},
		{"message queue", unix.RLIMIT_MSGQUEUE, 0},
		{"process", unix.RLIMIT_NPROC, limits.Processes},
	}
	if limits.MemoryBytes > 0 {
		steps = append(steps, struct {
			name     string
			resource int
			value    uint64
		}{"data segment", unix.RLIMIT_DATA, dataLimit(limits.MemoryBytes)})
	}
	for _, step := range steps {
		if err := set(step.name, step.resource, step.value); err != nil {
			return err
		}
	}
	return nil
}

// dropCapabilities leaves this thread, and so the plugin, with no capability in any set. Failures are ignored: a process that had none to begin with cannot drop them, and has none.
func dropCapabilities() {
	_ = unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0)
	for capability := 0; capability <= 63; capability++ {
		_ = unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(capability), 0, 0, 0)
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	_ = unix.Capset(&header, &data[0])
}

// restrictFiles applies the Landlock rules: nothing on the filesystem but the system's libraries, a few device files, the scratch directory and the paths granted for this run. From the versions of Landlock that can, it also refuses TCP and UDP, sockets of processes outside the sandbox and signals to them. The loader and the granted paths are opened first, without following any link, and their rules are made from those descriptors, so a path swapped for a link meanwhile grants nothing else.
func restrictFiles(cfg launcherConfig) error {
	var opened []int
	defer func() {
		for _, fd := range opened {
			_ = unix.Close(fd)
		}
	}()
	byFD := func(fd int) string {
		opened = append(opened, fd)
		return "/proc/self/fd/" + strconv.Itoa(fd)
	}
	rules := []landlock.Rule{
		landlock.PathAccess(accessReadDir, libraryDirs...).IgnoreIfMissing(),
		landlock.PathAccess(accessReadFile, append(append([]string{}, libraryFiles...), readDevices...)...).IgnoreIfMissing(),
		landlock.PathAccess(accessWriteFile, nullDevice).IgnoreIfMissing(),
		landlock.PathAccess(accessScratch, cfg.Scratch),
	}
	// The only file on disk the plugin may execute is the loader its own binary names, which the kernel runs to start a dynamically linked program. Libraries are mapped, not executed, so reading them is enough, and no other program on the machine can be started.
	if loader := loaderOf(binaryFD); loader != "" {
		fd, err := openLoader(loader)
		if err != nil {
			return err
		}
		if fd >= 0 {
			rules = append(rules, landlock.PathAccess(accessLoader, byFD(fd)))
		}
	}
	for _, grant := range cfg.Files {
		access := accessReadFile
		switch {
		case grant.Dir && grant.Write:
			access = accessWriteDir
		case grant.Dir:
			access = accessReadDir
		case grant.Write:
			access = accessWriteFile
		}
		// Opened here, as the user the plugin runs as, so a path that user cannot reach is reported in words and not as a failed rule.
		fd, err := openGrant(grant)
		if err != nil {
			if errors.Is(err, unix.EACCES) && os.Geteuid() == nobodyID {
				return fmt.Errorf("the plugin cannot open %s (%w). Marmot runs as root, so the plugin runs as the user nobody (%d): make the path reachable by that user, or run Marmot as an unprivileged user", grant.Path, err, nobodyID)
			}
			return fmt.Errorf("the plugin cannot open %s: %w", grant.Path, err)
		}
		rules = append(rules, landlock.PathAccess(access, byFD(fd)))
	}
	if err := landlock.V11.BestEffort().Restrict(rules...); err != nil {
		return fmt.Errorf("applying the Landlock rules: %w", err)
	}
	return nil
}

// errLink is the refusal of a path with a link in it where none may be.
var errLink = errors.New("it now goes through a link, which it did not when it was approved; run the pipeline again so the path is checked afresh")

// openExact opens path as a bare reference, one name at a time and following no link on the way, so what it opens is the file at exactly that path.
func openExact(path string) (int, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return -1, fmt.Errorf("%s is not a clean absolute path", path)
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, name := range strings.Split(path, "/") {
		if name == "" {
			continue
		}
		next, err := unix.Openat(fd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if err != nil {
			return -1, err
		}
		var stat unix.Stat_t
		if err := unix.Fstat(next, &stat); err != nil {
			_ = unix.Close(next)
			return -1, err
		}
		if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
			_ = unix.Close(next)
			return -1, errLink
		}
		fd = next
	}
	return fd, nil
}

// openGrant opens a granted path exactly and checks it is still the kind of file it was approved as.
func openGrant(grant FileGrant) (int, error) {
	fd, err := openExact(grant.Path)
	if err != nil {
		return -1, err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	kind := stat.Mode & unix.S_IFMT
	switch {
	case grant.Dir && kind != unix.S_IFDIR:
		_ = unix.Close(fd)
		return -1, errors.New("it is no longer a directory; run the pipeline again so the path is checked afresh")
	case !grant.Dir && kind != unix.S_IFREG:
		_ = unix.Close(fd)
		return -1, errors.New("it is no longer a regular file; run the pipeline again so the path is checked afresh")
	}
	return fd, nil
}

// openLoader opens the program interpreter a plugin's binary names, once it is shown to be a regular file in the system's library directories, or returns -1 when there is no such file, which the kernel will then fail to start. A binary may name any path, so one outside the library directories is refused: it would let the plugin read or run a file of its choosing.
func openLoader(path string) (int, error) {
	outside := fmt.Errorf("the plugin binary names %s as its program interpreter, which is not in the system's library directories (%s)", path, strings.Join(libraryDirs, ", "))
	inLibraries := func(path string, resolve bool) bool {
		for _, dir := range libraryDirs {
			if resolve {
				real, err := filepath.EvalSymlinks(dir)
				if err != nil {
					continue
				}
				dir = real
			}
			if within(path, dir) {
				return true
			}
		}
		return false
	}
	// Both the path the binary names and the file it leads to must be in the library directories.
	if !inLibraries(filepath.Clean(path), false) {
		return -1, outside
	}
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return -1, nil
	}
	if err != nil {
		return -1, fmt.Errorf("finding the program interpreter %s: %w", path, err)
	}
	if !inLibraries(resolved, true) {
		return -1, outside
	}
	fd, err := openExact(resolved)
	if err != nil {
		return -1, fmt.Errorf("opening the program interpreter %s: %w", path, err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("the program interpreter %s is not a regular file", path)
	}
	return fd, nil
}

// loaderOf returns the program interpreter the ELF binary open on fd asks for, or "" when it is statically linked.
func loaderOf(fd int) string {
	file, err := elf.NewFile(io.NewSectionReader(fdReader(fd), 0, 1<<62))
	if err != nil {
		return ""
	}
	for _, prog := range file.Progs {
		if prog.Type != elf.PT_INTERP || prog.Filesz > 4096 {
			continue
		}
		name := make([]byte, prog.Filesz)
		if _, err := prog.ReadAt(name, 0); err != nil {
			return ""
		}
		path := strings.TrimRight(string(name), "\x00")
		if !filepath.IsAbs(path) {
			return ""
		}
		return path
	}
	return ""
}

// fdReader reads a descriptor at offsets without taking ownership of it.
type fdReader int

func (fd fdReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := unix.Pread(int(fd), p, off)
	if err == nil && n < len(p) {
		err = io.EOF
	}
	return max(n, 0), err
}

// buildRoot gives the plugin a filesystem of its own: an empty root holding only the system's libraries, a few device files, a fresh /proc, its scratch directory and the paths granted for this run, each at the path it has on the host.
func buildRoot(cfg launcherConfig) error {
	fail := func(what string, err error) error {
		return fmt.Errorf("building the plugin's filesystem (%s): %w", what, err)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fail("making mounts private", err)
	}
	root := cfg.Root
	if err := unix.Mount("tmpfs", root, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=1m,mode=755"); err != nil {
		return fail("mounting the root", err)
	}
	for _, dir := range libraryDirs {
		info, err := os.Lstat(dir)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// A merged /usr keeps /lib as a link; the link is copied and what it points at is mounted in its own turn.
			if link, err := os.Readlink(dir); err == nil {
				_ = os.MkdirAll(filepath.Dir(root+dir), 0o755) //nolint:gosec // G301: system directories of the plugin's own root
				_ = os.Symlink(link, root+dir)
			}
			continue
		}
		if !info.IsDir() {
			continue
		}
		if err := bind(dir, root+dir, true, false); err != nil {
			return fail("mounting "+dir, err)
		}
	}
	for _, file := range libraryFiles {
		if _, err := os.Stat(file); err == nil {
			if err := bind(file, root+file, false, false); err != nil {
				return fail("mounting "+file, err)
			}
		}
	}
	for _, device := range append([]string{nullDevice}, readDevices...) {
		if err := bind(device, root+device, false, true); err != nil {
			return fail("mounting "+device, err)
		}
	}
	if err := os.MkdirAll(root+"/proc", 0o555); err != nil { //nolint:gosec // G301: a mount point
		return fail("creating /proc", err)
	}
	if err := unix.Mount("proc", root+"/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fail("mounting /proc", err)
	}
	if err := bind(cfg.Scratch, root+cfg.Scratch, true, true); err != nil {
		return fail("mounting the scratch directory", err)
	}
	for _, grant := range cfg.Files {
		// Mounted from a descriptor opened without following links, so a path swapped for a link meanwhile mounts nothing else.
		fd, err := openGrant(grant)
		if err != nil {
			return fail("opening "+grant.Path, err)
		}
		err = bind("/proc/self/fd/"+strconv.Itoa(fd), root+grant.Path, grant.Dir, grant.Write)
		_ = unix.Close(fd)
		if err != nil {
			return fail("mounting "+grant.Path, err)
		}
	}

	if err := unix.Chdir(root); err != nil {
		return fail("entering the root", err)
	}
	if err := os.Mkdir(".host", 0o700); err != nil {
		return fail("preparing the switch", err)
	}
	if err := unix.PivotRoot(".", ".host"); err != nil {
		return fail("switching root", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return fail("entering the new root", err)
	}
	if err := unix.Unmount("/.host", unix.MNT_DETACH); err != nil {
		return fail("detaching the host's filesystem", err)
	}
	_ = os.Remove("/.host")
	if err := unix.Mount("", "/", "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return fail("making the root read-only", err)
	}
	_ = unix.Sethostname([]byte("plugin"))
	return nil
}

// bind mounts source at target, read-only unless writable, creating the target first.
func bind(source, target string, dir, writable bool) error {
	if dir {
		if err := os.MkdirAll(target, 0o755); err != nil { //nolint:gosec // G301: a mount point in the plugin's own root
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // G301: a mount point in the plugin's own root
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // G304: a mount point in the plugin's own root
		if err != nil {
			return err
		}
		_ = f.Close()
	}
	if err := unix.Mount(source, target, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return err
	}
	// A mount made from inside a user namespace keeps the restrictions of the one it copies, so they are read back and repeated.
	var stat unix.Statfs_t
	if err := unix.Statfs(target, &stat); err != nil {
		return err
	}
	flags := uintptr(unix.MS_REMOUNT | unix.MS_BIND | unix.MS_NOSUID)
	for st, ms := range map[int64]uintptr{
		unix.ST_RDONLY: unix.MS_RDONLY, unix.ST_NODEV: unix.MS_NODEV, unix.ST_NOEXEC: unix.MS_NOEXEC,
		unix.ST_NOATIME: unix.MS_NOATIME, unix.ST_NODIRATIME: unix.MS_NODIRATIME, unix.ST_RELATIME: unix.MS_RELATIME,
	} {
		if int64(stat.Flags)&st != 0 {
			flags |= ms
		}
	}
	if !writable {
		flags |= unix.MS_RDONLY
	}
	if err := unix.Mount("", target, "", flags, ""); err != nil {
		return fmt.Errorf("setting its options: %w", err)
	}
	return nil
}

// runCheck runs inside a sandbox the launcher built and reports whether it holds. It is what Probe starts in place of a plugin.
func runCheck() {
	var problems []string
	expectDenied := func(what string, err error) {
		if err == nil {
			problems = append(problems, what+" was allowed")
		}
	}
	_, err := os.ReadFile("/etc/passwd")
	expectDenied("reading /etc/passwd", err)
	if os.Getenv("HOME") == "" {
		problems = append(problems, "HOME is not set")
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	expectDenied("opening a TCP socket", err)
	if err == nil {
		_ = unix.Close(fd)
	}
	fd, err = unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	expectDenied("opening a UDP socket", err)
	if err == nil {
		_ = unix.Close(fd)
	}
	if fd, err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0); err != nil {
		problems = append(problems, "opening a Unix socket failed: "+err.Error())
	} else {
		err = unix.Connect(fd, &unix.SockaddrUnix{Name: "@marmot-sandbox-check"})
		if !errors.Is(err, unix.EPERM) {
			problems = append(problems, fmt.Sprintf("connect was not refused by the filter (%v)", err))
		}
		_ = unix.Close(fd)
	}
	expectDenied("making a user namespace", unix.Unshare(unix.CLONE_NEWUSER))
	for _, kv := range os.Environ() {
		if !keepEnv(kv) {
			problems = append(problems, "the environment holds "+strings.SplitN(kv, "=", 2)[0])
		}
	}
	if entries, err := os.ReadDir("/proc/self/fd"); err == nil {
		for _, entry := range entries {
			// The directory listing itself holds one descriptor.
			if n, _ := strconv.Atoi(entry.Name()); n > 3 {
				if target, err := os.Readlink("/proc/self/fd/" + entry.Name()); err == nil && (strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "/proc/") || strings.HasPrefix(target, "socket:")) {
					problems = append(problems, "an inherited file descriptor is open on "+target)
				}
			}
		}
	}
	probe := filepath.Join(os.Getenv("TMPDIR"), "check")
	if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil { //nolint:gosec // G703: a file in the scratch directory the host made
		problems = append(problems, "writing to the scratch directory failed: "+err.Error())
	}
	// A plugin needs threads; starting some shows the process limit leaves room for them.
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		// Unguarded: this is the launcher's own process
		go func() {
			runtime.LockOSThread()
			done <- struct{}{}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
	if len(problems) > 0 {
		fmt.Fprintln(os.Stderr, launcherPrefix+strings.Join(problems, "; "))
		os.Exit(1)
	}
	fmt.Println(checkOK)
	os.Exit(0)
}
