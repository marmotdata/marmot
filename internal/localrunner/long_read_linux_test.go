package localrunner

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reading starts a server that is held up while it reads its audit log, until let is called. What holds it up is a pipe in the place of a file.
func (r *rig) reading() (runner *Runner, let func()) {
	r.t.Helper()
	s := r.pipeline("p")
	runner = r.server("one", time.Millisecond)
	require.NoError(r.t, os.MkdirAll(runner.auditDir(), 0o700))
	path := filepath.Join(runner.auditDir(), "local-runner-a.jsonl")
	require.NoError(r.t, syscall.Mkfifo(path, 0o600))
	let = func() {
		if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
		_ = os.Remove(path)
	}
	r.t.Cleanup(let)
	r.turnOn(runner, s)
	require.Eventually(r.t, func() bool { return strings.Contains(runner.State().Message, "reads its audit log") }, 10*time.Second, 10*time.Millisecond, "%+v", runner.State())
	time.Sleep(300 * time.Millisecond)
	return runner, let
}

func (r *rig) keys() (n int) {
	r.t.Helper()
	require.NoError(r.t, r.db.QueryRow(r.ctx, `SELECT count(*) FROM service_account_api_keys k JOIN service_accounts a ON a.id = k.service_account_id WHERE a.is_system`).Scan(&n))
	return n
}

// Reading for longer than the database's limit is no failure.
func TestAReadLongerThanTheDatabasesLimitStillStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner, let := r.reading()
	time.Sleep(prepareTimeout + time.Second)
	let()
	r.healthy(runner)
}

// A server that loses the lock while it reads neither starts a runner nor replaces the credential of the one that has taken over.
func TestALockLostDuringALongReadStartsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	one, let := r.reading()
	_, err := r.db.Exec(r.ctx, `SELECT pg_terminate_backend($1)`, r.lockHolder())
	require.NoError(t, err)
	two := r.server("two", 0) // It waits as long as a real one before it starts.
	child := r.healthy(two)
	let()
	for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		require.Zero(t, one.childPID())
	}
	assert.Equal(t, child, two.childPID())
	assert.True(t, two.State().Healthy)
	assert.Equal(t, 1, r.keys())
	_, err = r.plan(two, "p")
	require.NoError(t, err)
}

// A server told to shut down while it reads starts nothing any more and gives the lock up.
func TestAShutdownDuringALongReadStartsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner, let := r.reading()
	stopped := make(chan struct{})
	go func() { runner.Stop(); close(stopped) }()
	time.Sleep(300 * time.Millisecond)
	let()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("it did not stop")
	}
	assert.Zero(t, runner.childPID())
	// Postgres frees it once it has noticed that the connection is closed
	assert.Eventually(t, func() bool { return r.lockHolder() == 0 }, 5*time.Second, 20*time.Millisecond)
	assert.Zero(t, r.keys())
}

// A stop of every agent while it reads: no tool gets through, and the runner is down within the time a poll and a stop take.
func TestAStopDuringALongReadEndsWithNoRunner(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner, let := r.reading()
	r.held.Store(true)
	runner.sup.poke()
	let()
	require.Eventually(t, func() bool { return runner.State().Status == StatusStopped }, downWithin+3*time.Second, 10*time.Millisecond, "%+v", runner.State())
	assert.Zero(t, runner.childPID())
	r.held.Store(false)
	r.healthy(runner)
}

// A server that comes back after another one missed its file reads that file again, blames nobody, and both go on refusing what either saw used while new approvals run.
func TestAServerComesBackAfterItsFileWasMissed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first, _ := r.usedOnce()
	two := r.restarted("two")
	require.ErrorContains(t, r.execute(two, first), "approve it again")
	time.Sleep(clockSlack + 2*time.Second)
	second := r.approved(two, r.call("p", 4, "twice"), time.Now(), "bob")
	require.NoError(t, r.execute(two, second))
	two.Stop()

	one := r.restarted("one")
	require.Error(t, r.execute(one, first))
	require.Error(t, r.execute(one, second))
	assert.Empty(t, one.State().AuditFaults)
	time.Sleep(clockSlack + 2*time.Second)
	require.NoError(t, r.execute(one, r.approved(one, r.call("p", 5, "thrice"), time.Now(), "bob")))
	one.Stop()

	two = r.restarted("two")
	require.Error(t, r.execute(two, second))
	require.Error(t, r.execute(two, first))
	assert.Empty(t, two.State().AuditFaults)
}
