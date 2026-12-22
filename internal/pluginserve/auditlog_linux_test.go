package pluginserve

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A line cut off by a full disk, which a limit on the file's size stands in for, must not spoil the ones written once there is room again.
func TestALineCutOffWhileWritingIsTakenBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	l, err := OpenAuditLog(path)
	require.NoError(t, err)
	require.NoError(t, l.Append(AuditEntry{Event: AuditExecute, QueryID: "q1"}))
	info, err := l.f.Stat()
	require.NoError(t, err)

	var was syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &was))
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: uint64(info.Size()) + 10, Max: was.Max})) //nolint:gosec // G115: a file's size
	err = l.Append(AuditEntry{Event: AuditExecute, QueryID: "q2"})
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &was))
	require.Error(t, err)

	require.NoError(t, l.Append(AuditEntry{Event: AuditExecute, QueryID: "q3"}))
	require.NoError(t, l.Close())
	n, err := VerifyAuditLog(path)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}
