package localrunner

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// waiting returns a server whose runner is asked to stop for a change of the pipelines while a tool is in the middle of running.
func (r *rig) waiting() (runner *Runner, child int, ended <-chan heldEnd) {
	r.t.Helper()
	runner = r.server("one", time.Millisecond)
	_, _, _, ended = r.heldChange(runner)
	child = runner.childPID()
	r.turnOn(runner, r.pipeline("other"))
	runner.sup.poke()
	require.Eventually(r.t, func() bool { return !runner.State().Healthy }, 20*time.Second, 20*time.Millisecond)
	return runner, child, ended
}

// A switch that cannot be read cuts nothing off, and once it can be read again the stop counts.
func TestAStopDuringAWaitCountsOnceItCanBeRead(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner, child, ended := r.waiting()
	r.unreadable.Store(true)
	r.held.Store(true)
	select {
	case end := <-ended:
		t.Fatalf("it was cut off while the switch could not be read: %v", end.err)
	case <-time.After(shutdownDrain + killAfter + 3*checkInterval):
	}
	require.Equal(t, child, runner.childPID())
	r.unreadable.Store(false)
	gone(t, downWithin+3*time.Second, child)
	<-ended
}

// A stop that is lifted while the runner is being cut off has a new runner start, and none stays behind.
func TestAStopLiftedDuringAWaitStartsARunnerAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner, child, ended := r.waiting()
	r.held.Store(true)
	time.Sleep(checkInterval + time.Second)
	r.held.Store(false)
	gone(t, downWithin+3*time.Second, child)
	<-ended
	r.healthy(runner)
	require.NotEqual(t, child, runner.childPID())
}

// A server that shuts down during the wait, with every agent stopped at the same moment, is down as fast as either alone.
func TestAShutdownDuringAWaitWithAStopEndsInTime(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner, child, ended := r.waiting()
	r.held.Store(true)
	time.Sleep(checkInterval)
	began := time.Now()
	runner.Stop()
	require.Less(t, time.Since(began), shutdownDrain+killAfter+3*time.Second)
	gone(t, time.Second, child)
	<-ended
}
