package cmd

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMarmotHidesItsMemory reads a running Marmot as a plugin of the same user would.
func TestMarmotHidesItsMemory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every process")
	}
	// A database that takes connections and never answers keeps the server waiting.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = silent.Close() })
	_, port, _ := net.SplitHostPort(silent.Addr().String())
	for name, args := range map[string][]string{
		"the local runner": {"ingest", "local-runner"},
		"the server":       {"run"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], args...) //nolint:gosec // G204: this test binary
			cmd.Env = append(os.Environ(), asMarmot+"=1", "MARMOT_SERVER_ENCRYPTION_KEY=hunter2", "MARMOT_DATABASE_HOST=127.0.0.1", "MARMOT_DATABASE_PORT="+port)
			// The local runner waits for its instructions on this.
			in, err := cmd.StdinPipe()
			require.NoError(t, err)
			require.NoError(t, cmd.Start())
			t.Cleanup(func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
			dir := "/proc/" + strconv.Itoa(cmd.Process.Pid)
			// Linux hides every process for a moment while it starts, so only one that stays hidden counts.
			hidden := 0
			require.Eventually(t, func() bool {
				_, err := os.ReadFile(dir + "/environ") //nolint:gosec // G304: a process this test started
				if hidden++; !os.IsPermission(err) {
					hidden = 0
				}
				return hidden == 20
			}, 20*time.Second, 10*time.Millisecond, "its environment can be read")
			require.NoError(t, cmd.Process.Signal(syscall.Signal(0)), "it has ended")
			_, err = os.Open(dir + "/mem") //nolint:gosec // G304: a process this test started
			assert.ErrorIs(t, err, os.ErrPermission)
			_, err = os.ReadDir(dir + "/fd")
			assert.ErrorIs(t, err, os.ErrPermission)
		})
	}
}
