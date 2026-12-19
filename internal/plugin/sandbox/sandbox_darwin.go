package sandbox

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The macOS sandbox. A plugin runs under /usr/bin/sandbox-exec with a profile generated for the run: it starts from what Apple's system.sb grants every program so that it can start, takes back its network, writes, other programs and private files, and beyond that allows only running its own binary, its scratch directory, the paths granted for the run and listening on a Unix socket in the scratch directory, which is how the host reaches it. It has no outbound network of any kind. Its binary is copied under a name of its own for each launch, and every process of the plugin carries that name, which nothing inside the sandbox can change: the host finds and stops them by it, so a process that leaves the plugin's session and process group is still stopped with the plugin. sandbox-exec is deprecated by Apple but still shipped and still what browsers and build tools use; Probe runs a confined process and has it check its own confinement, so a macOS that drops or changes it refuses plugins and never runs one unconfined.

const sandboxExec = "/usr/bin/sandbox-exec"

// tempRoot is where each plugin's base directory is made, as a directory only this user can reach. The sticky bit of /private/tmp keeps other users from removing or renaming it, and the profile keeps the plugin from reading anything else there.
const tempRoot = "/private/tmp"

// baseRoot is the directory each plugin's base directory is made in.
func baseRoot() string { return tempRoot }

// maxSocketPath is the longest Unix socket path macOS takes, the terminating NUL left out.
const maxSocketPath = 103

var (
	probeOnce   sync.Once
	probeResult Status
)

// Probe reports whether the macOS sandbox works on this machine, by running a confined process that tries what a confined plugin must not be able to do. The result is kept for the life of the process.
func Probe() Status {
	probeOnce.Do(func() {
		if _, err := os.Stat(sandboxExec); err != nil {
			probeResult = Status{Level: LevelUnavailable, Reason: sandboxExec + " is missing on this version of macOS, so plugins cannot be confined here; " + DockerAdvice}
			return
		}
		if err := selfCheck(); err != nil {
			probeResult = Status{Level: LevelUnavailable, Reason: fmt.Sprintf("the plugin sandbox failed its self-test on this version of macOS (%v); %s", err, DockerAdvice)}
			return
		}
		probeResult = Status{Level: LevelSeatbelt, Reason: "macOS confines plugins with its own sandbox, under the user Marmot runs as", Resources: ResourcesWatchdog, ResourcesReason: "macOS has no cgroups, so Marmot counts a plugin's processes itself and its memory is held only by the soft limit given to its Go runtime"}
	})
	return probeResult
}

func selfCheck() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	launch, err := prepare(Spec{Binary: self}, []string{checkArg})
	if err != nil {
		return err
	}
	defer launch.Close()
	var stdout, stderr bytes.Buffer
	launch.Cmd.Stdout, launch.Cmd.Stderr = &stdout, &stderr
	if err := launch.Cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- launch.Cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		killGroup(launch.Cmd)
		err = errors.New("timed out")
	}
	if err == nil && strings.Contains(stdout.String(), checkOK) {
		return nil
	}
	return checkFailure(err, stderr.String())
}

// Prepare gets a plugin process ready to start under the macOS sandbox: it copies the binary to a private directory while checking its checksum, makes the scratch directory, writes the profile and returns the command for the plugin SDK to run.
func Prepare(spec Spec) (*Launch, error) {
	status := Probe()
	minimum := spec.Minimum
	if minimum == "" {
		minimum = LevelRestricted
	}
	if !status.Level.AtLeast(minimum) {
		if status.Level == LevelUnavailable {
			return nil, fmt.Errorf("%w: %s", ErrUnavailable, status.Reason)
		}
		return nil, fmt.Errorf("%w at the %s level this Marmot requires (plugins.community.sandbox.minimum): %s", ErrUnavailable, minimum, status.Reason)
	}
	if len(spec.SHA256) != sha256.Size {
		return nil, errors.New("a sandboxed plugin needs the sha256 checksum it was approved with")
	}
	return prepare(spec, nil)
}

