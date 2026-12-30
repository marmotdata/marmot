package plugin

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tied plugin is started from a command the SDK does not check, so what the SDK would have checked is checked here.
func TestATiedPluginIsStillCheckedAndKeptFromMarmotsSettings(t *testing.T) {
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", "secret")
	path := filepath.Join(t.TempDir(), "plugin")
	require.NoError(t, os.WriteFile(path, []byte("one"), 0o700)) //nolint:gosec // G306: a stand-in for a binary
	sum, err := pluginsdk.HashBinary(path)
	require.NoError(t, err)

	cmd, err := Binary{Path: path, SHA256: sum}.tiedCommand()
	require.NoError(t, err)
	for _, kv := range cmd.Env {
		assert.NotContains(t, kv, "MARMOT_")
	}
	if runtime.GOOS == "linux" {
		assert.NotNil(t, cmd.SysProcAttr)
	}

	require.NoError(t, os.WriteFile(path, []byte("two"), 0o700)) //nolint:gosec // G306: a stand-in for a binary
	_, err = Binary{Path: path, SHA256: sum}.tiedCommand()
	require.ErrorContains(t, err, "changed")
	_, err = Binary{Path: path}.tiedCommand()
	require.Error(t, err, "a binary without a checksum never runs")
}
