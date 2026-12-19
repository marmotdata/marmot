package cmd

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/pkg/config"
)

// communitySettingsFromEnv reads the plugins.community settings from the environment alone, so a config file on the machine running the tests is never read.
func communitySettingsFromEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "MARMOT_PLUGINS_COMMUNITY_") {
			t.Setenv(name, value)
			require.NoError(t, os.Unsetenv(name))
		}
	}
	saved := communitySettings
	communitySettings = func() (config.CommunityPluginsConfig, error) { return config.LoadCommunity("") }
	t.Cleanup(func() { communitySettings = saved })
}

// With no plugins.community setting given, marmot ingest runs community plugins exactly as it did before it read them: private endpoints may be allowed, no port list, no proxy and the built-in limits.
func TestCommunityEnvWithNothingSet(t *testing.T) {
	communitySettingsFromEnv(t)

	env, err := communityEnv()
	require.NoError(t, err)
	builtIn, err := approvals.CommunityOptions(config.CommunityPluginsConfig{AllowPrivateHosts: true})
	require.NoError(t, err)
	assert.False(t, env.Options.DenyPrivateHosts)
	assert.Empty(t, env.Options.AllowedPorts)
	// The default of allowed_ports is an empty list where the built-in settings had none; the broker treats both as no port list, so only the rest is compared whole.
	got := env.Options
	got.AllowedPorts = nil
	assert.Equal(t, builtIn, got)
	assert.Nil(t, env.Options.EgressProxy)
	assert.Equal(t, sandbox.LevelRestricted, env.Options.MinimumLevel)
	assert.Equal(t, install.DefaultMaxBinaryBytes, env.MaxBinaryBytes)
	assert.NotNil(t, env.Verifier)
}

// fixedDNS answers lookups from a map, so no test depends on real DNS.
type fixedDNS map[string]string

func (d fixedDNS) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if addr, ok := d[host]; ok {
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func (fixedDNS) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	return "", nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

func (fixedDNS) LookupTXT(context.Context, string) ([]string, error) {
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

// proxyRecorder is an HTTP proxy that answers every CONNECT with a tunnel saying pong and records what it was asked for.
func proxyRecorder(t *testing.T) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	asked := make(chan string, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				asked <- request.Method + " " + request.Host
				_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\npong"))
			}()
		}
	}()
	return "http://" + listener.Addr().String(), asked
}

// The operator's plugins.community settings, given as the environment variables the server reads, reach the broker that confines every connection of a community plugin run by marmot ingest.
func TestCommunityEnvAppliesTheOperatorSettings(t *testing.T) {
	communitySettingsFromEnv(t)
	proxy, asked := proxyRecorder(t)
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_ALLOW_PRIVATE_HOSTS", "false")
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_ALLOWED_PORTS", "443")
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_EGRESS_PROXY", proxy)
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_SANDBOX_MINIMUM", "namespaces")
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_LIMITS_MEMORY", "256MiB")
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_LIMITS_PROCESSES", "16")
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_LIMITS_MAX_ASSETS", "10")
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_LIMITS_RUN_TIMEOUT", "60")
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_LIMITS_MAX_BINARY_BYTES", "64MiB")

	env, err := communityEnv()
	require.NoError(t, err)
	opts := env.Options

	t.Run("lowered limits are applied", func(t *testing.T) {
		assert.Equal(t, sandbox.LevelNamespaces, opts.MinimumLevel)
		assert.Equal(t, uint64(256<<20), opts.Resources.Memory)
		assert.Equal(t, uint64(16), opts.Resources.Processes)
		assert.Equal(t, 10, opts.Output.MaxAssets)
		assert.Equal(t, 10, opts.Output.WithDefaults().MaxAssets)
		assert.Equal(t, int64(60), int64(opts.Output.RunTimeout.Seconds()))
		assert.Equal(t, int64(64<<20), env.MaxBinaryBytes)
	})

	broker := sandbox.NewBroker(sandbox.BrokerConfig{
		Permissions: pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{
			{Host: "api.example.com", Port: 443},
			{Host: "api.example.com", Port: 8443},
			{Host: "db.internal", Port: 443},
		}},
		Run:          sandbox.NewRun("orders"),
		DenyPrivate:  opts.DenyPrivateHosts,
		AllowedPorts: opts.AllowedPorts,
		OwnEndpoints: opts.OwnEndpoints,
		EgressProxy:  opts.EgressProxy,
		Resolver:     fixedDNS{"api.example.com": "93.184.216.34", "db.internal": "10.0.0.5"},
	})

	t.Run("a dial goes through the configured proxy", func(t *testing.T) {
		conn, err := broker.Dial(t.Context(), "api.example.com", 443)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 4)
		_, err = conn.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, "pong", string(buf))
		assert.Equal(t, "CONNECT 93.184.216.34:443", <-asked)
	})

	t.Run("a port outside the list is refused", func(t *testing.T) {
		_, err := broker.Dial(t.Context(), "api.example.com", 8443)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugins.community.allowed_ports")
	})

	t.Run("a private host is refused", func(t *testing.T) {
		_, err := broker.Dial(t.Context(), "db.internal", 443)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugins.community.allow_private_hosts")
	})
}