func prepare(spec Spec, args []string) (launch *Launch, err error) {
	limits := spec.Limits.withDefaults()
	// Not under the per-user temporary directory: a path there is too long for the Unix socket the plugin listens on inside it, which macOS caps at 104 bytes.
	base, err := os.MkdirTemp(baseRoot(), basePrefix)
	if err != nil {
		return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
	}
	// The profile matches real paths.
	if base, err = filepath.EvalSymlinks(base); err != nil {
		return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
	}
	launch = &Launch{Level: LevelSeatbelt, Scratch: filepath.Join(base, "s"), base: base, limits: limits, capture: &lineCapture{}, stop: make(chan struct{}), maxGroup: int(limits.Processes)} //nolint:gosec // G115: a small count
	created := launch
	defer func() {
		if err != nil {
			created.Close()
		}
	}()
	binDir := filepath.Join(base, "bin")
	for _, dir := range []string{launch.Scratch, filepath.Join(launch.Scratch, "tmp"), binDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
		}
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, fmt.Errorf("naming the plugin's binary: %w", err)
	}
	// Short enough to be kept whole as the process name, which macOS cuts at sixteen characters.
	name := "mp-" + hex.EncodeToString(suffix[:])
	binary := filepath.Join(binDir, name)
	if err := privateCopy(spec.Binary, binary, spec.SHA256); err != nil {
		return nil, err
	}

	cfg := launcherConfig{Level: LevelSeatbelt, Name: "marmot-plugin", Args: args, Scratch: launch.Scratch, Binary: binary, Files: spec.Files, Limits: limits, Profile: seatbeltProfile(binary, launch.Scratch, spec.Files)}
	configPath := filepath.Join(base, "launch.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		return nil, fmt.Errorf("writing the launch configuration: %w", err)
	}
	var files [2]*os.File
	for i, path := range []string{os.DevNull, configPath} {
		if files[i], err = os.Open(path); err != nil { //nolint:gosec // G304: the null device and the configuration written above
			return nil, fmt.Errorf("opening the launch configuration: %w", err)
		}
		launch.files = append(launch.files, files[i])
	}

	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("finding the Marmot binary: %w", err)
	}
	// The launcher ignores the name; it rides on the command so the host can find the plugin's processes by it.
	cmd := exec.Command(self, LauncherArg, name) //nolint:gosec // G204: this very binary, with a fixed argument and a name made above
	cmd.Env = pluginEnv(launch.Scratch, limits)
	// The launcher reads its configuration from the second of these; the first only keeps the numbering the same as on Linux.
	cmd.ExtraFiles = files[:]
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	launch.Cmd = cmd
	go launch.watch()
	return launch, nil
}

// privateCopy copies the binary into a directory only this user can reach and checks the copy against the approved checksum. The plugin is run from the copy, so nothing done to the original afterwards changes what runs. A nil checksum skips the check, for the self-test that runs this very binary.
func privateCopy(source, target string, want []byte) error {
	in, err := os.Open(source) //nolint:gosec // G304: the plugin binary the host was asked to run
	if err != nil {
		return fmt.Errorf("opening the plugin binary: %w", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o500) //nolint:gosec // G302,G304: the plugin must be able to run its own copy
	if err != nil {
		return fmt.Errorf("copying the plugin binary: %w", err)
	}
	got, err := copyHashed(out, in, sha256.New())
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("copying the plugin binary: %w", err)
	}
	if want != nil && !bytes.Equal(got, want) {
		return fmt.Errorf("%w: %s has changed on disk since then", ErrBinaryChanged, source)
	}
	return nil
}

// systemReadPaths are system files a plugin may read beyond what system.sb grants: the time zone database, the ICU data and the rest of /System/Library. They are Apple's files and hold no secrets.
var systemReadPaths = []string{"/System/Library", "/private/var/db/timezone", "/usr/share/zoneinfo", "/usr/share/icu"}

// privateReadPaths hold other users' and this user's files, mounted volumes, the per-user and shared temporary directories and the system's configuration. Nothing under them may be read but the plugin's own binary, its scratch directory and the paths granted for the run, whatever system.sb allows.
var privateReadPaths = []string{"/Users", "/Volumes", "/private/var/folders", "/private/etc", tempRoot}

// deniedServices are the system's directory services, which list the machine's users and groups much as /etc/passwd does; system.sb lets a process reach them.
var deniedServices = []string{"com.apple.system.opendirectoryd.libinfo", "com.apple.system.opendirectoryd.membership", "com.apple.system.DirectoryService.libinfo_v1", "com.apple.system.DirectoryService.membership_v1"}

