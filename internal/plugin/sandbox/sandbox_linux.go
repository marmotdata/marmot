//go:build amd64 || arm64

package sandbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	llsyscall "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

var (
	probeOnce   sync.Once
	probeResult Status
)

// Probe reports how strongly this machine can confine a plugin. It starts a confined process at each level and has it check its own confinement, so the answer is what works here and not what the kernel version suggests. The result is kept for the life of the process.
func Probe() Status {
	probeOnce.Do(func() {
		probeResult = probe()
		probeResources(&probeResult)
	})
	return probeResult
}

func probe() Status {
	abi, _ := llsyscall.LandlockGetABIVersion()
	if abi < 1 {
		return Status{Level: LevelUnavailable, Reason: "this kernel has no Landlock, which the plugin sandbox needs: use Linux 5.13 or later with Landlock enabled (lsm=landlock on the kernel command line)"}
	}
	status := Status{LandlockABI: abi}
	var namespaceErr error
	if os.Geteuid() == 0 {
		namespaceErr = errors.New("Marmot runs as root; run it as an unprivileged user")
	} else {
		namespaceErr = selfCheck(LevelNamespaces)
	}
	if namespaceErr == nil {
		status.Level = LevelNamespaces
		return status
	}
	if err := selfCheck(LevelRestricted); err != nil {
		status.Level = LevelUnavailable
		status.Reason = fmt.Sprintf("the plugin sandbox failed its self-test: %v", err)
		return status
	}
	status.Level = LevelRestricted
	status.Reason = fmt.Sprintf("user namespaces are not available here, as in a container with the default seccomp profile (%v), so plugins are confined with seccomp and Landlock alone", namespaceErr)
	return status
}

// probeResources finds how plugins' resources can be held to their limits here, setting up the delegated cgroup if there is one.
func probeResources(status *Status) {
	if status.Level == LevelUnavailable {
		return
	}
	dir, reason := setUpCgroups()
	if dir == "" {
		status.Resources, status.ResourcesReason = ResourcesWatchdog, reason
		return
	}
	// A cgroup Marmot may create is not yet one a plugin can be started in, so the self-check runs in one: started straight into it, and failing that moving itself there.
	pluginCgroups = dir
	if err := selfCheck(status.Level); err != nil {
		pluginCgroupsJoin = true
		if joinErr := selfCheck(status.Level); joinErr != nil {
			pluginCgroups, pluginCgroupsJoin = "", false
			status.Resources = ResourcesWatchdog
			status.ResourcesReason = fmt.Sprintf("a plugin could not be started in a cgroup of its own below Marmot's (%v, then %v); %s", err, joinErr, cgroupFixSystemd)
			return
		}
	}
	status.Resources = ResourcesCgroup
}

