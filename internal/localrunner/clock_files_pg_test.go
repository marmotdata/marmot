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

// usedOnce has a server use an approval and stop, and returns the approval and the file that shows it.
func (r *rig) usedOnce() (used pluginserve.ToolCall, file string) {
	r.t.Helper()
	s := r.pipeline("p")
	first := r.server("one", time.Millisecond)
	r.turnOn(first, s)
	r.healthy(first)
	used = r.approved(first, r.call("p", 3, "once"), time.Now(), "bob")
	require.NoError(r.t, r.execute(first, used))
	file = filepath.Join(first.auditDir(), first.auditFile)
	first.Stop()
	return used, file
}

func (r *rig) sql(query string, args ...any) {
	r.t.Helper()
	tag, err := r.db.Exec(r.ctx, query, args...)
	require.NoError(r.t, err)
	require.Positive(r.t, tag.RowsAffected())
}

// restarted starts the server again and returns it once its runner answers.
func (r *rig) restarted(replica string) *Runner {
	r.t.Helper()
	again := r.server(replica, time.Millisecond)
	r.healthy(again)
	return again
}

// A file that the database does not know shows what was used, however old the file's own time says it is.
func TestAnUnlistedFileCountsWhateverItsTimeSays(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	used, file := r.usedOnce()
	r.sql(`DELETE FROM local_runner_audit WHERE file = $1`, filepath.Base(file))
	old := time.Now().Add(-48 * time.Hour)
	require.NoError(t, os.Chtimes(file, old, old))
	require.ErrorContains(t, r.execute(r.restarted("one"), used), "already been used")
}

// An old file of this server's own that somebody tidied away is no harm, and what is approved from then on runs.
func TestAnOldFileThatWasTidiedAwayIsNoFault(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	_, file := r.usedOnce()
	r.restarted("one").Stop()
	r.sql(`UPDATE local_runner_audit SET updated_at = NOW() - interval '3 hours' WHERE file = $1`, filepath.Base(file))
	require.NoError(t, os.Remove(file))
	again := r.restarted("one")
	assert.Empty(t, again.State().AuditFaults)
	require.NoError(t, r.execute(again, r.approved(again, r.call("p", 4, "next"), time.Now(), "bob")))
}

// An approval used on one machine stays used on the next, which cannot read the first one's file, also when the database's clock was behind while it was used.
func TestAUsedApprovalStaysUsedOnAnotherMachineWhenTheDatabasesClockWasBehind(t *testing.T) {
	t.Parallel()
	for name, behind := range map[string]string{"control: it was right": "0 hours", "three hours behind": "3 hours"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			used, _ := r.usedOnce()
			r.sql(`UPDATE local_runner_audit SET updated_at = updated_at - $1::text::interval`, behind)
			require.ErrorContains(t, r.execute(r.restarted("two"), used), "approve it again")
		})
	}
}
