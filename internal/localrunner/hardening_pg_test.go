//go:build linux

package localrunner

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func (r *rig) call(source string, n int, id string) pluginserve.ToolCall {
	entry, err := plugin.GetRegistry().Get("faketools")
	require.NoError(r.t, err)
	return pluginserve.ToolCall{Source: source, ID: id, ManifestDigest: pluginsdk.ManifestDigest(entry.Meta.Tools),
		Request: pluginsdk.ToolRequest{Tool: "set_count", Params: map[string]any{"count": n}, Identity: "user:alice", Origin: "task_run:1", Precondition: "v1"}}
}

// approved signs an approval of c, for its pipeline as it is now, given at a time by as many people.
func (r *rig) approved(runner *Runner, c pluginserve.ToolCall, at time.Time, people ...string) pluginserve.ToolCall {
	r.t.Helper()
	s, err := r.schedules.GetScheduleByName(r.ctx, c.Source)
	require.NoError(r.t, err)
	c.Binding, err = runner.Binding(r.ctx, s.ID)
	require.NoError(r.t, err)
	a := &pluginserve.Approval{ExpiresAt: time.Now().Add(10 * time.Minute)}
	for _, p := range people {
		a.Approvers = append(a.Approvers, pluginserve.Approver{UserID: p, Name: p, ApprovedAt: at})
	}
	require.NoError(r.t, runner.Hub().SignApproval(c, a))
	c.Approval = a
	return c
}

func (r *rig) execute(runner *Runner, c pluginserve.ToolCall) error {
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	hub := runner.Hub()
	if hub == nil {
		return fmt.Errorf("no hub")
	}
	_, _, err := hub.ExecuteTool(ctx, c)
	return err
}

func (r *rig) chainProblems(runner *Runner) []string {
	files, err := AuditFiles(r.ctx, r.db)
	require.NoError(r.t, err)
	chain, err := pluginserve.VerifyAuditChain(runner.auditDir(), files)
	require.NoError(r.t, err)
	return chain.Problems
}

// killAnd kills the child, does something to its audit file before the next one starts and waits for that.
func (r *rig) killAnd(runner *Runner, harm func(path string)) {
	r.t.Helper()
	path := filepath.Join(runner.auditDir(), runner.auditFile)
	pid := runner.childPID()
	runner.sup.mu.Lock()
	c := runner.sup.running.child
	// Held until the harm is done, so the next child cannot have looked yet.
	c.Kill()
	<-c.Done()
	harm(path)
	runner.sup.mu.Unlock()
	require.Eventually(r.t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 25*time.Second, 20*time.Millisecond, "state: %+v", runner.State())
}

func TestHarmToTheAuditFileIsKeptAndSpentApprovalsStaySpent(t *testing.T) {
	t.Parallel()
	for name, harm := range map[string]func(t *testing.T, path string){
		"cut short": func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, bytes.SplitAfter(data, []byte("\n"))[0], 0o600)) //nolint:gosec // G703: the test's own directory
		},
		"emptied":              func(t *testing.T, path string) { require.NoError(t, os.WriteFile(path, nil, 0o600)) }, //nolint:gosec // G703: the test's own directory
		"deleted":              func(t *testing.T, path string) { require.NoError(t, os.Remove(path)) },
		"written over halfway": func(t *testing.T, path string) { appendTo(t, path, `{"time":"2026-`) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			s := r.pipeline("p")
			runner := r.server("one", time.Millisecond)
			r.turnOn(runner, s)
			r.healthy(runner)
			spent := r.approved(runner, r.call("p", 3, "once"), time.Now(), "bob")
			require.NoError(t, r.execute(runner, spent))
			require.ErrorContains(t, r.execute(runner, spent), "already been used")
			require.Eventually(t, func() bool { return len(r.chainProblems(runner)) == 0 }, 5*time.Second, 50*time.Millisecond)
			harmed := runner.auditFile

			r.killAnd(runner, func(path string) { harm(t, path) })
			require.Error(t, r.execute(runner, spent), "a spent approval works again")
			require.NotEmpty(t, r.chainProblems(runner))

			faults := runner.State().AuditFaults
			require.Len(t, faults, 1)
			assert.Equal(t, harmed, faults[0].File)
			assert.NotEmpty(t, faults[0].Message)
			// One given before the harm was found and never used is refused too, since nothing can tell the two apart.
			require.ErrorContains(t, r.execute(runner, r.approved(runner, r.call("p", 5, "unused"), time.Now().Add(-time.Minute), "bob")), "approve it again")

			// However much is written afterwards.
			for i := range 8 {
				require.NoError(t, r.execute(runner, r.approved(runner, r.call("p", i, fmt.Sprint("later", i)), time.Now().Add(clockSlack+2*time.Second), "bob")))
			}
			time.Sleep(500 * time.Millisecond)
			problems := r.chainProblems(runner)
			require.NotEmpty(t, problems, "the record of the harm was overwritten")
			assert.Contains(t, strings.Join(problems, "; "), harmed)
		})
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0) //nolint:gosec // G304: the test's own directory
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