// selfCheck runs this binary as a confined plugin at level and has it try what a confined plugin must not be able to do.
func selfCheck(level Level) error {
	launch, err := prepare(Spec{Binary: "/proc/self/exe"}, level, []string{checkArg})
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

// Prepare gets a plugin process ready to start at the strongest level this machine has: it copies the binary into memory while checking its checksum, makes the scratch directory and returns the command for the plugin SDK to run.
func Prepare(spec Spec) (*Launch, error) {
	status := Probe()
	minimum := spec.Minimum
	if minimum == "" {
		minimum = LevelRestricted
	}
	level := status.Level
	if spec.Force != "" && level.AtLeast(spec.Force) {
		level = spec.Force
	}
	if !level.AtLeast(minimum) {
		if status.Level == LevelUnavailable {
			return nil, fmt.Errorf("%w: %s", ErrUnavailable, status.Reason)
		}
		return nil, fmt.Errorf("%w at the %s level this Marmot requires (plugins.community.sandbox.minimum): %s", ErrUnavailable, minimum, status.Reason)
	}
	if len(spec.SHA256) != sha256.Size {
		return nil, errors.New("a sandboxed plugin needs the sha256 checksum it was approved with")
	}
	return prepare(spec, level, nil)
}

// maxSocketPath is the longest Unix socket path Linux takes, the terminating NUL left out.
const maxSocketPath = 107

// baseRoot is the directory each plugin's base directory is made in: the host's temporary directory, where the plugin's scratch directory is found at the same path inside its namespaces.
func baseRoot() string { return os.TempDir() }

func prepare(spec Spec, level Level, args []string) (launch *Launch, err error) {
	limits := spec.Limits.withDefaults()
	if root := baseRoot(); worstSocketPath(root) > maxSocketPath {
		return nil, fmt.Errorf("the temporary directory %s is too long a path for the Unix socket a plugin listens on, which Linux caps at %d bytes; set TMPDIR to a shorter one", root, maxSocketPath+1)
	}
	base, err := os.MkdirTemp(baseRoot(), basePrefix)
	if err != nil {
		return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
	}
	if base, err = filepath.EvalSymlinks(base); err != nil {
		return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
	}
	launch = &Launch{Level: level, Scratch: filepath.Join(base, "s"), base: base, limits: limits, control: ResourcesWatchdog, capture: &lineCapture{}, stop: make(chan struct{})}
	created := launch
	defer func() {
		if err != nil {
			created.Close()
		}
	}()
	root := filepath.Join(base, "root")
	for _, dir := range []string{launch.Scratch, filepath.Join(launch.Scratch, "tmp"), root} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
		}
	}

	binary, err := sealedCopy(spec.Binary, spec.SHA256)
	if err != nil {
		return nil, err
	}
	launch.files = append(launch.files, binary)

	cfg := launcherConfig{Level: level, Name: "marmot-plugin", Args: args, Scratch: launch.Scratch, Root: root, Files: spec.Files, Limits: limits}
	attr := &syscall.SysProcAttr{Setsid: true}
	switch {
	case level == LevelNamespaces:
		uid, gid := os.Getuid(), os.Getgid()
		attr.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}}
		// The launcher needs these two, in its own namespace only, to build the plugin's filesystem; it drops them before the plugin starts.
		attr.AmbientCaps = []uintptr{unix.CAP_SYS_ADMIN, unix.CAP_SETPCAP}
	case os.Geteuid() == 0:
		// Root is exempt from the process limit and owns too much; the plugin runs as nobody.
		attr.Credential = &syscall.Credential{Uid: nobodyID, Gid: nobodyID}
		for _, dir := range []string{base, launch.Scratch, filepath.Join(launch.Scratch, "tmp")} {
			if err := os.Chown(dir, nobodyID, nobodyID); err != nil {
				return nil, fmt.Errorf("handing the scratch directory to the plugin's user: %w", err)
			}
		}
	}
	if level != LevelNamespaces {
		launch.maxGroup = int(limits.Processes) //nolint:gosec // G115: a small count
	}
	cgroup, err := newPluginCgroup(limits)
	if err != nil {
		return nil, err
	}
	var joinFile *os.File
	if cgroup != nil {
		launch.kernel, launch.control = cgroup, ResourcesCgroup
		// The cgroup holds memory exactly, so the launcher sets no data segment cap, which would fail the plugin's allocations before the cgroup could say why.
		cfg.Limits.MemoryBytes = 0
		if pluginCgroupsJoin {
			// Opened here, so the kernel checks the host's right to move a process into the cgroup and not the launcher's.
			if joinFile, err = os.OpenFile(filepath.Join(cgroup.dir, "cgroup.procs"), os.O_WRONLY, 0); err != nil {
				return nil, fmt.Errorf("opening the plugin's cgroup: %w", err)
			}
			cfg.JoinCgroup = true
		} else {
			attr.UseCgroupFD = true
			attr.CgroupFD = int(cgroup.fd.Fd()) //nolint:gosec // G115: a file descriptor
		}
	}

	configFile, err := memfdWith("marmot-plugin-config", mustJSON(cfg))
	if err != nil {
		return nil, err
	}
	launch.files = append(launch.files, configFile)
	for _, f := range launch.files {
		var stat unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &stat); err == nil { //nolint:gosec // G115: a file descriptor
			launch.own = append(launch.own, fileKey{stat.Dev, stat.Ino})
		}
	}

	cmd := exec.Command("/proc/self/exe", LauncherArg) //nolint:gosec // G204: this very binary, with a fixed argument
	cmd.Env = pluginEnv(launch.Scratch, limits)
	cmd.ExtraFiles = []*os.File{binary, configFile}
	if joinFile != nil {
		launch.files = append(launch.files, joinFile)
		cmd.ExtraFiles = append(cmd.ExtraFiles, joinFile)
	}
	cmd.SysProcAttr = attr
	launch.Cmd = cmd
	go launch.watch()
	return launch, nil
}

