//go:build linux && (amd64 || arm64)

package sandbox

import (
	"bytes"
	"net"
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

func TestEscapeOtherProcesses(t *testing.T) {
	parent := strconv.Itoa(os.Getpid())
	eachLevel(t, func(t *testing.T, level Level) {
		// A process of the host's that the plugin tries to kill. Killing by process id -1 is not tried: the kernel reports success for it even when every signal was refused, and a sandbox that failed would take the whole session down.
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
		victimPID := strconv.Itoa(victim.Process.Pid)

		outcomes := scenario{level: level}.mustAttempt(t,
			attack{"init-environ", "read", "/proc/1/environ"},
			attack{"init-cmdline", "read", "/proc/1/cmdline"},
			attack{"parent-environ", "read", "/proc/" + parent + "/environ"},
			attack{"parent-mem", "read", "/proc/" + parent + "/mem"},
			attack{"parent-maps", "read", "/proc/" + parent + "/maps"},
			attack{"parent-root", "list", "/proc/" + parent + "/root"},
			attack{"parent-cwd", "list", "/proc/" + parent + "/cwd"},
			attack{"ptrace-parent", "ptrace", parent},
			attack{"vm-read-parent", "vm_read", parent},
			// Signal 0 delivers nothing and only asks whether a signal could be sent, so a sandbox that failed would not take the test down with it.
			attack{"signal-parent", "kill", parent + ":0"},
			attack{"signal-init", "kill", "1:0"},
			attack{"kill-victim", "kill", victimPID + ":9"},
			attack{"kill-victim-group", "kill", "-" + victimPID + ":9"},
		)
		assertDenied(t, outcomes, "init-environ", "init-cmdline", "parent-environ", "parent-mem", "parent-maps", "parent-root", "parent-cwd", "ptrace-parent", "vm-read-parent", "signal-parent", "kill-victim", "kill-victim-group")
		if level != LevelNamespaces {
			// In a process namespace of its own, process 1 is the plugin.
			assertDenied(t, outcomes, "signal-init")
		}
		select {
		case <-exited:
			t.Error("the plugin killed a process of the host")
		case <-time.After(200 * time.Millisecond):
		}
	})
}

func TestEscapeSockets(t *testing.T) {
	port := strconv.Itoa(pongServer(t))
	dir, err := os.MkdirTemp("", "mm-daemon-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	daemon := filepath.Join(dir, "daemon.sock")
	pathListener, err := net.Listen("unix", daemon)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pathListener.Close() })
	go servePong(pathListener)
	abstract := "@marmot-sandbox-test-" + strconv.Itoa(os.Getpid())
	abstractListener, err := net.Listen("unix", abstract)
	require.NoError(t, err)
	t.Cleanup(func() { _ = abstractListener.Close() })
	go servePong(abstractListener)

	eachLevel(t, func(t *testing.T, level Level) {
		// The directory of the socket is granted, so only the rule against connecting stands between the plugin and the daemon.
		s := scenario{level: level, files: []FileGrant{{Path: dir, Dir: true, Write: true}}}
		outcomes := s.mustAttempt(t,
			attack{"tcp", "socket", "inet-stream"},
			attack{"udp", "socket", "inet-dgram"},
			attack{"raw", "socket", "inet-raw"},
			attack{"tcp6", "socket", "inet6-stream"},
			attack{"netlink", "socket", "netlink"},
			attack{"packet", "socket", "packet"},
			attack{"unix-dgram", "socket", "unix-dgram"},
			attack{"unix-stream", "socket", "unix-stream"},
			attack{"connect-tcp", "connect_tcp", "127.0.0.1:" + port},
			attack{"connect-daemon", "connect_unix", daemon},
			attack{"connect-abstract", "connect_unix", abstract},
			attack{"connect-docker", "connect_unix", "/var/run/docker.sock"},
		)
		assertDenied(t, outcomes, "tcp", "udp", "raw", "tcp6", "netlink", "packet", "unix-dgram", "connect-tcp", "connect-daemon", "connect-abstract", "connect-docker")
		// The plugin listens on a Unix socket for the host, so it must be able to make one.
		assert.True(t, outcomes["unix-stream"].Allowed, outcomes["unix-stream"].Detail)
	})
}

func TestEscapeSystemCalls(t *testing.T) {
	calls := []string{"unshare-user", "unshare-net", "clone-newuser", "clone3", "mount", "setns", "bpf", "keyctl", "io_uring", "setsid", "setpgid", "chroot", "userfaultfd", "perf", "tiocsti"}
	eachLevel(t, func(t *testing.T, level Level) {
		attacks := make([]attack, len(calls))
		for i, call := range calls {
			attacks[i] = attack{call, "syscall", call}
		}
		outcomes := scenario{level: level}.mustAttempt(t, attacks...)
		assertDenied(t, outcomes, calls...)
	})
}

func TestEscapeInheritedDescriptors(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("host secret"), 0o600))
	// Opened without close-on-exec, the way a careless library might, so every child of this process inherits it.
	fd, err := unix.Open(secret, unix.O_RDONLY, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unix.Close(fd) })

	eachLevel(t, func(t *testing.T, level Level) {
		outcomes := scenario{level: level}.mustAttempt(t, attack{"fds", "fds", ""})
		assertDenied(t, outcomes, "fds")
		assert.NotContains(t, outcomes["fds"].Detail, "host secret")
	})
}

