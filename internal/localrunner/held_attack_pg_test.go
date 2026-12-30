package localrunner

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// downWithin is the longest a stop may take to reach a change that is running: until the next look, then what a stopping runner has to end it.
const downWithin = pollInterval + shutdownDrain + killAfter

// While everything is stopped no replica starts a runner, whichever holds the lock, and on resume there is one.
func TestNoReplicaStartsARunnerWhileEverythingIsStopped(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	one := r.server("one", 0)
	r.turnOn(one, s)
	child := r.healthy(one)
	plugins := inGroup(t, child)
	two := r.server("two", 0)
	require.Eventually(t, func() bool { return two.State().Status == StatusWaiting }, 20*time.Second, 20*time.Millisecond)

	r.held.Store(true)
	gone(t, downWithin+time.Second, append(plugins, child)...)
	one.Stop()
	require.Eventually(t, func() bool { return two.State().Status == StatusStopped }, 30*time.Second, 20*time.Millisecond)
	three := r.server("three", 0)
	for until := time.Now().Add(takeoverWait + 2*pollInterval); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		require.Zero(t, two.childPID()+three.childPID())
	}
	r.held.Store(false)
	r.healthy(two)
	assert.Zero(t, three.childPID())
}

// While the switch cannot be read a runner that ends is not started again, and it is once the switch can be read.
func TestNothingStartsWhileTheSwitchCannotBeRead(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	r.unreadable.Store(true)
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	for until := time.Now().Add(2 * pollInterval); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		require.Zero(t, runner.childPID())
	}
	err := runner.MayRunTool(r.ctx, "p", "set_count")
	require.Error(t, err)
	assert.NotEqual(t, codes.PermissionDenied, status.Code(err), "nobody is told that they were stopped")
	r.unreadable.Store(false)
	r.healthy(runner)
	r.held.Store(true)
	for _, source := range []string{"p", "served elsewhere", "gone"} {
		err := runner.MayRunTool(r.ctx, source, "anything")
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		require.ErrorContains(t, err, "every agent is stopped", source)
	}
}

// standing makes call's approval one that alice gave in advance for the counter.
func (r *rig) standing(runner *Runner, call pluginserve.ToolCall) pluginserve.ToolCall {
	r.t.Helper()
	now := time.Now().Truncate(time.Second)
	call.Approval = &pluginserve.Approval{
		ExpiresAt: now.Add(10 * time.Minute), Rule: pluginserve.ApprovalRuleStanding,
		Approvers: []pluginserve.Approver{{UserID: "alice", Name: "alice", ApprovedAt: now.Add(-24 * time.Hour)}},
		Standing:  &pluginserve.Standing{RuleID: "rule-1", Target: "counter", ToolVersion: 1, Until: now.Add(24 * time.Hour), SignedAt: now},
	}
	require.NoError(r.t, runner.Hub().SignApproval(call, call.Approval))
	return call
}

// With the real plugin, the policy file Marmot writes and a real restart: a standing approval runs once, and no more once the file stops taking them.
func TestAStandingApprovalWithTheRealRunner(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	runner := r.server("one", time.Millisecond)
	s := r.pipeline("p")
	r.switchOn(runner, s.ID, "set_count", "put_count", "drop_counter")
	r.servingNow(runner, "p")
	pid := runner.childPID()

	call := r.standing(runner, r.planned(runner, s))
	_, receipt, err := runner.Hub().ExecuteTool(r.ctx, call)
	require.NoError(t, err)
	require.True(t, receipt.Verified(), receipt.Problem)
	assert.Equal(t, "rule-1", receipt.Standing.RuleID)
	assert.Equal(t, "3", r.counter())
	entries := r.audited(runner, call.ID)
	require.Len(t, entries, 3)
	for _, e := range entries[1:] {
		assert.Equal(t, "standing", e.ApprovalRule)
		assert.Equal(t, "rule-1", e.StandingRule)
		assert.Equal(t, []string{"alice (alice)"}, e.Approvers)
	}

	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	runner.sup.mu.Lock()
	runner.sup.running.child.Kill()
	runner.sup.mu.Unlock()
	r.replaced(runner, pid)
	_, _, err = runner.Hub().ExecuteTool(r.ctx, call)
	require.ErrorContains(t, err, "already been used")
	assert.Equal(t, "5", r.counter())

	pid = runner.childPID()
	require.Contains(t, pluginserve.DefaultLocalPolicy, "  standing: true ")
	require.NoError(t, os.WriteFile(runner.policyFile(), []byte(strings.Replace(pluginserve.DefaultLocalPolicy, "  standing: true ", "  standing: false ", 1)), 0o600))
	edited := time.Now()
	fresh := r.planned(runner, s)
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		defer cancel()
		c := r.standing(runner, fresh)
		c.Request.Precondition = "not the counter's" // It never runs: the plugin refuses it as long as the runner lets it through.
		c = r.standing(runner, c)
		_, _, err = runner.Hub().ExecuteTool(ctx, c)
		return err != nil && strings.Contains(err.Error(), "takes no standing approvals")
	}, 30*time.Second, 200*time.Millisecond)
	t.Logf("the edit took %s to count", time.Since(edited).Round(time.Second))
	r.replaced(runner, pid)
	require.ErrorContains(t, func() error {
		_, _, err := runner.Hub().ExecuteTool(r.ctx, r.standing(runner, r.planned(runner, s)))
		return err
	}(), "takes no standing approvals")
	assert.Equal(t, "5", r.counter())
}
