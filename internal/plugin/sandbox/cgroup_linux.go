//go:build amd64 || arm64

package sandbox

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// cgroupFS is where the unified cgroup hierarchy is mounted.
const cgroupFS = "/sys/fs/cgroup"

// hostLeaf is the cgroup Marmot moves itself into when it owns the cgroup it was started in, so that cgroup may hold the plugins' cgroups beside it.
const hostLeaf = "marmot-host"

// pluginCgroups, when set, is the delegated cgroup each plugin process gets a cgroup of its own under. Probe sets it.
var pluginCgroups string

// pluginCgroupsJoin is set when a process cannot be started straight into a cgroup, as under a seccomp profile that refuses clone3 such as Docker's default: the launcher then moves itself into its cgroup before anything of the plugin runs. Probe sets it.
var pluginCgroupsJoin bool

// cgroupFD is the descriptor the launcher finds the plugin's cgroup.procs on, open for writing, when it joins its cgroup itself.
const cgroupFD = 5

// cgroupFixSystemd and cgroupFixDocker are how an operator gives Marmot a delegated cgroup, as Probe's reasons say.
const (
	cgroupFixSystemd = "run Marmot as a systemd unit with Delegate=yes"
	cgroupFixDocker  = "in Docker, start Marmot's container with --security-opt writable-cgroups=true"
)

// setUpCgroups finds a cgroup this process may create plugin cgroups under, with the memory and pids controllers on, and returns it, or the reason there is none in words an operator can act on.
func setUpCgroups() (string, string) {
	if _, err := os.Stat(filepath.Join(cgroupFS, "cgroup.controllers")); err != nil {
		return "", "this machine has no cgroup v2 hierarchy at " + cgroupFS + "; boot it with cgroup v2 and " + cgroupFixSystemd
	}
	own, err := ownCgroup()
	if err != nil {
		return "", err.Error()
	}
	dir := filepath.Join(cgroupFS, own)
	controllers, err := os.ReadFile(filepath.Join(dir, "cgroup.controllers")) //nolint:gosec // G304: a cgroup file
	if err != nil {
		return "", fmt.Sprintf("reading the controllers of Marmot's cgroup %s: %v", own, err)
	}
	have := strings.Fields(string(controllers))
	for _, want := range []string{"memory", "pids"} {
		if !contains(have, want) {
			return "", fmt.Sprintf("the %s controller is not delegated to Marmot's cgroup %s; %s", want, own, cgroupFixSystemd)
		}
	}
	if filepath.Base(dir) == hostLeaf {
		// Marmot already moved itself here, in an earlier process of the same cgroup.
		dir = filepath.Dir(dir)
	} else if err := moveIntoLeaf(dir); err != nil {
		return "", err.Error()
	}
	enable := []string{"+memory", "+pids"}
	if contains(have, "cpu") {
		enable = append(enable, "+cpu")
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte(strings.Join(enable, " ")), 0o600); err != nil {
		return "", fmt.Sprintf("turning on the memory and pids controllers below Marmot's cgroup %s: %v", own, err)
	}
	return dir, ""
}

// ownCgroup returns this process's cgroup, relative to the hierarchy's mount.
func ownCgroup() (string, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", fmt.Errorf("reading this process's cgroup: %w", err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		if path, ok := strings.CutPrefix(scanner.Text(), "0::"); ok {
			return path, nil
		}
	}
	return "", errors.New("this process is not in a cgroup v2 hierarchy")
}