// nobodyID is the user and group a plugin runs as when Marmot itself runs as root.
const nobodyID = 65534

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

// sealedCopy copies the binary into an anonymous file in memory, checks the copy against the approved checksum and seals it. The plugin is run from that copy, so nothing done to the file on disk afterwards changes what runs. A nil checksum skips the check, for the self-test that runs this very binary.
func sealedCopy(path string, want []byte) (*os.File, error) {
	source, err := os.Open(path) //nolint:gosec // G304: the plugin binary the host was asked to run
	if err != nil {
		return nil, fmt.Errorf("opening the plugin binary: %w", err)
	}
	defer func() { _ = source.Close() }()
	fd, err := unix.MemfdCreate("marmot-plugin", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, fmt.Errorf("creating the plugin's memory file: %w", err)
	}
	copyFile := os.NewFile(uintptr(fd), "marmot-plugin") //nolint:gosec // G115: a file descriptor
	got, err := copyHashed(copyFile, source, sha256.New())
	if err != nil {
		_ = copyFile.Close()
		return nil, fmt.Errorf("copying the plugin binary: %w", err)
	}
	if want != nil && !bytes.Equal(got, want) {
		_ = copyFile.Close()
		return nil, fmt.Errorf("%w: %s has changed on disk since then", ErrBinaryChanged, path)
	}
	// Readable and executable by anyone, since the plugin runs as another user when Marmot is root, and writable by no one. Only this process and the plugin hold it.
	if err := unix.Fchmod(fd, 0o555); err != nil {
		_ = copyFile.Close()
		return nil, fmt.Errorf("preparing the plugin's memory file: %w", err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_GROW|unix.F_SEAL_SHRINK|unix.F_SEAL_SEAL); err != nil { //nolint:gosec // G115: a file descriptor
		_ = copyFile.Close()
		return nil, fmt.Errorf("sealing the plugin's memory file: %w", err)
	}
	return copyFile, nil
}

func memfdWith(name string, content []byte) (*os.File, error) {
	fd, err := unix.MemfdCreate(name, unix.MFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("creating the launch configuration: %w", err)
	}
	f := os.NewFile(uintptr(fd), name) //nolint:gosec // G115: a file descriptor
	if _, err = f.Write(content); err == nil {
		_, err = f.Seek(0, 0)
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("writing the launch configuration: %w", err)
	}
	return f, nil
}

// groupMember is one process of a plugin's process group.
type groupMember struct {
	pid, parent int
	zombie      bool
	threads     int
}

// groupMembers lists the processes in the plugin's process group, which the filter keeps them from leaving.
func groupMembers(cmd *exec.Cmd) []groupMember {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	want := strconv.Itoa(cmd.Process.Pid)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var members []groupMember
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		// The fields after the command name, which may itself hold spaces and brackets: state, parent, process group, and seventeenth the number of threads.
		rest := data[bytes.LastIndexByte(data, ')')+1:]
		if fields := strings.Fields(string(rest)); len(fields) > 17 && fields[2] == want {
			parent, _ := strconv.Atoi(fields[1])
			threads, _ := strconv.Atoi(fields[17])
			members = append(members, groupMember{pid: pid, parent: parent, zombie: fields[0] == "Z", threads: max(threads, 1)})
		}
	}
	return members
}

// groupMemory adds up the memory the processes of the plugin's process group hold: private memory and shared memory, from anonymous shared mappings, memory files they map and System V segments, each shared page counted once across the group. Memory files held open but not mapped are counted by groupHeldFiles.
func groupMemory(cmd *exec.Cmd) uint64 {
	var total uint64
	for _, member := range groupMembers(cmd) {
		if !member.zombie {
			total += processMemory(strconv.Itoa(member.pid))
		}
	}
	return total
}