// sysctlReadable are the system values a plugin may read beyond what system.sb grants: the hardware, the processor's features and the system's version and name, which the Go runtime reads as a program starts. Values about other processes, such as their arguments and environment, are left out.
var sysctlReadable = []string{
	`(sysctl-name-prefix "hw.")`,
	`(sysctl-name-prefix "machdep.cpu.")`,
	`(sysctl-name-prefix "sysctl.proc_")`,
	`(sysctl-name "kern.ostype")`,
	`(sysctl-name "kern.osrelease")`,
	`(sysctl-name "kern.osrevision")`,
	`(sysctl-name "kern.osversion")`,
	`(sysctl-name "kern.osproductversion")`,
	`(sysctl-name "kern.osvariant_status")`,
	`(sysctl-name "kern.version")`,
	`(sysctl-name "kern.hostname")`,
	`(sysctl-name "kern.secure_kernel")`,
	`(sysctl-name "kern.argmax")`,
	`(sysctl-name "kern.maxfiles")`,
	`(sysctl-name "kern.maxfilesperproc")`,
	`(sysctl-name "kern.maxproc")`,
	`(sysctl-name "kern.maxprocperuid")`,
	`(sysctl-name "kern.ngroups")`,
	`(sysctl-name "kern.usrstack64")`,
	`(sysctl-name "kern.boottime")`,
	`(sysctl-name "vm.pagesize")`,
}

// sbplString quotes a path for a profile.
func sbplString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// seatbeltProfile writes the profile of one run. It starts from Apple's system.sb, which Apple keeps in step with what the dynamic loader and the C library need to start a program on each release, then takes back what system.sb allows that a plugin must not have and last grants the plugin its own files. A later rule wins over an earlier one for the same operation, so the order matters; a later file-read* allow does not win over an earlier file-read-data deny, so the denies of private files leave out the plugin's own paths themselves.
func seatbeltProfile(binary, scratch string, files []FileGrant) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	// The plugin's own paths, left out of the denies of private files below: its binary, its scratch directory and the paths granted for the run. The directories that lead to them stay unlistable, which the self-check proves.
	own := []string{fmt.Sprintf("(literal %s)", sbplString(binary)), fmt.Sprintf("(subpath %s)", sbplString(scratch))}
	grants := make([]string, len(files))
	for i, grant := range files {
		filter := "literal"
		if grant.Dir {
			filter = "subpath"
		}
		grants[i] = fmt.Sprintf("(%s %s)", filter, sbplString(grant.Path))
	}
	own = append(own, grants...)
	exceptOwn := make([]string, len(own))
	for i, filter := range own {
		exceptOwn[i] = "(require-not " + filter + ")"
	}
	line("(version 1)")
	line("(deny default)")
	line(`(import "system.sb")`)

	// Taken back from system.sb: every network operation, which takes away its connection to the system log's socket, sockets other than the plugin's own Unix socket, writing anywhere, running any program, signalling and asking about other processes, the arguments of other processes, the directory services and the kernel's drivers.
	line("(deny network*)")
	line("(deny system-socket)")
	line("(deny file-write*)")
	line("(deny process-exec*)")
	line("(deny signal)")
	line("(deny process-info*)")
	line(`(deny sysctl-read (sysctl-name-prefix "kern.procargs") (sysctl-name-prefix "kern.proc."))`)
	quoted := make([]string, len(deniedServices))
	for i, service := range deniedServices {
		quoted[i] = sbplString(service)
	}
	line("(deny mach-lookup (global-name %s))", strings.Join(quoted, " "))
	line("(deny iokit-open)")
	// Looking at a path's attributes is needed to walk to the paths below; reading contents is not allowed by it.
	line("(allow file-read-metadata)")
	for _, path := range privateReadPaths {
		line("(deny file-read-data file-read-xattr (require-all (subpath %s) %s))", sbplString(path), strings.Join(exceptOwn, " "))
	}

	// Its own binary only; child processes inherit this profile.
	line("(allow process-exec (literal %s))", sbplString(binary))
	line("(allow process-fork)")
	// The Go runtime signals its own process to preempt goroutines and the C library asks the system about its own process as it starts.
	line("(allow signal (target self))")
	line("(allow signal (target same-sandbox))")
	line("(allow process-info* (target self))")
	line("(allow process-info* (target same-sandbox))")
	line("(allow sysctl-read %s)", strings.Join(sysctlReadable, " "))
	for _, path := range systemReadPaths {
		line("(allow file-read* (subpath %s))", sbplString(path))
	}
	// The dynamic loader maps the plugin's own binary as executable, which is checked apart from reading it.
	line("(allow file-read* file-map-executable (literal %s))", sbplString(binary))
	line(`(allow file-read* (literal "/dev/null") (literal "/dev/zero") (literal "/dev/random") (literal "/dev/urandom"))`)
	line(`(allow file-write-data (literal "/dev/null"))`)
	line("(allow file-read* file-write* (subpath %s))", sbplString(scratch))
	// The plugin listens on a Unix socket in its scratch directory and the host connects to it. Nothing here allows the plugin to connect anywhere itself.
	line("(allow system-socket (require-all (socket-domain AF_UNIX) (socket-type SOCK_STREAM)))")
	line("(allow network-bind (subpath %s))", sbplString(scratch))
	line("(allow network-inbound (subpath %s))", sbplString(scratch))
	for i, grant := range files {
		line("(allow file-read* %s)", grants[i])
		if grant.Write {
			line("(allow file-write* %s)", grants[i])
		}
	}
	return b.String()
}

