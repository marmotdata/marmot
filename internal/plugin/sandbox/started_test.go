//go:build linux || darwin

package sandbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The watchdog measures nothing of a process it does not hear of, so a Go release that no longer asks the context has to fail here.
func TestALaunchKnowsWhenItsCommandWasStarted(t *testing.T) {
	l := &Launch{}
	missing := l.command("/nonexistent/program")
	require.Error(t, missing.Start())
	assert.Nil(t, l.started.Load(), "nothing was started")

	cmd := l.command("/bin/sh", "-c", "exit 0")
	assert.Nil(t, l.started.Load(), "not before it is started")
	require.NoError(t, cmd.Start())
	assert.Same(t, cmd, l.started.Load())
	require.NoError(t, cmd.Wait())
}
