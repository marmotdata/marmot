package approvals_test

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestOwnAddressesComeFromTheConfig(t *testing.T) {
	c := &config.Config{}
	c.Database.Host, c.Database.Port = "db.internal", 5432
	c.Search.Elasticsearch = &config.ElasticsearchConfig{Addresses: []string{"https://search.internal:9243", "http://search-2.internal", "search-3.internal"}}
	c.Server.Host, c.Server.Port = "0.0.0.0", 8080
	c.Server.RootURL = "https://marmot.example.com"
	c.Metrics.Port = 9090

	endpoints, ports, dirs := approvals.OwnAddresses(c)
	assert.ElementsMatch(t, []string{"db.internal:5432", "search.internal:9243", "search-2.internal:80", "search-3.internal:9200", "0.0.0.0:8080", "marmot.example.com:443"}, endpoints)
	assert.ElementsMatch(t, []int{8080, 9090}, ports)
	assert.Empty(t, dirs)

	c.Database.Host = "/var/run/postgresql"
	endpoints, _, dirs = approvals.OwnAddresses(c)
	assert.NotContains(t, endpoints, "/var/run/postgresql:5432")
	assert.Equal(t, []string{"/var/run/postgresql"}, dirs)

	c.Server.EncryptionKeyFile = "/var/lib/marmot/encryption.key"
	c.Database.PasswordFile = "/run/marmot/database-password"
	_, _, dirs = approvals.OwnAddresses(c)
	assert.Equal(t, []string{"/var/run/postgresql", "/var/lib/marmot/encryption.key", "/run/marmot/database-password"}, dirs)

	c.Models.Connections = []config.ModelConfig{{APIKeyPath: "/run/marmot/model-key"}, {IdentityTokenPath: "/run/marmot/identity"}}
	c.Chat.BotTokenPath, c.Chat.AppTokenPath = "/run/marmot/bot", "/run/marmot/app"
	_, _, dirs = approvals.OwnAddresses(c)
	assert.Subset(t, dirs, []string{"/run/marmot/model-key", "/run/marmot/identity", "/run/marmot/bot", "/run/marmot/app"})
}

// fixedResolver answers every name with one address.
type fixedResolver struct{ addr netip.Addr }

func (r fixedResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

func (fixedResolver) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	return "", nil, nil
}

func (fixedResolver) LookupTXT(context.Context, string) ([]string, error) { return nil, nil }

func TestTheBrokerRefusesTheEgressProxyItself(t *testing.T) {
	opts, err := approvals.CommunityOptions(config.CommunityPluginsConfig{EgressProxy: "http://proxy.example.com:3128"})
	require.NoError(t, err)
	dialled := false
	broker := sandbox.NewBroker(sandbox.BrokerConfig{
		Permissions:  pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{FromConfig: "host", DefaultPort: 3128}}},
		Config:       pluginsdk.RawConfig{"host": "proxy.example.com:3128"},
		OwnEndpoints: opts.OwnEndpoints,
		EgressProxy:  opts.EgressProxy,
		Resolver:     fixedResolver{netip.MustParseAddr("93.184.216.34")},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			dialled = true
			return nil, net.ErrClosed
		},
	})
	_, err = broker.Dial(context.Background(), "proxy.example.com", 3128)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Marmot's own endpoints")
	assert.False(t, dialled)
}

func TestNoPipelineAllowsARuntimeSocket(t *testing.T) {
	for _, value := range []string{"unix:/run", "unix:/var/run", "unix:/var/run/docker.sock", "unix:/run/docker.sock", "unix:/run/containerd/containerd.sock", "unix:/home/ci/.docker/run/docker.sock", "unix:/run/user/1000/podman/podman.sock", "unix:/run/dbus/system_bus_socket", "unix:/run/systemd/private", "unix://var/run/"} {
		_, err := approvals.NormaliseHost(value)
		assert.Error(t, err, value)
	}
	for _, value := range []string{"unix:/run/postgresql/.s.PGSQL.5432", "unix:/var/run/mysqld/mysqld.sock", "unix:/run/postgresql"} {
		_, err := approvals.NormaliseHost(value)
		assert.NoError(t, err, value)
	}

	// An allowance stored before runtime sockets were refused is not carried into a run.
	run := approvals.Allowances{Pipeline: "orders", Hosts: []approvals.Allowance{{Value: "unix:/var/run"}, {Value: "unix:/run/postgresql"}, {Value: "localhost:5432"}}}.Run()
	assert.Equal(t, []string{"unix:/run/postgresql", "localhost:5432"}, run.AllowedPrivateHosts)
}

func TestNoPluginReachesARuntimeSocketWhateverWasAllowed(t *testing.T) {
	opts, err := approvals.CommunityOptions(config.CommunityPluginsConfig{AllowPrivateHosts: true})
	require.NoError(t, err)
	if _, err := os.Stat("/run/docker.sock"); err != nil {
		t.Skip("no /run/docker.sock on this machine")
	}
	run := sandbox.NewRun("orders")
	run.AllowedPrivateHosts = []string{"unix:/run/docker.sock"}
	broker := sandbox.NewBroker(sandbox.BrokerConfig{
		Permissions:   pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{FromConfig: "socket", DefaultPort: 1}}},
		Config:        pluginsdk.RawConfig{"socket": "unix:" + filepath.Clean("/run/docker.sock")},
		Run:           run,
		ProtectedDirs: opts.ProtectedDirs,
	})
	_, err = broker.DialUnix(context.Background(), "/run/docker.sock")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "belongs to Marmot itself")
}

func TestParseManifestRefusesAWildcardOverAPublicSuffix(t *testing.T) {
	manifest := "schema_version: 1\nname: orders\npermissions:\n  network:\n    - host: \"*.github.io\"\n      port: 443\n"
	_, _, err := approvals.ParseManifest(manifest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "public suffix")
	_, _, err = approvals.ParseManifest("schema_version: 1\nname: orders\npermissions:\n  network:\n    - host: \"*.kelp-data.com\"\n      port: 443\n")
	require.NoError(t, err)
}
