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
	host, err := os.Hostname()
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.yaml")
	for set, want := range map[string]string{"": setupLinkCommand("/.dockerenv", host), "auth: {setup_link_command: \"\"}": setupLinkCommand("/.dockerenv", host), "auth: {setup_link_command: another}": "another"} {
		require.NoError(t, os.WriteFile(path, []byte(set), 0o600))
		require.NoError(t, loadConfig(path))
		assert.Equal(t, want, config.Auth.SetupLinkCommand)
	}
}

func TestSetupLinksAreOffOnlyWhenToldSo(t *testing.T) {
	before := config
	t.Cleanup(func() { config = before })
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("auth: {setup_link: \"\"}"), 0o600))
	for set, want := range map[string]struct {
		given *bool
		links bool
	}{"": {nil, true}, "true": {new(true), true}, "false": {new(false), false}} {
		t.Setenv("MARMOT_AUTH_SETUP_LINK", set)
		require.NoError(t, loadConfig(path))
		assert.Equal(t, want.given, config.Auth.SetupLink, set)
		assert.Equal(t, want.links, config.SetupLinks(), set)
	}
}

func TestSetupLinkCommandInDocker(t *testing.T) {
	assert.Equal(t, "docker exec f9024eb4a620 marmot setup-link", setupLinkCommand(t.TempDir(), "f9024eb4a620"))
	assert.Equal(t, "docker exec <container> marmot setup-link", setupLinkCommand(t.TempDir(), "catalog"), "a host name of its own is not the container's")
	assert.Equal(t, "marmot setup-link", setupLinkCommand(filepath.Join(t.TempDir(), "none"), "f9024eb4a620"))
}