// With plugins.community.allow_private_hosts false, a community plugin pointed at a private or loopback endpoint is refused before anything is asked or saved, whatever the command line, the pipeline file or a saved allowance say.
func TestIngestCommunityRunWithPrivateHostsDenied(t *testing.T) {
	server, registry, _ := communityTest(t)
	options, err := approvals.CommunityOptions(config.CommunityPluginsConfig{AllowPrivateHosts: false})
	require.NoError(t, err)
	env := func() (approvals.MaterialiseEnv, error) { return approvals.MaterialiseEnv{Options: options}, nil }
	saved := communityPrompt
	t.Cleanup(func() { communityPrompt = saved })
	var asked []string
	communityPrompt = func(q string) (bool, bool) { asked = append(asked, q); return true, true }
	local := plugin.RawPluginConfig{"host": "127.0.0.1"}

	refused := func(t *testing.T, allow communityAllow) {
		t.Helper()
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "local", "kelp-data/warehouse", local, allow)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "127.0.0.1:5432")
		assert.Contains(t, err.Error(), "plugins.community.allow_private_hosts")
		assert.Empty(t, server.confirmed, "nothing is saved")
		assert.Empty(t, asked, "nothing is asked")
	}

	t.Run("on a terminal that would say yes", func(t *testing.T) { refused(t, communityAllow{}) })
	t.Run("with --allow-host", func(t *testing.T) { refused(t, communityAllow{hosts: []string{"127.0.0.1:5432"}}) })
	t.Run("with --yes", func(t *testing.T) { refused(t, communityAllow{all: true}) })
	t.Run("with allow: in the pipeline file", func(t *testing.T) {
		refused(t, ingestAllow(plugin.Config{Allow: &plugin.Allow{Hosts: []string{"127.0.0.1:5432"}}}))
	})
	t.Run("with an allowance saved on the server", func(t *testing.T) {
		server.allowed.Hosts = []approvals.Allowance{{Value: "127.0.0.1:5432", ConfirmedBy: "someone"}}
		t.Cleanup(func() { server.allowed.Hosts = nil })
		refused(t, communityAllow{})
	})

	t.Run("a public endpoint and an allowed path still run", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "orders.txt")
		require.NoError(t, os.WriteFile(path, []byte("orders"), 0o600))
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "public", "kelp-data/warehouse", plugin.RawPluginConfig{"host": "8.8.8.8", "path": path}, communityAllow{paths: []string{path}})
		require.NoError(t, err)
		require.Len(t, server.confirmed, 1)
		assert.Equal(t, []string{path}, server.confirmed[0].Paths)
	})
}
