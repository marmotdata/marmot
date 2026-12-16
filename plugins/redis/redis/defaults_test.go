package redis

import (
	"context"
	"net"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closedPort returns a local port nothing listens on, so Discover fails at connecting after it has settled its config.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}

// TestDiscoverAppliesDocumentedDefaults checks the config Discover works from has tls and discover_all_databases on when their keys are absent, as documented, and keeps explicit false values.
func TestDiscoverAppliesDocumentedDefaults(t *testing.T) {
	port := closedPort(t)

	s := &Source{}
	_, err := s.Discover(context.Background(), pluginsdk.RawConfig{"host": "127.0.0.1", "port": port})
	require.Error(t, err)
	require.NotNil(t, s.config)
	assert.True(t, s.config.TLS, "tls should default to true")
	assert.True(t, s.config.DiscoverAllDatabases, "discover_all_databases should default to true")

	s = &Source{}
	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"host": "127.0.0.1", "port": port, "tls": false, "discover_all_databases": false})
	require.Error(t, err)
	require.NotNil(t, s.config)
	assert.False(t, s.config.TLS)
	assert.False(t, s.config.DiscoverAllDatabases)
}