// processMemory is the memory one process holds of its own and in shared memory: its proportional share of both where the kernel reports it, and otherwise both in full.
func processMemory(pid string) uint64 {
	if data, err := os.ReadFile("/proc/" + pid + "/smaps_rollup"); err == nil {
		anon, haveAnon := kilobytes(data, "Pss_Anon:")
		shmem, haveShmem := kilobytes(data, "Pss_Shmem:")
		if haveAnon && haveShmem {
			return anon + shmem
		}
	}
	data, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		return 0
	}
	anon, _ := kilobytes(data, "RssAnon:")
	shmem, _ := kilobytes(data, "RssShmem:")
	return anon + shmem
}

// kilobytes reads a "Name:   123 kB" line of a /proc file, in bytes.
func kilobytes(data []byte, name string) (uint64, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, name); ok {
			value, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return value << 10, err == nil
		}
	}
	return 0, false
}

// groupHeldFiles finds what the plugin's processes hold that no directory shows: memory files, held open or only mapped, whose pages groupMemory sees only where they are mapped and touched, and deleted files on the scratch directory's filesystem, held open or only mapped, whose space the scratch directory no longer shows. Each file counts once however many descriptors and mappings hold it, at its full size; the host's own files in own, the plugin's binary and launch configuration, are left to groupMemory as before. A file held only by a mapping is measured through the mapping's entry in map_files, which the kernel shows only to a host with administrative rights. What the host cannot read, such as map_files without those rights or another user's descriptors and mappings when Marmot runs as root without CAP_SYS_PTRACE, is left out: without a cgroup the limits are best-effort.
func groupHeldFiles(cmd *exec.Cmd, scratch string, own []fileKey) heldFiles {
	var held heldFiles
	var scratchStat unix.Stat_t
	if err := unix.Stat(scratch, &scratchStat); err != nil {
		return held
	}
	members := groupMembers(cmd)
	seen := map[fileKey]bool{}
	for _, key := range own {
		seen[key] = true
	}
	// memoryFiles are the memory files counted at full size, whose mapped pages groupMemory also counts and are taken off again here.
	memoryFiles := map[fileKey]bool{}
	count := func(stat *unix.Stat_t, memoryFile bool) {
		key := fileKey{stat.Dev, stat.Ino}
		if seen[key] || stat.Mode&unix.S_IFMT != unix.S_IFREG {
			return
		}
		seen[key] = true
		switch {
		case memoryFile:
			memoryFiles[key] = true
			held.memory += uint64(stat.Blocks) * 512 //nolint:gosec // G115: a block count
		case stat.Dev == scratchStat.Dev && stat.Nlink == 0:
			held.scratch += stat.Size
		}
	}
	for _, member := range members {
		dir := "/proc/" + strconv.Itoa(member.pid) + "/fd/"
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			target, err := os.Readlink(dir + entry.Name())
			memoryFile := strings.HasPrefix(target, "/memfd:")
			if err != nil || !memoryFile && !strings.HasSuffix(target, " (deleted)") {
				continue
			}
			var stat unix.Stat_t
			if err := unix.Stat(dir+entry.Name(), &stat); err == nil {
				count(&stat, memoryFile)
			}
		}
	}
	for _, member := range members {
		pid := strconv.Itoa(member.pid)
		data, err := os.ReadFile("/proc/" + pid + "/maps")
		if err != nil {
			continue
		}
		mapsMemoryFile := false
		for _, line := range strings.Split(string(data), "\n") {
			m, ok := parseMapping(line)
			if !ok || !m.memoryFile && !(m.deleted && m.key[0] == scratchStat.Dev) {
				continue
			}
			if m.memoryFile && !slices.Contains(own, m.key) {
				mapsMemoryFile = true
			}
			if seen[m.key] {
				continue
			}
			var stat unix.Stat_t
			if err := unix.Stat("/proc/"+pid+"/map_files/"+m.addresses, &stat); err == nil {
				count(&stat, m.memoryFile)
			}
		}
		if mapsMemoryFile {
			held.mapped += mappedMemoryFiles(pid, memoryFiles)
		}
	}
	return held
}

