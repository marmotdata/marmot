//go:build unix

package pluginserve

import (
	"context"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One signal asks a serving process to stop and the next to stop at once.
func TestStopSignals(t *testing.T) {
	ctx, cutOff, release := StopSignals(context.Background())
	defer release()
	pid := syscall.Getpid()

	require.NoError(t, syscall.Kill(pid, syscall.SIGTERM))
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the first signal did nothing")
	}
	select {
	case <-cutOff:
		t.Fatal("one signal does not cut anything off")
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, syscall.Kill(pid, syscall.SIGTERM))
	assert.Eventually(t, func() bool {
		select {
		case <-cutOff:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond)
}