func (r *rig) rename(s *runs.Schedule, name string) {
	r.t.Helper()
	_, err := r.schedules.UpdateSchedule(r.ctx, s.ID, name, s.PluginID, s.Config, s.CronExpression, s.Enabled, false, false)
	require.NoError(r.t, err)
}

func TestRenamingAPipelineKeepsTheRulesForItsOldName(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("prod")
	runner := r.server("one", time.Millisecond)
	require.NoError(t, os.MkdirAll(runner.opts.Dir, 0o700))
	require.NoError(t, os.WriteFile(runner.policyFile(), []byte("sources: {prod: {tools: {set_count: {approvals: 2}}}, gone: {tools: {whatever: {approvals: 2}}}}\n"), 0o600))
	r.turnOn(runner, s)
	pid := r.healthy(runner)

	r.rename(s, "renamed")
	// Saving the tools again under the new name does not shake the old one off either.
	r.turnOn(runner, s)
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 30*time.Second, 20*time.Millisecond)
	require.ErrorContains(t, r.execute(runner, r.approved(runner, r.call("renamed", 7, "a"), time.Now(), "bob")), "2 distinct approvers")
	require.NoError(t, r.execute(runner, r.approved(runner, r.call("renamed", 7, "b"), time.Now(), "bob", "eve")))

	pid = runner.childPID()
	require.NoError(t, os.WriteFile(runner.policyFile(), []byte("deny: [\"prod/*\"]\n"), 0o600))
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 30*time.Second, 20*time.Millisecond)
	require.ErrorContains(t, r.execute(runner, r.approved(runner, r.call("renamed", 8, "c"), time.Now(), "bob", "eve")), "not allowed")
}

func TestASwitchedOffToolIsNotRouted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	r.healthy(runner)
	c := r.approved(runner, r.call("p", 3, "a"), time.Now(), "bob")
	// Another tool or a trigger keeps the pipeline on, and nothing tells the runner to look again.
	_, err := r.db.Exec(r.ctx, `UPDATE pipeline_tools SET tools = '{other}'`)
	require.NoError(t, err)
	require.ErrorContains(t, r.execute(runner, c), "switched off")
	require.NoFileExists(t, r.state)
}

