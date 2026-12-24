package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetupLinkCommandIsNeverEmpty(t *testing.T) {
	before := config
	t.Cleanup(func() { config = before })
	path := filepath.Join(t.TempDir(), "config.yaml")
	for set, want := range map[string]string{"": "marmot setup-link", "auth: {setup_link_command: \"\"}": "marmot setup-link", "auth: {setup_link_command: another}": "another"} {
		require.NoError(t, os.WriteFile(path, []byte(set), 0o600))
		require.NoError(t, loadConfig(path))
		assert.Equal(t, want, config.Auth.SetupLinkCommand)
	}
}
