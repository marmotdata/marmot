//go:build linux

package localrunner

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

type heldEnd struct {
	receipt *pluginserve.ToolReceipt
	err     error
}

// heldChange starts a change on a new pipeline that stays in the middle until let go, and returns once it is there.
func (r *rig) heldChange(runner *Runner) (s *runs.Schedule, id string, let func(), ended <-chan heldEnd) {
	r.t.Helper()
	hold := filepath.Join(filepath.Dir(r.state), "hold")
	require.NoError(r.t, os.WriteFile(hold, nil, 0o600))
	s, err := r.schedules.CreateSchedule(r.ctx, "p", "faketools", map[string]any{"state_file": r.state, "hold_file": hold}, "0 3 * * *", true, false, false, nil)
	require.NoError(r.t, err)
	require.NoError(r.t, os.WriteFile(r.state, []byte("5"), 0o600))
	r.switchOn(runner, s.ID, "set_count", "put_count")
	r.servingNow(runner, "p")

	call, hub := r.planned(runner, s), runner.Hub()
	done := make(chan heldEnd, 1)
	go func() {
		_, receipt, err := hub.ExecuteTool(r.ctx, call)
		done <- heldEnd{receipt, err}
	}()
	require.Eventually(r.t, func() bool { _, err := os.Stat(hold + ".reached"); return err == nil }, 10*time.Second, 20*time.Millisecond)
	return s, call.ID, func() { require.NoError(r.t, os.Remove(hold)) }, done
}

// A runner is replaced when what is switched on changes and stopped when nothing is. A change it is in the middle of finishes first, and nothing new is taken meanwhile.
func TestARunningChangeFinishesBeforeTheRunnerIsReplaced(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(r *rig, runner *Runner, s *runs.Schedule){
		"another pipeline is switched on": func(r *rig, runner *Runner, _ *runs.Schedule) { r.turnOn(runner, r.pipeline("other")) },
		"its own tools are switched off":  func(r *rig, runner *Runner, s *runs.Schedule) { r.switchOn(runner, s.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			runner := r.server("one", time.Millisecond)
			s, id, let, ended := r.heldChange(runner)
			child := runner.childPID()
			call := r.planned(runner, s)

			change(r, runner, s)
			runner.sup.poke()
			require.Eventually(t, func() bool { return !runner.State().Healthy }, 20*time.Second, 20*time.Millisecond, "the runner is asked to stop")
			require.Eventually(t, func() bool {
				_, _, err := runner.Hub().PlanTool(r.ctx, call)
				return err != nil
			}, 5*time.Second, 20*time.Millisecond, "it takes nothing new")
			// Longer than a stopping server would give it.
			select {
			case end := <-ended:
				t.Fatalf("the change was cut off: %v", end.err)
			case <-time.After(shutdownDrain + killAfter + time.Second):
			}
			assert.Equal(t, child, runner.childPID())

			let()
			end := <-ended
			require.NoError(t, end.err)
			assert.True(t, end.receipt.Verified(), end.receipt.Problem)
			assert.Equal(t, "3", r.counter())
			entries := r.audited(runner, id)
			require.NotEmpty(t, entries)
			assert.Equal(t, pluginserve.AuditToolExecute, entries[len(entries)-1].Event)
			assert.Empty(t, entries[len(entries)-1].Error)
			gone(t, 10*time.Second, child)
			if name == "another pipeline is switched on" {
				r.healthy(runner)
				_, err := r.plan(runner, "other")
				require.NoError(t, err)
			}
		})
	}
}

// A server that stops cannot wait as long, so it cuts the change off after a few seconds. The runner still ends its plugins and writes down that the change did not finish.
func TestAStoppingServerCutsAChangeOffAfterAWhile(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner := r.server("one", time.Millisecond)
	_, id, _, ended := r.heldChange(runner)
	child := runner.childPID()
	plugins := inGroup(t, child)
	require.NotEmpty(t, plugins)

	began := time.Now()
	runner.Stop()
	took := time.Since(began)
	assert.GreaterOrEqual(t, took, shutdownDrain)
	assert.Less(t, took, shutdownDrain+killAfter+2*time.Second)
	require.Error(t, (<-ended).err)
	gone(t, time.Second, append(plugins, child)...)
	assert.Equal(t, "5", r.counter())
	entries := r.audited(runner, id)
	require.NotEmpty(t, entries)
	last := entries[len(entries)-1]
	assert.Equal(t, pluginserve.AuditToolExecute, last.Event, "how it ended is written down")
	assert.NotEmpty(t, last.Error)
}

// Everybody's stop reaches a change in the middle of running within seconds, whichever replica it was asked of, and the runner stays down through a restart of the server until they are resumed.
func TestAStopReachesTheRunnerAndOutlivesARestart(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner := r.server("one", time.Millisecond)
	s, id, _, ended := r.heldChange(runner)
	child, call, hub := runner.childPID(), r.planned(runner, s), runner.Hub()

	r.held.Store(true)
	_, _, err := hub.ExecuteTool(r.ctx, call)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	require.ErrorContains(t, err, "every agent is stopped", "at once, before the runner has heard")
	_, _, err = hub.PlanTool(r.ctx, call)
	require.ErrorContains(t, err, "every agent is stopped")

	select {
	case end := <-ended:
		require.Error(t, end.err)
	case <-time.After(pollInterval + shutdownDrain + killAfter + 2*time.Second):
		t.Fatal("the change still runs")
	}
	gone(t, 5*time.Second, child)
	assert.Equal(t, "5", r.counter())
	entries := r.audited(runner, id)
	require.NotEmpty(t, entries)
	assert.NotEmpty(t, entries[len(entries)-1].Error, "how it ended is written down")
	require.Eventually(t, func() bool { return runner.State().Status == StatusStopped }, 5*time.Second, 20*time.Millisecond)

	runner.Stop()
	again := r.server("one", time.Millisecond)
	require.Eventually(t, func() bool { return again.State().Status == StatusStopped }, 10*time.Second, 20*time.Millisecond)
	assert.Zero(t, again.childPID())
	r.held.Store(false)
	r.healthy(again)
}

// While nobody can tell whether the agents are stopped, nothing new is sent, and what runs is left alone.
func TestASwitchThatCannotBeReadHoldsNewCallsOnly(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner := r.server("one", time.Millisecond)
	s, _, let, ended := r.heldChange(runner)
	child, call, hub := runner.childPID(), r.planned(runner, s), runner.Hub()
	r.unreadable.Store(true)
	_, _, err := hub.ExecuteTool(r.ctx, call)
	require.True(t, pluginserve.IsNotSent(err), err)
	time.Sleep(pollInterval + 2*time.Second)
	assert.Equal(t, child, runner.childPID())
	let()
	require.NoError(t, (<-ended).err)
}
