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
	probeOnce.Do(func() { probeResult = probe() })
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
	said := strings.TrimSpace(strings.ReplaceAll(stderr.String(), launcherPrefix, ""))
	if len(said) > 400 {
		said = said[:400]
	}
	if said == "" && err != nil {
		said = err.Error()
	}
	return errors.New(said)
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

func prepare(spec Spec, level Level, args []string) (launch *Launch, err error) {
	limits := spec.Limits.withDefaults()
	base, err := os.MkdirTemp("", "marmot-plugin-")
	if err != nil {
		return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
	}
	if base, err = filepath.EvalSymlinks(base); err != nil {
		return nil, fmt.Errorf("creating the plugin's scratch directory: %w", err)
	}
	launch = &Launch{Level: level, Scratch: filepath.Join(base, "s"), base: base, limits: limits, capture: &lineCapture{}, stop: make(chan struct{})}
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

	configFile, err := memfdWith("marmot-plugin-config", mustJSON(cfg))
	if err != nil {
		return nil, err
	}
	launch.files = append(launch.files, configFile)

	cmd := exec.Command("/proc/self/exe", LauncherArg) //nolint:gosec // G204: this very binary, with a fixed argument
	cmd.Env = pluginEnv(launch.Scratch)
	cmd.ExtraFiles = []*os.File{binary, configFile}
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
		// The fields after the command name, which may itself hold spaces and brackets: state, parent, process group.
		rest := data[bytes.LastIndexByte(data, ')')+1:]
		if fields := strings.Fields(string(rest)); len(fields) > 2 && fields[2] == want {
			parent, _ := strconv.Atoi(fields[1])
			members = append(members, groupMember{pid: pid, parent: parent, zombie: fields[0] == "Z"})
		}
	}
	return members
}

// groupSize counts the processes in the plugin's process group.
func groupSize(cmd *exec.Cmd) int {
	return len(groupMembers(cmd))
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