// IsLauncher reports whether this process was started as the launcher of a confined plugin, or as the check that runs inside one.
func IsLauncher(args []string) bool {
	return len(args) > 1 && (args[1] == LauncherArg || args[1] == checkArg)
}

// RunLauncher is the whole life of a launcher process: it sets the limits, drops what it inherited and becomes sandbox-exec running the plugin. It never returns.
func RunLauncher() {
	if len(os.Args) > 1 && os.Args[1] == checkArg {
		runCheck()
	}
	err := launch()
	fmt.Fprintln(os.Stderr, launcherPrefix+err.Error())
	os.Exit(126)
}

func launch() error {
	raw, err := io.ReadAll(io.LimitReader(os.NewFile(configFD, "config"), 1<<20))
	if err != nil {
		return fmt.Errorf("reading the launch configuration: %w", err)
	}
	var cfg launcherConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("reading the launch configuration: %w", err)
	}
	// The plugin never reads the host's terminal or whatever else its standard input was.
	null, err := unix.Open(os.DevNull, unix.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("opening %s: %w", os.DevNull, err)
	}
	if err := unix.Dup2(null, 0); err != nil {
		return fmt.Errorf("replacing standard input: %w", err)
	}
	if err := unix.Chdir(cfg.Scratch); err != nil {
		return fmt.Errorf("entering the scratch directory: %w", err)
	}
	unix.Umask(0o077)
	limits := cfg.Limits.withDefaults()
	for _, limit := range []struct {
		resource int
		value    uint64
	}{
		{unix.RLIMIT_CORE, 0},
		{unix.RLIMIT_FSIZE, uint64(limits.ScratchBytes)}, //nolint:gosec // G115: withDefaults makes it positive
		{unix.RLIMIT_NOFILE, limits.OpenFiles},
	} {
		if err := unix.Setrlimit(limit.resource, &unix.Rlimit{Cur: limit.value, Max: limit.value}); err != nil {
			return fmt.Errorf("setting a resource limit: %w", err)
		}
	}
	// macOS counts processes per user, so the cap leaves room for everything else this user runs; the host's watchdog holds the plugin to its own number.
	if running, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid()); err == nil {
		var old unix.Rlimit
		if err := unix.Getrlimit(unix.RLIMIT_NPROC, &old); err == nil {
			value := min(uint64(len(running))+limits.Processes+processSlack, old.Max)
			if err := unix.Setrlimit(unix.RLIMIT_NPROC, &unix.Rlimit{Cur: value, Max: value}); err != nil {
				return fmt.Errorf("setting the process limit: %w", err)
			}
		}
	}
	// Every descriptor but the standard three closes when the plugin starts.
	for fd := 3; fd < int(limits.OpenFiles); fd++ { //nolint:gosec // G115: a small count
		unix.CloseOnExec(fd)
	}
	args := append([]string{"sandbox-exec", "-p", cfg.Profile, cfg.Binary}, cfg.Args...)
	err = syscall.Exec(sandboxExec, args, filterEnv(os.Environ()))
	return fmt.Errorf("starting %s: %w", sandboxExec, err)
}

