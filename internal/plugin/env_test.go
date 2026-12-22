package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A real plugin process, however it is started, says which variables it can see.
func TestAPluginIsNotGivenTheServersSecrets(t *testing.T) {
	registerFakeActor(t)
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", "secret")
	t.Setenv("OPENAI_API_KEY", "secret")
	t.Setenv("EMPTY_MODEL_KEY", "")
	t.Setenv("PLUGIN_OWN_TOKEN", "for the plugin")
	KeepFromPlugins([]string{"OPENAI_API_KEY", "EMPTY_MODEL_KEY", "NOT_SET"})
	t.Cleanup(func() { KeepFromPlugins(nil) })
	entry, err := GetRegistry().Get("faketools")
	require.NoError(t, err)

	for name, tied := range map[string]bool{"by the server": false, "by the local runner": true} {
		t.Run(name, func(t *testing.T) {
			tiePluginsToProcess.Store(tied)
			t.Cleanup(func() { tiePluginsToProcess.Store(false) })
			seen := filepath.Join(t.TempDir(), "env")
			_, err := entry.Source.Validate(RawPluginConfig{"state_file": "unused", "env_file": seen})
			require.NoError(t, err)
			data, err := os.ReadFile(seen) //nolint:gosec // G304: the test's own temporary directory
			require.NoError(t, err)
			names := strings.Split(string(data), "\n")
			assert.Contains(t, names, "PLUGIN_OWN_TOKEN")
			assert.Contains(t, names, "PATH")
			for _, secret := range []string{"MARMOT_SERVER_ENCRYPTION_KEY", "OPENAI_API_KEY", "EMPTY_MODEL_KEY"} {
				assert.NotContains(t, names, secret)
			}
		})
	}
}

func TestVariableNamesAreComparedAsTheSystemDoes(t *testing.T) {
	assert.True(t, sameEnvName("windows", "OpenAI_Api_Key", "OPENAI_API_KEY"))
	assert.False(t, sameEnvName("linux", "OpenAI_Api_Key", "OPENAI_API_KEY"))
	assert.False(t, sameEnvName("windows", "OPENAI_API_KEY", "OPENAI_API_KEY_2"))
}
