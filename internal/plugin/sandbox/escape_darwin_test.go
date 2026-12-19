package sandbox

import (
	"testing"

	"golang.org/x/sys/unix"
)

// processRunning reports whether pid is a live process, not one that has exited and waits to be collected.
func processRunning(pid int) bool {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || proc.Proc.P_pid != int32(pid) { //nolint:gosec // G115: a process id
		return false
	}
	// SZOMB: exited, not yet collected.
	return proc.Proc.P_stat != 5
}

// hostPID is the process id the plugin reports: macOS has no PID namespaces.
func hostPID(_ *testing.T, _ *Launch, pid int) int { return pid }