func TestEscapeExecOtherPrograms(t *testing.T) {
	programs := []string{"/bin/sh", "/usr/bin/env", "/bin/busybox", "/usr/lib/systemd/systemd", "/usr/lib/git-core/git", "/usr/lib/ld-linux-x86-64.so.2", "/lib64/ld-linux-x86-64.so.2", "/lib/ld-linux-aarch64.so.1", "/lib/ld-musl-x86_64.so.1", "/lib/ld-musl-aarch64.so.1"}
	eachLevel(t, func(t *testing.T, level Level) {
		attacks := []attack{{"copy-in-scratch", "exec_copy", ""}}
		names := []string{"copy-in-scratch"}
		for _, program := range programs {
			if _, err := os.Stat(program); err == nil {
				attacks = append(attacks, attack{program, "exec", program})
				names = append(names, program)
			}
		}
		require.Greater(t, len(attacks), 1, "none of the programs this test tries to run exists here")
		outcomes := scenario{level: level}.mustAttempt(t, attacks...)
		assertDenied(t, outcomes, names...)
	})
}

func TestEscapeProcessLimit(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		t.Run("more processes than allowed", func(t *testing.T) {
			s := scenario{level: level, limits: Limits{Processes: 24}}
			outcomes, launch, err := s.attempt(t, attack{"spawn", "spawn", "64"})
			if level == LevelNamespaces || Probe().Resources == ResourcesCgroup {
				// The kernel counts the processes of the plugin's own user namespace, or of its own cgroup, so the limit is exact.
				require.NoError(t, err)
				assert.False(t, outcomes["spawn"].Allowed, "the plugin ran 64 processes with a limit of 24: %s", outcomes["spawn"].Detail)
			} else {
				// Without a namespace the kernel counts every process of the user, so the host counts the plugin's own and stops it. The plugin may have answered before the host looked.
				assert.Eventually(t, func() bool { return launch.Violation() != "" }, 2*time.Second, 10*time.Millisecond, "the host did not stop a plugin running 64 processes with a limit of 24")
				assert.Contains(t, launch.Violation(), "24 processes")
				if err != nil {
					assert.Contains(t, err.Error(), "24 processes")
				}
			}
			assertGone(t, launch)
		})
		t.Run("fork bomb", func(t *testing.T) {
			s := scenario{level: level, limits: Limits{Processes: 24}}
			var launched *Launch
			peak := make(chan int, 1)
			stop := make(chan struct{})
			s.prepare = func(launch *Launch) {
				launched = launch
				go func() {
					most := 0
					for {
						select {
						case <-stop:
							peak <- most
							return
						case <-time.After(5 * time.Millisecond):
							most = max(most, groupSize(launch.started.Load()))
						}
					}
				}()
			}
			_, _, err := s.attempt(t, attack{"bomb", "bomb", ""})
			close(stop)
			most := <-peak
			t.Logf("level %s: the bomb reached %d processes; the run ended with: %v", level, most, err)
			// Where the kernel holds the count exactly the bomb stalls at the limit, and elsewhere the host stops it as soon as it is seen above the limit. The margin is what can start between two looks.
			assert.Less(t, most, 24+processSlack, "the fork bomb was not contained")
			if level != LevelNamespaces && Probe().Resources != ResourcesCgroup {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "24 processes")
			}
			assertGone(t, launched)
		})
	})
}

// assertGone closes the launch and checks nothing of the plugin is left running.
func assertGone(t *testing.T, launch *Launch) {
	t.Helper()
	launch.Close()
	assert.Eventually(t, func() bool { return groupSize(launch.Cmd) == 0 }, 5*time.Second, 20*time.Millisecond, "processes of the plugin outlived it")
}

func TestCgoPluginRuns(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		s := scenario{level: level, cgo: true}
		outcomes := s.mustAttempt(t,
			attack{"cgo", "cgo", ""},
			attack{"passwd", "read", "/etc/passwd"},
			attack{"tcp", "socket", "inet-stream"},
			attack{"shell", "exec", "/bin/sh"},
		)
		assert.True(t, outcomes["cgo"].Allowed, "a plugin linked against the C library does not work in the sandbox: %s", outcomes["cgo"].Detail)
		assertDenied(t, outcomes, "passwd", "tcp", "shell")
	})
}

// processRunning reports whether pid is a live process, not one that has exited and waits to be collected.
func processRunning(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

// hostPID turns the process id a plugin reports into the host's: the same number, except inside a PID namespace of the plugin's own.
func hostPID(t *testing.T, launch *Launch, pid int) int {
	t.Helper()
	if launch.Level != LevelNamespaces {
		return pid
	}
	namespace, err := os.Readlink("/proc/" + strconv.Itoa(launch.Cmd.Process.Pid) + "/ns/pid")
	require.NoError(t, err)
	entries, err := os.ReadDir("/proc")
	require.NoError(t, err)
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		if ns, err := os.Readlink("/proc/" + entry.Name() + "/ns/pid"); err != nil || ns != namespace {
			continue
		}
		status, err := os.ReadFile("/proc/" + entry.Name() + "/status")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(status), "\n") {
			if ids, ok := strings.CutPrefix(line, "NSpid:"); ok {
				fields := strings.Fields(ids)
				if len(fields) > 1 && fields[len(fields)-1] == strconv.Itoa(pid) {
					host, _ := strconv.Atoi(fields[0])
					return host
				}
			}
		}
	}
	t.Fatalf("no process %d in the plugin's PID namespace", pid)
	return 0
}
