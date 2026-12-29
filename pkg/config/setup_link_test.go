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

func TestTheFirstPasswordFromTheEnvironment(t *testing.T) {
	before := config
	t.Cleanup(func() { config = before })
	path := filepath.Join(t.TempDir(), "config.yaml")
	load := func(yaml, variable string) error {
		require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
		t.Setenv("MARMOT_AUTH_ADMIN_PASSWORD", variable)
		return loadConfig(path)
	}
	for variable, want := range map[string]string{"0123456789": "0123456789", " with spaces ": " with spaces ", "from a Secret\n": "from a Secret", "": "", "\n": ""} {
		require.NoError(t, load("", variable))
		assert.Equal(t, want, config.Auth.AdminPassword)
		assert.Equal(t, want == "", config.FirstVisitorSetup(), "a password given beforehand leaves nothing to set up")
	}

	const secret = "correct horse battery"
	err := load("auth: {admin_password_file: /run/password}", secret)
	require.EqualError(t, err, "auth.admin_password (MARMOT_AUTH_ADMIN_PASSWORD) and auth.admin_password_file are both set: keep one of them")
	require.NoError(t, load("auth: {admin_password_file: /run/password}", ""), "an empty variable counts as not set")
	assert.False(t, config.FirstVisitorSetup())

	for _, notText := range []string{"12345678", "true", "[correct horse battery]", "{correct: horse battery}"} {
		err := load("auth: {admin_password: "+notText+"}", "")
		require.EqualError(t, err, "auth.admin_password is not text: put quotes around it")
	}
}

func TestFirstVisitorSetupIsOnUnlessTurnedOff(t *testing.T) {
	before := config
	t.Cleanup(func() { config = before })
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	for set, want := range map[string]bool{"": true, "true": true, "false": false} {
		t.Setenv("MARMOT_AUTH_FIRST_VISITOR_SETUP", set)
		require.NoError(t, loadConfig(path))
		assert.Equal(t, want, config.FirstVisitorSetup(), set)
	}
	t.Setenv("MARMOT_AUTH_SETUP_LINK", "false")
	t.Setenv("MARMOT_AUTH_FIRST_VISITOR_SETUP", "true")
	require.NoError(t, loadConfig(path))
	assert.False(t, config.FirstVisitorSetup(), "without setup links admin has a password")
}