// moveIntoLeaf moves Marmot into a cgroup of its own below dir, which a cgroup must hold no process of its own to have controllers turned on for its children. It does so only when Marmot is the only process in dir, since moving another program would change what that program may use.
func moveIntoLeaf(dir string) error {
	procs, err := os.ReadFile(filepath.Join(dir, "cgroup.procs")) //nolint:gosec // G304: a cgroup file
	if err != nil {
		return fmt.Errorf("reading the processes of Marmot's cgroup: %w", err)
	}
	self := strconv.Itoa(os.Getpid())
	for _, pid := range strings.Fields(string(procs)) {
		if pid != self {
			return errors.New("Marmot's cgroup also holds other processes; run Marmot in a cgroup of its own with delegation, such as a systemd unit with Delegate=yes, or as the first process of its container")
		}
	}
	leaf := filepath.Join(dir, hostLeaf)
	if err := os.Mkdir(leaf, 0o755); err != nil && !errors.Is(err, os.ErrExist) { //nolint:gosec // G301: cgroup directories are read by system tools
		if errors.Is(err, unix.EROFS) {
			return errors.New("the cgroup filesystem is read-only here, as in a container; " + cgroupFixDocker)
		}
		return fmt.Errorf("Marmot cannot create cgroups below its own (%v); %s", err, cgroupFixSystemd)
	}
	if err := os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(self), 0o600); err != nil {
		_ = os.Remove(leaf)
		return fmt.Errorf("moving Marmot into a cgroup of its own: %w", err)
	}
	return nil
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// pluginCgroup is the cgroup of one plugin process.
type pluginCgroup struct {
	dir string
	fd  *os.File
}

// newPluginCgroup creates the cgroup of one plugin process with its limits set, and returns it open, for the process to be started straight into.
func newPluginCgroup(limits Limits) (*pluginCgroup, error) {
	if pluginCgroups == "" {
		return nil, nil
	}
	var suffix [8]byte
	_, _ = rand.Read(suffix[:])
	dir := filepath.Join(pluginCgroups, "plugin-"+hex.EncodeToString(suffix[:]))
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // G301: cgroup directories are read by system tools
		return nil, fmt.Errorf("creating the plugin's cgroup: %w", err)
	}
	cg := &pluginCgroup{dir: dir}
	write := func(file, value string) error {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(value), 0o600); err != nil {
			return fmt.Errorf("setting the plugin's %s: %w", file, err)
		}
		return nil
	}
	err := write("pids.max", strconv.FormatUint(limits.Processes, 10))
	if err == nil && limits.MemoryBytes > 0 {
		err = write("memory.max", strconv.FormatUint(limits.MemoryBytes, 10))
		// Swap would let the plugin run on past its limit, only slower; where swap is accounted it is turned off for the plugin.
		if _, statErr := os.Stat(filepath.Join(dir, "memory.swap.max")); err == nil && statErr == nil {
			err = write("memory.swap.max", "0")
		}
	}
	if err == nil && limits.CPUs > 0 {
		const period = 100_000
		err = write("cpu.max", fmt.Sprintf("%d %d", int64(limits.CPUs*period), period))
	}
	if err == nil {
		cg.fd, err = os.Open(dir) //nolint:gosec // G304: the cgroup just created
	}
	if err != nil {
		cg.remove()
		return nil, err
	}
	return cg, nil
}

// exceeded reports the limit the kernel held the plugin's cgroup to, if any: memory when it killed a process for want of memory, processes when it refused one a new process or thread.
func (cg *pluginCgroup) exceeded() string {
	if cg == nil {
		return ""
	}
	if eventCount(filepath.Join(cg.dir, "memory.events"), "oom_kill") > 0 {
		return ResourceMemory
	}
	if eventCount(filepath.Join(cg.dir, "pids.events"), "max") > 0 {
		return ResourceProcesses
	}
	return ""
}

func eventCount(path, name string) int {
	data, err := os.ReadFile(path) //nolint:gosec // G304: a cgroup file
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, name+" "); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(value))
			return n
		}
	}
	return 0
}

// remove kills whatever is left in the cgroup and removes it.
func (cg *pluginCgroup) remove() {
	if cg == nil {
		return
	}
	if cg.fd != nil {
		_ = cg.fd.Close()
	}
	_ = os.WriteFile(filepath.Join(cg.dir, "cgroup.kill"), []byte("1"), 0o600)
	for range 100 {
		if err := unix.Rmdir(cg.dir); err == nil || errors.Is(err, unix.ENOENT) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
