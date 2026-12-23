package localrunner

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// An approval that was used stays used over two restarts when the database's clock was three hours behind while it was used and is right again since.
func TestAUsedApprovalStaysUsedWhenTheDatabasesClockWasBehind(t *testing.T) {
	t.Parallel()
	for name, behind := range map[string]string{"control: it was right": "0 hours", "three hours behind": "3 hours"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			s := r.pipeline("p")
			first := r.server("one", time.Millisecond)
			r.turnOn(first, s)
			r.healthy(first)
			used := r.approved(first, r.call("p", 3, "once"), time.Now(), "bob")
			require.NoError(t, r.execute(first, used))
			first.Stop()
			// What a clock that was behind leaves in the records.
			_, err := r.db.Exec(r.ctx, `UPDATE local_runner_audit SET updated_at = updated_at - $1::text::interval`, behind)
			require.NoError(t, err)

			second := r.server("one", time.Millisecond)
			r.healthy(second)
			require.ErrorContains(t, r.execute(second, used), "already been used", "after one restart")
			second.Stop()

			third := r.server("one", time.Millisecond)
			r.healthy(third)
			require.ErrorContains(t, r.execute(third, used), "already been used", "after two")
		})
	}
}
