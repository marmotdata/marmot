//go:build linux && (amd64 || arm64)

package sandbox

import (
	"os"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// Go may need a new thread at any moment, also while the user's processes are counted, and ends the process when it gets none. A goroutine that ends on a thread of its own takes the thread with it, so here it always needs one.
func TestCountingTasksLeavesRoomForThreads(t *testing.T) {
	var before unix.Rlimit
	require.NoError(t, unix.Getrlimit(unix.RLIMIT_NPROC, &before))
	stop, lowered := make(chan struct{}), make(chan bool)
	go func() {
		seen := false
		for {
			var now unix.Rlimit
			seen = unix.Getrlimit(unix.RLIMIT_NPROC, &now) != nil || now != before || seen
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				runtime.LockOSThread()
			}()
			<-ended
			select {
			case <-stop:
				lowered <- seen
				return
			default:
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
			assert.GreaterOrEqual(t, tasks+countMargin, uint64(len(own)))
		}
	}
	close(stop)
	assert.False(t, <-lowered, "the limit of the process that asks is never touched")
}
