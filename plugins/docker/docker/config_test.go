package docker

import (
	"net"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpoint(t *testing.T) {
	for host, want := range map[string]endpoint{
		"tcp://docker-proxy:2375":               {address: "docker-proxy:2375"},
		"tcp://docker-proxy":                    {address: "docker-proxy:2375"},
		"docker-proxy:2375":                     {address: "docker-proxy:2375"},
		" http://docker-proxy:2375/ ":           {address: "docker-proxy:2375"},
		"tcp://[2001:db8::1]:2375":              {address: "[2001:db8::1]:2375"},
		"unix:///run/user/1000/docker.sock":     {socket: "/run/user/1000/docker.sock"},
		"/run/user/1000/docker.sock":            {socket: "/run/user/1000/docker.sock"},
		"unix:///home/me/my docker/docker.sock": {socket: "/home/me/my docker/docker.sock"},
	} {
		_, ep, err := parseConfig(pluginsdk.RawConfig{"host": host})
		require.NoError(t, err, host)
		assert.Equal(t, want, *ep, host)
	}

	_, ep, err := parseConfig(pluginsdk.RawConfig{"host": "https://nas.example.com"})
	require.NoError(t, err)
	assert.Equal(t, "nas.example.com:2376", ep.address)
	require.NotNil(t, ep.tls)
	assert.False(t, ep.tls.InsecureSkipVerify)
	assert.Equal(t, "nas.example.com", ep.tls.ServerName)
}

func TestValidateRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		config pluginsdk.RawConfig
		says   string
	}{
		"nothing":            {pluginsdk.RawConfig{}, "host is required"},
		"blank":              {pluginsdk.RawConfig{"host": "  "}, "host is required"},
		"ssh":                {pluginsdk.RawConfig{"host": "ssh://me@nas"}, "ssh:// is not supported"},
		"other scheme":       {pluginsdk.RawConfig{"host": "npipe:////./pipe/docker_engine"}, "tcp://"},
		"password":           {pluginsdk.RawConfig{"host": "tcp://me:" + canary + "@nas:2375"}, "a host and a port only"},
		"password, no parse": {pluginsdk.RawConfig{"host": "tcp://me:" + canary + "@nas:port"}, "must look like"},
		"path":               {pluginsdk.RawConfig{"host": "tcp://nas:2375/docker"}, "a host and a port only"},
		"relative socket":    {pluginsdk.RawConfig{"host": "unix://docker.sock"}, "full path"},
		"key alone":          {pluginsdk.RawConfig{"host": "tcp://nas:2376", "client_key": canary}, "given together"},
		"bad pair":           {pluginsdk.RawConfig{"host": "tcp://nas:2376", "client_certificate": "x", "client_key": canary}, "do not belong together"},
		"bad authority":      {pluginsdk.RawConfig{"host": "tcp://nas:2376", "ca_certificate": "x"}, "not a PEM certificate"},
		"plain with TLS":     {pluginsdk.RawConfig{"host": "http://nas:2375", "ca_certificate": "x"}, "certificates need"},
	} {
		_, err := (&Source{}).Validate(tc.config)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), tc.says, name)
		assert.NotContains(t, err.Error(), canary, name)
	}
}

// A person sees one field: every other one is in a group the form keeps folded.
func TestOnlyTheEndpointIsInView(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateConfigSpec(Meta().ConfigSpec))
	for _, f := range Meta().ConfigSpec {
		assert.NotEmpty(t, f.Description, f.Name)
		if f.Name == "host" {
			assert.Empty(t, f.Group)
			assert.True(t, f.Required)
			assert.Equal(t, "tcp://docker-proxy:2375", f.Placeholder)
			continue
		}
		assert.Contains(t, []string{"Advanced", "Tools"}, f.Group, f.Name)
		assert.False(t, f.Required, f.Name)
		assert.Equal(t, f.Name == "client_key", f.Sensitive, f.Name)
	}
}

// The plugin reads what its config names and never the machine's own Docker settings (R-PLUGIN-7).
func TestIgnoresTheMachinesDocker(t *testing.T) {
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "own.sock"))
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	go func() {
		if conn, err := l.Accept(); err == nil {
			t.Error("the plugin dialled DOCKER_HOST")
			_ = conn.Close()
		}
	}()
	t.Setenv("DOCKER_HOST", "unix://"+l.Addr().String())
	t.Setenv("DOCKER_CONTEXT", "own")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")

	_, err = (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{})
	require.ErrorContains(t, err, "host is required")
	f := newFake(t)
	_, err = (&Source{}).Discover(t.Context(), f.config())
	require.NoError(t, err)
}
