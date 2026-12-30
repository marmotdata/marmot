package localrunner

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
)

// A stop reaches a change in the middle of running just as fast when the runner was already waiting for that change to finish, because something was switched on or off a moment before.
func TestAStopReachesARunnerThatIsWaitingToBeReplaced(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(r *rig, runner *Runner, s *runs.Schedule){
		"another pipeline was switched on": func(r *rig, runner *Runner, _ *runs.Schedule) { r.turnOn(runner, r.pipeline("other")) },
		"its tools were switched off":      func(r *rig, runner *Runner, s *runs.Schedule) { r.switchOn(runner, s.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			runner := r.server("one", time.Millisecond)
			s, _, let, ended := r.heldChange(runner)
			child := runner.childPID()
			change(r, runner, s)
			runner.sup.poke()
			require.Eventually(t, func() bool { return !runner.State().Healthy }, 20*time.Second, 20*time.Millisecond, "it waits for the change to finish")

			r.held.Store(true)
			runner.sup.poke()
			gone(t, downWithin+3*time.Second, child)
			select {
			case <-ended:
			default:
				let()
				<-ended
			}
		})
	}
}
