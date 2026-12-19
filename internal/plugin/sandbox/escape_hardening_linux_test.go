//go:build linux && (amd64 || arm64)

package sandbox

import (
	"fmt"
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

// The watchdog counts the memory a plugin holds in shared mappings and in memory files, not only in its private memory.
func TestEscapeMemoryLimitWithSharedMemory(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		withWatchdog(t)
		for _, a := range []attack{{"shared-mapping", "shm", "400"}, {"memory-file", "memfd", "200"}} {
			t.Run(a.Name, func(t *testing.T) {
				s := scenario{level: level, limits: Limits{MemoryBytes: 64 << 20}}
				outcomes, launch, err := s.attempt(t, a)
				assert.Eventually(t, func() bool { return launch.Violation() != "" }, 3*time.Second, 20*time.Millisecond, "the plugin held %s MiB with a memory limit of 64 MiB: %+v %v", a.Arg, outcomes, err)
				assert.Contains(t, launch.Violation(), "memory")
			})
		}
	})
}

// The plugin cannot keep more in its scratch directory than its limit by putting it where the host does not look: in a directory the host cannot list, deeper than the host walks, below a path longer than the system accepts, or in files it deleted but holds open.
func TestEscapeScratchLimitWithHiddenFiles(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		for _, a := range []attack{
			{"unlistable", "hide_fill", "64"},
			{"deep", "deep_fill", "64"},
			{"long-path", "long_fill", "64"},
			{"unlinked", "unlinked_fill", "64"},
		} {
			t.Run(a.Name, func(t *testing.T) {
				s := scenario{level: level, limits: Limits{ScratchBytes: 32 << 20}}
				outcomes, launch, err := s.attempt(t, a)
				assert.Eventually(t, func() bool { return launch.Violation() != "" }, 3*time.Second, 20*time.Millisecond, "the plugin kept 64 MiB in a scratch directory capped at 32 MiB: %+v %v", outcomes, err)
				assert.Contains(t, launch.Violation(), "scratch directory")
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
