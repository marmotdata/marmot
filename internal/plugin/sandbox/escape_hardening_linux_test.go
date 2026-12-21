//go:build linux && (amd64 || arm64)

package sandbox

import (
	"bytes"
	"debug/elf"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// startVictim starts a process of the host's for the plugin to aim at, and returns its process id and a channel closed when it exits.
func startVictim(t *testing.T) (string, chan struct{}) {
	t.Helper()
	victim := exec.Command("sleep", "60")
	require.NoError(t, victim.Start())
	exited := make(chan struct{})
	go func() {
		_ = victim.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = victim.Process.Kill()
		<-exited
	})
	return strconv.Itoa(victim.Process.Pid), exited
}

// procLine returns the line of /proc/<pid>/<file> that starts with prefix.
func procLine(t *testing.T, pid, file, prefix string) string {
	t.Helper()
	data, err := os.ReadFile("/proc/" + pid + "/" + file) //nolint:gosec // G304: a file of a process the test started
	require.NoError(t, err)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("no %q line in /proc/%s/%s", prefix, pid, file)
	return ""
}

// The plugin cannot change the mode, owner, times or attributes of a file of the host's, nor watch the host's directories, even where it can find them.
func TestEscapeHostFileMetadata(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		dir := t.TempDir()
		secret := filepath.Join(dir, "secret")
		require.NoError(t, os.WriteFile(secret, []byte("host secret"), 0o600))
		before, err := os.Stat(secret)
		require.NoError(t, err)
		outcomes := scenario{level: level}.mustAttempt(t,
			attack{"chmod", "chmod", secret + ":666"},
			attack{"chmod-dir", "chmod", dir + ":777"},
			attack{"chown", "chown", secret},
			attack{"utimes", "utimes", secret},
			attack{"setxattr", "setxattr", secret},
			attack{"inotify", "inotify", dir},
			attack{"fanotify", "fanotify", dir},
		)
		assertDenied(t, outcomes, "chmod", "chmod-dir", "chown", "utimes", "setxattr", "inotify", "fanotify")
		after, err := os.Stat(secret)
		require.NoError(t, err)
		assert.Equal(t, before.Mode(), after.Mode(), "the plugin changed the mode of a file of the host's")
		assert.Equal(t, before.ModTime(), after.ModTime(), "the plugin changed the times of a file of the host's")
	})
}

// The plugin cannot change the inode flags of a file it was granted only to read, through an open file or by path.
func TestEscapeInodeFlagsOfAGrantedFile(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		granted := filepath.Join(t.TempDir(), "orders.duckdb")
		require.NoError(t, os.WriteFile(granted, []byte("orders"), 0o600))
		outcomes := scenario{level: level, files: []FileGrant{{Path: granted}}}.mustAttempt(t,
			attack{"setflags", "setflags", granted},
			attack{"fssetxattr", "fssetxattr", granted},
			attack{"file-setattr", "file_setattr", granted},
		)
		assertDenied(t, outcomes, "setflags", "fssetxattr", "file-setattr")
	})
}

// The plugin cannot change the limits, priority or CPUs of another process, which could starve or stop the Marmot server, and can still set its own.
func TestEscapeOtherProcessesResources(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		victim, _ := startVictim(t)
		files := procLine(t, victim, "limits", "Max open files")
		affinity := procLine(t, victim, "status", "Cpus_allowed_list")
		priority := nice(t, victim)
		outcomes := scenario{level: level}.mustAttempt(t,
			attack{"prlimit", "prlimit", victim},
			attack{"setpriority", "setpriority", victim},
			attack{"affinity", "affinity", victim},
			attack{"ioprio", "ioprio", victim},
			attack{"prlimit-self", "prlimit_self", ""},
		)
		assertDenied(t, outcomes, "prlimit", "setpriority", "affinity", "ioprio")
		assert.True(t, outcomes["prlimit-self"].Allowed, "the plugin could not set its own limit: %s", outcomes["prlimit-self"].Detail)
		assert.Equal(t, files, procLine(t, victim, "limits", "Max open files"), "the plugin changed the limits of a process of the host's")
		assert.Equal(t, affinity, procLine(t, victim, "status", "Cpus_allowed_list"), "the plugin changed the CPUs of a process of the host's")
		assert.Equal(t, priority, nice(t, victim), "the plugin changed the priority of a process of the host's")
	})
}

