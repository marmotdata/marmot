package plugin

import (
	"context"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// children returns the processes whose parent is pid.
func children(t *testing.T, pid int) (found []string) {
	t.Helper()
	dirs, err := filepath.Glob("/proc/[0-9]*/stat")
	require.NoError(t, err)
	for _, path := range dirs {
		data, err := os.ReadFile(path) //nolint:gosec // G304: a file of /proc
		if err != nil {
			continue
		}
		_, rest, _ := strings.Cut(string(data), ") ")
		if fields := strings.Fields(rest); len(fields) > 1 && fields[1] == strconv.Itoa(pid) {
			found = append(found, filepath.Dir(path))
		}
	}
	return found
}

// A confined plugin that hangs goes with a Marmot that is killed. The SDK in it would give the call five more seconds, and an older one would let the plugin stay.
func TestAConfinedPluginEndsWhenMarmotIsKilled(t *testing.T) {
	if path := os.Getenv("TEST_HOLD_CONFINED"); path != "" {
		sum, err := hex.DecodeString(os.Getenv("TEST_HOLD_SHA256"))
		require.NoError(t, err)
		_, _ = NewCommunitySource(Binary{Path: path, SHA256: sum}, hostileMeta(), CommunityOptions{}).Discover(context.Background(), RawPluginConfig{"hold_millis": 60_000})
		return
	}
	binary := hostilePlugin(t)
	host := exec.CommandContext(t.Context(), os.Args[0], "-test.run", "^"+t.Name()+"$") //nolint:gosec // G204: this test binary
	host.Env = append(os.Environ(), "TEST_HOLD_CONFINED="+binary.Path, "TEST_HOLD_SHA256="+hex.EncodeToString(binary.SHA256))
	require.NoError(t, host.Start())
	var plugins []string
	require.Eventually(t, func() bool {
		plugins = nil
		for _, dir := range children(t, host.Process.Pid) {
			if name, err := os.ReadFile(dir + "/cmdline"); err == nil && string(name) == "marmot-plugin\x00" {
				plugins = append(plugins, dir)
			}
		}
		return len(plugins) == 1
	}, 30*time.Second, 20*time.Millisecond)
	time.Sleep(time.Second)
	require.DirExists(t, plugins[0])
	require.NoError(t, host.Process.Signal(syscall.SIGKILL))
	_ = host.Wait()
	assert.Eventually(t, func() bool { _, err := os.Stat(plugins[0]); return os.IsNotExist(err) }, 2*time.Second, 20*time.Millisecond)
}
