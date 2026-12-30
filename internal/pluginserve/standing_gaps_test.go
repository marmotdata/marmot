package pluginserve

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The clock of a runner may be set forward and put right again. What was used before stays used.
func TestAUsedApprovalStaysUsedWhenTheClockIsPutForwardAndBack(t *testing.T) {
	now := time.Now()
	used, other := sha256.Sum256([]byte("used")), sha256.Sum256([]byte("other"))
	s := newSpentApprovals()
	require.True(t, s.claim(used[:], now.Add(10*time.Minute), now))
	require.True(t, s.claim(other[:], now.Add(2*time.Hour), now.Add(time.Hour)), "something else runs while the clock is an hour ahead")
	assert.False(t, s.claim(used[:], now.Add(10*time.Minute), now.Add(time.Minute)), "the clock is right again and the approval in force again")
}

// A line written while the clock was behind must not hide the used approvals above it from a runner that starts again.
func TestAUsedApprovalStaysUsedOverARestartWhenTheClockWasBehind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	log, err := OpenAuditLog(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = log.Close() })
	now, used := time.Now().UTC(), sha256.Sum256([]byte("used"))
	expires := now.Add(10 * time.Minute)
	require.NoError(t, log.Append(AuditEntry{Time: now, Event: AuditToolIntent, ApprovalDigest: hex.EncodeToString(used[:]), ApprovalExpiresAt: &expires}))
	require.NoError(t, log.Append(AuditEntry{Time: now.Add(-3 * time.Hour), Event: AuditToolRead}))
	state, err := startProcess(t.Context(), ServeOptions{AllowTools: true, AuditLog: log, PluginTools: newFakePluginTools()})
	require.NoError(t, err)
	assert.False(t, state.spent.claim(used[:], expires, now.Add(time.Minute)))
}

// The start of a runner says how its writes are approved, so that nobody takes it for more than it is.
func TestTheStartLogSaysThatStandingApprovalsAreTaken(t *testing.T) {
	without := (&ApprovalsPolicy{Trust: ApprovalTrustMarmot}).Describe()
	assert.NotEqual(t, without, (&ApprovalsPolicy{Trust: ApprovalTrustMarmot, Standing: true}).Describe())
}

// A runner that starts while its clock is ahead still knows, once the clock is right again, what was used before.
func TestAUsedApprovalStaysUsedOverARestartWhenTheClockWasAhead(t *testing.T) {
	log, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.log"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = log.Close() })
	// Seen from a clock that is a day ahead, the line and the approval are a day old.
	used, expires := sha256.Sum256([]byte("used")), time.Now().Add(-24*time.Hour)
	require.NoError(t, log.Append(AuditEntry{Time: expires.Add(-10 * time.Minute), Event: AuditToolIntent, ApprovalDigest: hex.EncodeToString(used[:]), ApprovalExpiresAt: &expires}))
	state, err := startProcess(t.Context(), ServeOptions{AllowTools: true, AuditLog: log, PluginTools: newFakePluginTools()})
	require.NoError(t, err)
	assert.False(t, state.spent.claim(used[:], expires, expires.Add(-9*time.Minute)))
}
