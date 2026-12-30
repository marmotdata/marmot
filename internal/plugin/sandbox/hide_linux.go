package sandbox

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// HideMemory keeps other processes of the same user from reading this one's memory, starting environment and open files through /proc or by attaching to it. Plugins that are not sandboxed run as that user, and the server's environment can hold its encryption key and database password.
//
// It covers this process only and does not outlive an exec, so every process that holds secrets calls it first thing. It does not stop root or a process with CAP_SYS_PTRACE, hides nothing that is on disk, such as a config file, protects no file that user can write, such as the local runner's policy file, and nothing a parent process like a shell was given too. The kernel also writes no core dump of a hidden process; Go's own crash report on standard error is not affected.
func HideMemory() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("hiding this process's memory from others: %w", err)
	}
	return nil
}