// runCheck runs inside the sandbox and reports whether it holds. It is what Probe starts in place of a plugin.
func runCheck() {
	var problems []string
	for _, path := range []string{"/etc/passwd", "/private/etc/hosts"} {
		if _, err := os.ReadFile(path); err == nil { //nolint:gosec // G304: fixed paths the sandbox must refuse
			problems = append(problems, "reading "+path+" was allowed")
		}
	}
	// The home directory is the scratch directory, so its parent is the plugin's base directory beside launch.json and the parent of that is the shared temporary directory; /Users holds every user's home and /private/var/folders the per-user temporary directories.
	if home, err := os.UserHomeDir(); err == nil {
		for _, dir := range []string{filepath.Dir(home), filepath.Dir(filepath.Dir(home)), "/Users", "/private/var/folders"} {
			if _, err := os.ReadDir(dir); err == nil {
				problems = append(problems, "listing "+dir+" was allowed")
			}
		}
	}
	if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0); err == nil {
		err = unix.Connect(fd, &unix.SockaddrInet4{Port: 53, Addr: [4]byte{127, 0, 0, 1}})
		if err == nil || errors.Is(err, unix.ECONNREFUSED) {
			problems = append(problems, "connecting over TCP was not refused by the sandbox")
		}
		_ = unix.Close(fd)
	}
	if fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0); err == nil {
		err = unix.Connect(fd, &unix.SockaddrUnix{Name: "/private/var/run/syslog"})
		if err == nil || errors.Is(err, unix.ECONNREFUSED) {
			problems = append(problems, "connecting to a Unix socket of the system was not refused by the sandbox")
		}
		_ = unix.Close(fd)
	}
	for _, kv := range os.Environ() {
		if !keepEnv(kv) {
			problems = append(problems, "the environment holds "+strings.SplitN(kv, "=", 2)[0])
		}
	}
	if _, err := unix.SysctlRaw("kern.procargs2", os.Getppid()); err == nil {
		problems = append(problems, "reading the arguments of another process was allowed")
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("TMPDIR"), "check"), []byte("ok"), 0o600); err != nil { //nolint:gosec // G703: a file in the scratch directory the host made
		problems = append(problems, "writing to the scratch directory failed: "+err.Error())
	}
	listener, err := (&unixListenConfig{}).listen(filepath.Join(os.Getenv("TMPDIR"), "check.sock"))
	if err != nil {
		problems = append(problems, "listening on a Unix socket in the scratch directory failed: "+err.Error())
	} else {
		_ = unix.Close(listener)
	}
	if len(problems) > 0 {
		fmt.Fprintln(os.Stderr, launcherPrefix+strings.Join(problems, "; "))
		os.Exit(1)
	}
	fmt.Println(checkOK)
	os.Exit(0)
}

// unixListenConfig listens on a Unix socket with plain system calls, as the plugin's own listener does.
type unixListenConfig struct{}

func (unixListenConfig) listen(path string) (int, error) {
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return -1, err
	}
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	if err := unix.Listen(fd, 1); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// killGroup stops every process of the plugin: its process group, which the launcher made a session of its own, and then every process carrying the plugin's name, which finds those that left the group. It looks again until none is left, since one may be starting a child as it is stopped.
func killGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 1 {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	for range 50 {
		stray := namedProcesses(cmd)
		if len(stray) == 0 {
			return
		}
		for _, pid := range stray {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// namedProcesses lists the live processes of this user that carry the plugin's name.
func namedProcesses(cmd *exec.Cmd) []int {
	if len(cmd.Args) < 3 || cmd.Args[2] == "" {
		return nil
	}
	name := cmd.Args[2]
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var pids []int
	for _, process := range processes {
		comm := process.Proc.P_comm[:]
		if i := bytes.IndexByte(comm, 0); i >= 0 {
			comm = comm[:i]
		}
		// SZOMB: exited and only waiting to be collected.
		if pid := int(process.Proc.P_pid); pid != self && process.Proc.P_stat != 5 && string(comm) == name {
			pids = append(pids, pid)
		}
	}
	return pids
}

// groupTasks counts the processes only here: threads are not counted against the limit.
func groupTasks(cmd *exec.Cmd) int { return groupSize(cmd) }

// groupMemory is not measured here: a plugin's memory is held only by its Go runtime's soft limit.
func groupMemory(*exec.Cmd) uint64 { return 0 }

// groupHeldFiles is not measured here: macOS does not show another process's open files without a library call.
func groupHeldFiles(*exec.Cmd, string, []fileKey) heldFiles { return heldFiles{} }

// groupSize counts the processes of the plugin: those in its process group and those carrying its name.
func groupSize(cmd *exec.Cmd) int {
	if cmd == nil || cmd.Process == nil {
		return 0
	}
	members := map[int]bool{}
	if processes, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", cmd.Process.Pid); err == nil {
		for _, process := range processes {
			members[int(process.Proc.P_pid)] = true
		}
	}
	for _, pid := range namedProcesses(cmd) {
		members[pid] = true
	}
	return len(members)
}

// reapGroup does nothing here: the system's first process collects the plugin's dead processes.
func reapGroup(*exec.Cmd) {}
