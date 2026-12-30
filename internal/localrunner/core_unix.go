//go:build unix

package localrunner

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// noCoreDumps keeps this process and every one it starts from leaving its memory in a file when it crashes. Plugins hold credentials there, and not all of them are hidden the way this process is.
func noCoreDumps() error {
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}); err != nil {
		return fmt.Errorf("switching core dumps off: %w", err)
	}
	return nil
}