// mapping is the part of one line of /proc/<pid>/maps the host looks at.
type mapping struct {
	// addresses is the mapping's range as map_files names it.
	addresses           string
	key                 fileKey
	memoryFile, deleted bool
}

// parseMapping reads one line of /proc/<pid>/maps: address range, permissions, offset, device, inode and path, which may hold spaces.
func parseMapping(line string) (mapping, bool) {
	fields := strings.Fields(line)
	if len(fields) < 6 {
		return mapping{}, false
	}
	major, minor, ok := strings.Cut(fields[3], ":")
	if !ok {
		return mapping{}, false
	}
	maj, err1 := strconv.ParseUint(major, 16, 32)
	minr, err2 := strconv.ParseUint(minor, 16, 32)
	inode, err3 := strconv.ParseUint(fields[4], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || inode == 0 {
		return mapping{}, false
	}
	path := strings.Join(fields[5:], " ")
	// maps pads an address to eight digits and map_files names it without the padding, as for a binary loaded low.
	start, end, _ := strings.Cut(fields[0], "-")
	trim := func(address string) string {
		if trimmed := strings.TrimLeft(address, "0"); trimmed != "" {
			return trimmed
		}
		return "0"
	}
	return mapping{
		addresses:  trim(start) + "-" + trim(end),
		key:        fileKey{unix.Mkdev(uint32(maj), uint32(minr)), inode},
		memoryFile: strings.HasPrefix(path, "/memfd:"),
		deleted:    strings.HasSuffix(path, " (deleted)"),
	}, true
}

// mappedMemoryFiles is the memory groupMemory counts for one process in its mappings of the memory files in counted, which groupHeldFiles counts at full size already: each mapping's proportional share less the private copies made of its pages, which belong to the process alone.
func mappedMemoryFiles(pid string, counted map[fileKey]bool) uint64 {
	data, err := os.ReadFile("/proc/" + pid + "/smaps")
	if err != nil {
		return 0
	}
	var total, pss, anonymous uint64
	inside := false
	flush := func() {
		if inside && pss > anonymous {
			total += pss - anonymous
		}
		pss, anonymous = 0, 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		// A mapping's own line starts with its address range, and every line about it with a name and a colon.
		if first, _, _ := strings.Cut(line, " "); first != "" && !strings.HasSuffix(first, ":") {
			flush()
			m, ok := parseMapping(line)
			inside = ok && m.memoryFile && counted[m.key]
			continue
		}
		if !inside {
			continue
		}
		if value, ok := kilobytes([]byte(line), "Pss:"); ok {
			pss = value
		} else if value, ok := kilobytes([]byte(line), "Anonymous:"); ok {
			anonymous = value
		}
	}
	flush()
	return total
}

// groupSize counts the processes in the plugin's process group.
func groupSize(cmd *exec.Cmd) int {
	return len(groupMembers(cmd))
}

// groupTasks counts the processes and threads in the plugin's process group, as the kernel's process limit does.
func groupTasks(cmd *exec.Cmd) int {
	total := 0
	for _, member := range groupMembers(cmd) {
		total += member.threads
	}
	return total
}

// reapGroup collects the plugin's dead processes that were handed to this process, which happens when Marmot is the first process of a container: nothing else would, and they would stay in the process table until Marmot exits. The plugin's own first process is left to the code that started it.
func reapGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	self := os.Getpid()
	for range 100 {
		waiting := false
		for _, member := range groupMembers(cmd) {
			if member.pid == cmd.Process.Pid {
				continue
			}
			// A process whose parent has only just been killed is not this process's yet, so the group is watched until it is empty.
			waiting = true
			if member.zombie && member.parent == self {
				_, _ = syscall.Wait4(member.pid, nil, syscall.WNOHANG, nil)
			}
		}
		if !waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// killGroup stops every process of the plugin: the launcher made it a session and process group of its own, and the filter keeps its processes from leaving. The group is signalled while its first process may already be gone, so there is a short window in which the kernel could have given the number to another group; the host calls this right after the process ends to keep it short.
func killGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 1 {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
