package localrunner

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// One line from a clock that was ahead for a moment does not have every later start leave out what was written at the right time. This server's clock is right all along.
func TestOneFutureDatedLineDoesNotHideWhatWasUsed(t *testing.T) {
	t.Parallel()
	for name, ahead := range map[string]time.Duration{"control: it was right": 0, "forty days ahead": 40 * 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			s := r.pipeline("p")
			first := r.server("one", time.Millisecond)
			r.writtenAudit(first, "one", "local-runner-a.jsonl", time.Now().Add(ahead))
			r.turnOn(first, s)
			r.healthy(first)
			used := r.approved(first, r.call("p", 3, "once"), time.Now(), "bob")
			require.NoError(t, r.execute(first, used))
			first.Stop()
			require.ErrorContains(t, r.execute(r.restarted("one"), used), "already been used")
		})
	}
}

// An approval used on one machine stays used on the next when the next one's clock was some minutes behind as it took over. The database's clock was right and says when the file was last written to.
func TestAUsedApprovalStaysUsedWhenTheNextMachinesClockWasBehind(t *testing.T) {
	t.Parallel()
	for name, behind := range map[string]string{"control: it was right": "0 minutes", "five minutes behind": "5 minutes"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			used, _ := r.usedOnce()
			r.restarted("two").Stop()
			// What the clock that was behind leaves in the record.
			r.sql(`UPDATE local_runner_audit SET faulted_at = faulted_at - $1::text::interval WHERE fault = '' AND faulted_at IS NOT NULL`, behind)
			require.ErrorContains(t, r.execute(r.restarted("two"), used), "approve it again")
		})
	}
}