func TestFilesOthersCouldHaveWrittenAreRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	require.NoError(t, os.MkdirAll(runner.auditDir(), 0o700))
	loose := filepath.Join(t.TempDir(), "elsewhere.yaml")
	require.NoError(t, os.WriteFile(loose, []byte("defaults: {approvals: 0}\n"), 0o600))
	require.NoError(t, os.Symlink(loose, runner.policyFile()))
	r.turnOn(runner, s)
	refused := func(status Status, message string) {
		t.Helper()
		require.Eventually(t, func() bool {
			return runner.State().Status == status && !runner.State().Healthy && bytes.Contains([]byte(runner.State().Message), []byte(message))
		}, 30*time.Second, 50*time.Millisecond, "state: %+v", runner.State())
	}
	refused(StatusPolicyInvalid, "link")

	require.NoError(t, os.Remove(runner.policyFile()))
	require.NoError(t, os.WriteFile(runner.policyFile(), nil, 0o600))
	require.NoError(t, os.Chmod(runner.policyFile(), 0o666)) //nolint:gosec // G302: the fault under test
	refused(StatusPolicyInvalid, "writable")

	require.NoError(t, os.Chmod(runner.policyFile(), 0o600))
	require.NoError(t, os.Chmod(runner.auditDir(), 0o777)) //nolint:gosec // G302: the fault under test
	refused(StatusLeading, "writable")
	require.NoError(t, os.Chmod(runner.auditDir(), 0o700)) //nolint:gosec // G302: a directory
	r.healthy(runner)
}

func TestALockInAnotherDatabaseIsNotTheLock(t *testing.T) {
	t.Parallel()
	ours, other := newRig(t), &rig{t: t, ctx: context.Background(), db: pgtest.TempDB(t)}
	runner := ours.idleServer("one")
	locker := runner.sup.locker.(pgLocker)
	locker.dsn = other.dsn()
	l, err := locker.TryLock(ours.ctx)
	if err == nil {
		l.Release()
	}
	require.ErrorContains(t, err, "not the database Marmot uses")
}

func TestALockThatCannotBeLookedUpStopsTheRunner(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	main, err := pgxpool.New(r.ctx, r.dsn())
	require.NoError(t, err)
	held, err := pgLocker{main: main, dsn: r.dsn()}.TryLock(r.ctx)
	require.NoError(t, err)
	defer held.Release()
	require.NoError(t, held.Check(r.ctx))

	// Its own connection is still fine; it is Marmot's that cannot say.
	main.Close()
	require.Error(t, held.Check(r.ctx))
	require.NotZero(t, r.lockHolder())
}

// saying is a pipeline whose plugin has a password and says more than it should, as say in the fake plugin describes.
func (r *rig) saying(name string, say map[string]any) *runs.Schedule {
	r.t.Helper()
	stored := &runs.Schedule{PluginID: "faketools", Config: map[string]any{"state_file": r.state, "password": secretSetting, "say": say}}
	require.NoError(r.t, runs.EncryptScheduleConfig(stored, r.encryptor))
	require.NotEqual(r.t, secretSetting, stored.Config["password"])
	s, err := r.schedules.CreateSchedule(r.ctx, name, "faketools", stored.Config, "0 3 * * *", true, false, false, nil)
	require.NoError(r.t, err)
	return s
}

func TestALongAnswerIsNotTakenForHarmNorHidesAny(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.saying("p", map[string]any{"plan": "{long}"})
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	r.servingNow(runner, "p")
	require.NoError(t, r.execute(runner, r.approved(runner, r.call("p", 3, "evil-id"), time.Now(), "bob")))
	unused := r.approved(runner, r.call("p", 4, "unused"), time.Now(), "bob")
	require.Eventually(t, func() bool { return len(r.chainProblems(runner)) == 0 }, 5*time.Second, 50*time.Millisecond, "nobody touched the file")

	r.killAnd(runner, func(string) {})
	r.servingNow(runner, "p")
	require.Empty(t, runner.State().AuditFaults, "an ordinary restart reports no damage")
	require.NoError(t, r.execute(runner, unused), "an approval not used yet still holds after it")
	require.Eventually(t, func() bool { return len(r.chainProblems(runner)) == 0 }, 5*time.Second, 50*time.Millisecond)

	r.killAnd(runner, func(path string) {
		data, err := os.ReadFile(path) //nolint:gosec // G304: the test's own directory
		require.NoError(t, err)
		require.Contains(t, string(data), "evil-id")
		require.NoError(t, os.WriteFile(path, bytes.ReplaceAll(data, []byte("evil-id"), []byte("good-id")), 0o600)) //nolint:gosec // G703: the test's own directory
	})
	assert.NotEmpty(t, r.chainProblems(runner), "an edit after the long answer is noticed")
	assert.NotEmpty(t, runner.State().AuditFaults)
}

