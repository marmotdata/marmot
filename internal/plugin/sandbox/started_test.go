//go:build linux || darwin

package sandbox

import (
	"errors"
	"syscall"
	"testing"
	"time"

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

// Nothing else holds a plugin to the size of its scratch directory, so one that nobody watches is stopped, also when the watchdog broke before the plugin was started.
func TestAPluginThatNobodyWatchesIsStopped(t *testing.T) {
	for name, order := range map[string][]func(l *Launch) error{
		"broken before the start": {func(l *Launch) error { l.giveUp(); return nil }, func(l *Launch) error { return l.Cmd.Start() }},
		"broken after the start":  {func(l *Launch) error { return l.Cmd.Start() }, func(l *Launch) error { l.giveUp(); return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			l := &Launch{capture: &lineCapture{}}
			l.Cmd = l.command("/bin/sleep", "20")
			l.Cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			begin := time.Now()
			for _, step := range order {
				require.NoError(t, step(l))
			}
			assert.ErrorContains(t, l.Cmd.Wait(), "killed")
			assert.Less(t, time.Since(begin), 10*time.Second)
			assert.ErrorContains(t, l.Explain(errors.New("connection closed")), "no longer watch the plugin's limits")
		})
	}
}