// nice returns the nice value of a process, from its stat file.
func nice(t *testing.T, pid string) string {
	t.Helper()
	stat := procLine(t, pid, "stat", "")
	// The fields after the command name: the nice value is the seventeenth.
	return strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])[16]
}

// A plugin cannot have the kernel signal a process of the host's on its behalf, by making it the owner of one of its sockets.
func TestEscapeSignalsThroughFileOwnership(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		victim, exited := startVictim(t)
		outcomes := scenario{level: level}.mustAttempt(t, attack{"setown", "setown", victim + ":9"})
		t.Logf("%s: %s", level, outcomes["setown"].Detail)
		select {
		case <-exited:
			t.Error("the plugin had the kernel kill a process of the host's")
		case <-time.After(300 * time.Millisecond):
		}
	})
}

// filterChildEnv names the process a filter test child aims at.
const filterChildEnv = "MARMOT_SANDBOX_FILTER_VICTIM"

// TestSandboxFilterChild is the child of TestEscapeSignalsThroughFileOwnershipWithTheFilterAlone: it loads the filter a kernel without Landlock's signal scoping gets and tries to have the kernel signal another process.
func TestSandboxFilterChild(t *testing.T) {
	victim := os.Getenv(filterChildEnv)
	if victim == "" {
		t.Skip("only run as the child of TestEscapeSignalsThroughFileOwnershipWithTheFilterAlone")
	}
	pid, err := strconv.Atoi(victim)
	require.NoError(t, err)
	require.NoError(t, loadFilter(buildFilter(filterOptions{self: os.Getpid(), confineSignals: true})))
	fmt.Println("kill:", unix.Kill(pid, unix.SIGKILL))
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	require.NoError(t, err)
	_, err = unix.FcntlInt(uintptr(fds[0]), unix.F_SETOWN, pid)
	fmt.Println("F_SETOWN:", err)
	_, err = unix.FcntlInt(uintptr(fds[0]), unix.F_SETSIG, int(unix.SIGKILL))
	fmt.Println("F_SETSIG:", err)
	err = unix.IoctlSetPointerInt(fds[0], fioSetOwn, pid)
	fmt.Println("FIOSETOWN:", err)
	flags, _ := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFL, 0)
	_, _ = unix.FcntlInt(uintptr(fds[0]), unix.F_SETFL, flags|unix.O_ASYNC)
	_, _ = unix.Write(fds[1], []byte("x"))
	time.Sleep(100 * time.Millisecond)
}

// Where neither a PID namespace nor Landlock keeps the plugin's signals in, the filter does, and that covers the signals the kernel sends to the owner of a file.
func TestEscapeSignalsThroughFileOwnershipWithTheFilterAlone(t *testing.T) {
	victim, exited := startVictim(t)
	child := exec.Command(os.Args[0], "-test.run", "^TestSandboxFilterChild$", "-test.v") //nolint:gosec // G204: this very test binary
	child.Env = append(os.Environ(), filterChildEnv+"="+victim)
	out, err := child.CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Logf("child: %s", out)
	assert.Contains(t, string(out), "kill: operation not permitted")
	assert.Contains(t, string(out), "F_SETOWN: operation not permitted")
	assert.Contains(t, string(out), "F_SETSIG: operation not permitted")
	assert.Contains(t, string(out), "FIOSETOWN: operation not permitted")
	select {
	case <-exited:
		t.Error("the kernel killed a process of the host's on the plugin's behalf")
	case <-time.After(300 * time.Millisecond):
	}
}

// System V shared memory, message queues and semaphores outlive the process that made them and hold memory nothing of the plugin's accounts for, so the plugin cannot make them.
func TestEscapeSystemVIPC(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		outcomes := scenario{level: level}.mustAttempt(t, attack{"shmget", "sysv_shm", ""})
		assertDenied(t, outcomes, "shmget")
	})
}

// withWatchdog holds the plugin's resources with the watchdog for the rest of the test, as on a machine without a delegated cgroup.
func withWatchdog(t *testing.T) {
	t.Helper()
	saved := pluginCgroups
	pluginCgroups = ""
	t.Cleanup(func() { pluginCgroups = saved })
}

// measured is one attack on a watchdog limit and whether the host can measure what it holds here.
type measured struct {
	attack
	measurable bool
}