func TestRulesForEveryNameSurviveRenames(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("first")
	runner := r.server("one", time.Millisecond)
	r.withPolicy(runner, "deny: [\"locked/*\"]\nsources: {prod: {tools: {set_count: {approvals: 2}}}}\n")
	r.turnOn(runner, s)
	r.healthy(runner)
	rename := func(name string) {
		t.Helper()
		pid := runner.childPID()
		r.rename(s, name)
		require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 40*time.Second, 20*time.Millisecond)
	}
	rename("prod")
	rename("prod-eu")
	require.ErrorContains(t, r.execute(runner, r.approved(runner, r.call("prod-eu", 3, "a"), time.Now(), "bob")), "2 distinct approvers")
	require.NoError(t, r.execute(runner, r.approved(runner, r.call("prod-eu", 3, "b"), time.Now(), "bob", "eve")))
	rename("locked")
	rename("last")
	require.ErrorContains(t, r.execute(runner, r.approved(runner, r.call("last", 4, "c"), time.Now(), "bob", "eve")), "not allowed")
	assert.Equal(t, "3", r.counter())

	// With more names than are kept nothing runs, and whoever looks is told why and what to do.
	for i := range 25 {
		r.rename(s, fmt.Sprint("name ", i))
	}
	require.Eventually(t, func() bool {
		problems := runner.State().Problems
		return len(problems) == 1 && strings.Contains(problems[0].Message, "switch everything off and on again")
	}, 40*time.Second, 20*time.Millisecond)
	require.ErrorContains(t, runner.MayRunTool(r.ctx, "name 24", "set_count"), "too many")
}

func TestAPluginsCredentialsAreKeptOutOfEveryRecord(t *testing.T) {
	logs := captureLogs(t)
	r := newRig(t)
	s := r.saying("p", map[string]any{"error": "dial amqp://svc:{password}@rabbit:5672: connection refused"})
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	r.servingNow(runner, "p")
	svc, _, who := r.actions(runner)
	p := r.ask(svc, "p", "set_count", map[string]any{"count": 3})
	p, err := svc.Approve(r.ctx, who, p.ID, p.Version, "")
	require.NoError(t, err)
	assert.True(t, p.OutcomeUnknown)
	assert.Contains(t, p.Error, "dial amqp://svc:[redacted]@rabbit:5672")
	var row, events string
	require.NoError(t, r.db.QueryRow(r.ctx, `SELECT to_jsonb(p)::text FROM task_action_proposals p WHERE id = $1`, p.ID).Scan(&row))
	require.NoError(t, r.db.QueryRow(r.ctx, `SELECT string_agg(body, ' ') FROM task_action_events`).Scan(&events))
	audit, err := os.ReadFile(filepath.Join(runner.auditDir(), runner.auditFile))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return strings.Contains(logs.String(), "Served tool") }, 5*time.Second, 20*time.Millisecond)
	for what, text := range map[string]string{"the change": row, "the action log": events, "the audit file": string(audit), "the server's log": logs.String()} {
		assert.Contains(t, text, "[redacted]", what)
		assert.NotContains(t, text, secretSetting, what)
	}
	assert.NotContains(t, string(p.ExecuteReceipt), secretSetting)
}

// Whoever looks is told of the harm from the moment it is found, not at the next look at what is switched on.
func TestHarmIsShownAsSoonAsItIsFound(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner := r.server("one", time.Hour)
	_, err := r.db.Exec(r.ctx, `INSERT INTO local_runner_audit (file, replica_id) VALUES ('local-runner-one-1.jsonl', 'one')`)
	require.NoError(t, err)
	require.Empty(t, runner.State().AuditFaults)
	require.NoError(t, runner.markHarmed(r.ctx, "local-runner-one-1.jsonl", "it was cut short"))
	assert.Len(t, runner.State().AuditFaults, 1)
}
