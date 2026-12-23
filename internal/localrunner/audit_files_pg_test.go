package localrunner

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// writtenAudit writes an audit file of replica's with one line of each time, and its record as of the last.
func (r *rig) writtenAudit(runner *Runner, replica, name string, times ...time.Time) string {
	r.t.Helper()
	require.NoError(r.t, os.MkdirAll(runner.auditDir(), 0o700))
	path := filepath.Join(runner.auditDir(), name)
	l, err := pluginserve.OpenAuditLog(path)
	require.NoError(r.t, err)
	for _, at := range times {
		require.NoError(r.t, l.Append(pluginserve.AuditEntry{Time: at, Event: pluginserve.AuditToolRead}))
	}
	require.NoError(r.t, l.Close())
	lines, head, err := pluginserve.CheckAuditFile(path, pluginserve.AuditFile{})
	require.NoError(r.t, err)
	_, err = r.db.Exec(r.ctx, `INSERT INTO local_runner_audit (file, replica_id, head, lines, updated_at) VALUES ($1, $2, $3, $4, $5)`, name, replica, head, lines, times[len(times)-1])
	require.NoError(r.t, err)
	return path
}

// A file that is gone cannot show what was used, so approvals from before its last line are refused, and for another server's all those from before it was missed. Only one of this server's own that was written to lately is a fault.
func TestAMissingAuditFileRefusesWhatCameBeforeItsLastLine(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		replica string
		ago     time.Duration
		fault   bool
	}{
		"another server's": {"two", time.Minute, false},
		"tidied away":      {"one", 3 * time.Hour, false},
		"lately written":   {"one", time.Minute, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			runner := r.server("one", time.Millisecond)
			last := time.Now().Add(-tc.ago).Truncate(time.Second)
			path := r.writtenAudit(runner, tc.replica, "local-runner-a.jsonl", last)
			r.writtenAudit(runner, "one", "local-runner-b.jsonl", time.Now())
			require.NoError(t, os.Remove(path))

			began := time.Now()
			a, err := runner.nextAudit(r.ctx)
			require.NoError(t, err)
			faults, err := auditFaults(r.ctx, r.db)
			require.NoError(t, err)
			if tc.fault {
				assert.Len(t, faults, 1)
				assert.False(t, a.ApprovedAfter.Before(began), "nothing given before it was found counts")
				return
			}
			assert.Empty(t, faults)
			if tc.replica != "one" {
				assert.False(t, a.ApprovedAfter.Before(began.Add(clockSlack)), "%s", a.ApprovedAfter)
				again, err := runner.nextAudit(r.ctx)
				require.NoError(t, err)
				assert.WithinDuration(t, a.ApprovedAfter, again.ApprovedAfter, time.Millisecond, "a later start does not refuse what was approved since")
				return
			}
			assert.True(t, a.ApprovedAfter.Equal(last.Add(clockSlack)), "%s", a.ApprovedAfter)
		})
	}
}

// A file a month older than the newest is not read back, and one a little younger is. It says so itself: neither its record's date nor the file's counts, and one that does not end as recorded is read whatever it says.
func TestOnlyAnAuditFileMuchOlderThanTheNewestIsNotReadBack(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner := r.server("one", time.Millisecond)
	now := time.Now()
	r.writtenAudit(runner, "one", "local-runner-old.jsonl", now.Add(-auditKeptFor-time.Hour))
	young := r.writtenAudit(runner, "one", "local-runner-young.jsonl", now.Add(-auditKeptFor+time.Hour))
	changed := r.writtenAudit(runner, "one", "local-runner-changed.jsonl", now, now.Add(-auditKeptFor-time.Hour))
	require.NoError(t, os.Chtimes(young, now.AddDate(-1, 0, 0), now.AddDate(-1, 0, 0)))
	_, err := r.db.Exec(r.ctx, `UPDATE local_runner_audit SET head = 'another' WHERE file = $1`, filepath.Base(changed))
	require.NoError(t, err)
	_, err = r.db.Exec(r.ctx, `UPDATE local_runner_audit SET updated_at = NOW() - interval '1 year' WHERE file = $1`, filepath.Base(young))
	require.NoError(t, err)
	newest := r.writtenAudit(runner, "one", "local-runner-z.jsonl", now)

	a, err := runner.nextAudit(r.ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{young, newest}, a.SpentIn)
	faults, err := auditFaults(r.ctx, r.db)
	require.NoError(t, err)
	require.Len(t, faults, 1)
	assert.Equal(t, filepath.Base(changed), faults[0].File)
}

// A file that has grown long is followed by a new one, which names it, and is still read back.
func TestALongAuditFileIsNotWrittenToAgain(t *testing.T) {
	r := newRig(t)
	runner := r.server("one", time.Millisecond)
	now := time.Now()
	path := r.writtenAudit(runner, "one", "local-runner-a.jsonl", now, now, now)
	runner.auditFile = filepath.Base(path)
	a, err := runner.nextAudit(r.ctx)
	require.NoError(t, err)
	assert.Equal(t, path, a.Path, "control: a short one is gone on with")

	was := maxAuditLines
	maxAuditLines = 3
	t.Cleanup(func() { maxAuditLines = was })
	a, err = runner.nextAudit(r.ctx)
	require.NoError(t, err)
	assert.NotEqual(t, path, a.Path)
	assert.Equal(t, filepath.Base(path), a.PrevFile)
	assert.Equal(t, []string{path}, a.SpentIn)
}