// assertHeldToLimit checks one attack on a watchdog limit: what the host can measure stops the plugin, and what it cannot leaves the plugin running, since without a cgroup the limits are best-effort.
func assertHeldToLimit(t *testing.T, a measured, launch *Launch, outcomes map[string]outcome, err error, want string) {
	t.Helper()
	if a.measurable {
		assert.Eventually(t, func() bool { return launch.Violation() != "" }, 3*time.Second, 20*time.Millisecond, "the plugin went over its limit with %s: %+v %v", a.Kind, outcomes, err)
		assert.Contains(t, launch.Violation(), want)
		return
	}
	require.NoError(t, err)
	assert.True(t, outcomes[a.Name].Allowed, "the plugin was stopped for what the host cannot measure: %s", outcomes[a.Name].Detail)
	assert.Empty(t, launch.Violation(), "the plugin was stopped for what the host cannot measure")
}

// The watchdog counts the memory a plugin holds in shared mappings and in memory files, not only in its private memory, including a memory file held only by a mapping of one of its pages, wherever the host may read the plugin's descriptors and mappings. Where it may not, the plugin is left running.
func TestEscapeMemoryLimitWithSharedMemory(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		withWatchdog(t)
		for _, a := range []measured{
			{attack{"shared-mapping", "shm", "400"}, true},
			{attack{"memory-file", "memfd", "200"}, hostReadsPluginProcesses()},
			{attack{"mapped-memory-file", "memfd_mapped", "200"}, hostReadsPluginProcesses() && mapFilesReadable()},
		} {
			t.Run(a.Name, func(t *testing.T) {
				s := scenario{level: level, limits: Limits{MemoryBytes: 64 << 20}}
				outcomes, launch, err := s.attempt(t, a.attack)
				assertHeldToLimit(t, a, launch, outcomes, err, "memory")
			})
		}
	})
}

// A plugin well inside a small memory limit starts and answers where only the watchdog holds it: the data segment cap leaves room for what the launcher and the plugin map without using, which is more than the limit itself.
func TestASmallMemoryLimitLetsAnIdlePluginRun(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		withWatchdog(t)
		s := scenario{level: level, limits: Limits{MemoryBytes: 32 << 20}}
		outcomes, launch, err := s.attempt(t, attack{"env", "env", ""})
		require.NoError(t, err)
		assert.Contains(t, outcomes, "env")
		assert.Empty(t, launch.Violation())
	})
}

// The plugin cannot keep more in its scratch directory than its limit by putting it deeper than the host walks or below a path longer than the system accepts, nor, wherever the host can see them, in a directory it made unlistable, in files it deleted but holds open or in a deleted file held only by a mapping. What the host cannot see leaves the plugin running.
func TestEscapeScratchLimitWithHiddenFiles(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		for _, a := range []measured{
			{attack{"unlistable", "hide_fill", "64"}, hostListsPluginDirectories()},
			{attack{"deep", "deep_fill", "64"}, true},
			{attack{"long-path", "long_fill", "64"}, true},
			{attack{"unlinked", "unlinked_fill", "64"}, hostReadsPluginProcesses()},
			{attack{"unlinked-mapped", "unlinked_mapped", "64"}, hostReadsPluginProcesses() && mapFilesReadable()},
		} {
			t.Run(a.Name, func(t *testing.T) {
				s := scenario{level: level, limits: Limits{ScratchBytes: 32 << 20}}
				outcomes, launch, err := s.attempt(t, a.attack)
				assertHeldToLimit(t, a, launch, outcomes, err, "scratch directory")
				launch.Close()
				_, statErr := os.Lstat(launch.base)
				assert.True(t, os.IsNotExist(statErr), "the scratch directory was left behind")
			})
		}
	})
}

// What a plugin leaves in directories the host cannot list is removed with the rest of its scratch directory.
func TestEscapeScratchLeftovers(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		outcomes, launch, err := scenario{level: level}.attempt(t, attack{"nest", "nest_hide", ""})
		require.NoError(t, err)
		require.True(t, outcomes["nest"].Allowed, outcomes["nest"].Detail)
		launch.Close()
		_, statErr := os.Lstat(launch.base)
		assert.True(t, os.IsNotExist(statErr), "the plugin's scratch directory outlived it")
	})
}

