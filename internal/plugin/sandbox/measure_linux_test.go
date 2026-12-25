//go:build linux && (amd64 || arm64)

package sandbox

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// Counting the user's processes never lowers the limit of the process that asks, in which Go could then start no thread and would end it.
func TestCountingTasksLeavesTheOwnLimitAlone(t *testing.T) {
	var before unix.Rlimit
	require.NoError(t, unix.Getrlimit(unix.RLIMIT_NPROC, &before))
	stop, changed := make(chan struct{}), make(chan bool)
	go func() {
		seen := false
		for {
			select {
			case <-stop:
				changed <- seen
				return
			default:
				var now unix.Rlimit
				seen = unix.Getrlimit(unix.RLIMIT_NPROC, &now) != nil || now != before || seen
			}
		}
	}()
	own, err := os.ReadDir("/proc/self/task")
	require.NoError(t, err)
	for range 50 {
		tasks, err := measureTasks()
		require.NoError(t, err)
		// The kernel holds root to no limit, so there is nothing to count
		if os.Geteuid() != 0 {
			assert.GreaterOrEqual(t, tasks, uint64(len(own)))
		}
	}
	close(stop)
	assert.False(t, <-changed)
}