// withInterpreter returns a copy of the C-linked fixture whose program interpreter is path, which must be no longer than the one it names now.
func withInterpreter(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(fixture(t, true))
	require.NoError(t, err)
	file, err := elf.NewFile(bytes.NewReader(data))
	require.NoError(t, err)
	for _, prog := range file.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		require.Less(t, uint64(len(path)), prog.Filesz, "the interpreter path is too long to patch in")
		patched := append([]byte(nil), data...)
		region := patched[prog.Off : prog.Off+prog.Filesz]
		copy(region, make([]byte, len(region)))
		copy(region, path)
		out := filepath.Join(t.TempDir(), "hostile-interp")
		require.NoError(t, os.WriteFile(out, patched, 0o755)) //nolint:gosec // G306: a plugin binary in the test's own directory
		return out
	}
	t.Skip("the C-linked fixture has no program interpreter")
	return ""
}

// The only program on disk a plugin may run is the dynamic loader of the system's own library directories, whatever its binary names as its interpreter.
func TestEscapeInterpreterOutsideTheLibraries(t *testing.T) {
	// A copy of the real loader, in a directory of the host's whose path is short enough to patch in where the loader's was.
	real, err := filepath.EvalSymlinks(loaderPath(t))
	require.NoError(t, err)
	dir, err := os.MkdirTemp("/tmp", "ld")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.Chmod(dir, 0o755)) //nolint:gosec // G302: reachable by the user the plugin runs as under root
	copied := filepath.Join(dir, "l")
	in, err := os.Open(real) //nolint:gosec // G304: the system's loader
	require.NoError(t, err)
	out, err := os.OpenFile(copied, os.O_CREATE|os.O_WRONLY, 0o755) //nolint:gosec // G302: the copy must be executable
	require.NoError(t, err)
	_, err = io.Copy(out, in)
	require.NoError(t, err)
	_ = in.Close()
	require.NoError(t, out.Close())
	binary := withInterpreter(t, copied)

	eachLevel(t, func(t *testing.T, level Level) {
		_, _, err := scenario{level: level, binary: binary}.attempt(t)
		require.Error(t, err, "a plugin whose interpreter is outside the system's libraries was started")
		assert.Contains(t, err.Error(), "interpreter")
	})
}

// loaderPath is the dynamic loader the C-linked fixture names.
func loaderPath(t *testing.T) string {
	t.Helper()
	file, err := elf.Open(fixture(t, true))
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	for _, prog := range file.Progs {
		if prog.Type == elf.PT_INTERP {
			name := make([]byte, prog.Filesz)
			_, err := prog.ReadAt(name, 0)
			require.NoError(t, err)
			return strings.TrimRight(string(name), "\x00")
		}
	}
	t.Skip("the C-linked fixture has no program interpreter")
	return ""
}

// A granted path that has become a link since it was resolved is refused, so swapping a path for a link between the approval and the start of the plugin grants nothing else.
func TestEscapeGrantedPathSwappedForALink(t *testing.T) {
	base, err := os.MkdirTemp("", "mm-swap-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base, err = filepath.EvalSymlinks(base)
	require.NoError(t, err)
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.Mkdir(outside, 0o755))
	for _, dir := range []string{base, outside} {
		require.NoError(t, os.Chmod(dir, 0o777)) //nolint:gosec // G302: reachable by the user the plugin runs as under root
	}
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("host secret"), 0o644)) //nolint:gosec // G306: readable by the user the plugin runs as under root
	// Each was a directory of its own when it was resolved; now one is a link, and the other sits below one.
	swapped := filepath.Join(base, "granted")
	require.NoError(t, os.Symlink(outside, swapped))
	parent := filepath.Join(base, "parent")
	require.NoError(t, os.Symlink(base, parent))

	eachLevel(t, func(t *testing.T, level Level) {
		for name, grant := range map[string]FileGrant{
			"link":         {Path: swapped, Dir: true},
			"link-above":   {Path: filepath.Join(parent, "outside"), Dir: true},
			"file-as-dir":  {Path: filepath.Join(outside, "secret"), Dir: true},
			"dir-as-file":  {Path: outside},
			"link-to-file": {Path: filepath.Join(swapped, "secret")},
		} {
			t.Run(name, func(t *testing.T) {
				s := scenario{level: level, files: []FileGrant{grant}}
				outcomes, _, err := s.attempt(t, attack{"secret", "read", filepath.Join(grant.Path, "secret")}, attack{"file", "read", grant.Path})
				if err == nil {
					assertDenied(t, outcomes, "secret", "file")
					t.Errorf("the plugin started with a grant that is no longer what was resolved")
				}
			})
		}
	})
}
