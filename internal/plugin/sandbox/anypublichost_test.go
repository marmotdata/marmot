package sandbox

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/url"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// srvDNS answers SRV questions from a fixed table and every other question as staticDNS does.
type srvDNS struct {
	staticDNS
	srv map[string][]*net.SRV
}

func (s srvDNS) LookupSRV(_ context.Context, _, _, name string) (string, []*net.SRV, error) {
	if records, ok := s.srv[name]; ok {
		return name + ".", records, nil
	}
	return "", nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

// pipeDial records the address of every connection and opens a pipe in its place.
func pipeDial(dialed *[]string) func(context.Context, string, string) (net.Conn, error) {
	return func(_ context.Context, _, address string) (net.Conn, error) {
		*dialed = append(*dialed, address)
		client, server := net.Pipe()
		go func() { _ = server.Close() }()
		return client, nil
	}
}

// lastEvent returns the newest event the run recorded.
func lastEvent(t *testing.T, run *Run) Event {
	t.Helper()
	events := run.Events()
	require.NotEmpty(t, events)
	return events[len(events)-1]
}

var anyPublicHostDNS = staticDNS{
	"api.example.net":       {"93.184.216.34"},
	"dual.example.net":      {"93.184.216.34", "2606:4700:4700::1111"},
	"db.example.net":        {"10.0.0.5"},
	"mixed.example.net":     {"93.184.216.34", "10.0.0.5"},
	"metadata.example.net":  {"169.254.169.254"},
	"metadata6.example.net": {"fd00:ec2::254"},
	"localhost":             {"127.0.0.1", "::1"},
	"named-db.example.net":  {"10.0.0.6"},
	"marmot.example.net":    {"93.184.216.40"},
	"alias.example.net":     {"93.184.216.40"},
	"txt:api.example.net":   {"v=spf1 -all"},
}

func TestAnyPublicHostDial(t *testing.T) {
	onePort := pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{AnyPublicHost: true, Port: 443}}}
	anyPort := pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{AnyPublicHost: true}, {Host: "named-db.example.net", Port: 5432}}}
	newBroker := func(t *testing.T, permissions pluginsdk.Permissions, allowed ...string) (*Broker, *Run, *[]string) {
		t.Helper()
		run := NewRun("orders")
		run.AllowedPrivateHosts = allowed
		var dialed []string
		return NewBroker(BrokerConfig{Permissions: permissions, Run: run, Resolver: anyPublicHostDNS, DialContext: pipeDial(&dialed)}), run, &dialed
	}

	t.Run("a public host no rule names, on the rule's port", func(t *testing.T) {
		broker, run, dialed := newBroker(t, onePort)
		for _, host := range []string{"api.example.net", "dual.example.net", "93.184.216.34", "2606:4700:4700::1111"} {
			conn, err := broker.Dial(t.Context(), host, 443)
			require.NoError(t, err, host)
			_ = conn.Close()
		}
		assert.Equal(t, []string{"93.184.216.34:443", "93.184.216.34:443", "93.184.216.34:443", "[2606:4700:4700::1111]:443"}, *dialed)
		assert.True(t, lastEvent(t, run).Allowed)
	})
	t.Run("another port than the rule fixes", func(t *testing.T) {
		broker, _, dialed := newBroker(t, onePort)
		_, err := broker.Dial(t.Context(), "api.example.net", 8443)
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Contains(t, err.Error(), "is not allowed to connect to api.example.net:8443")
		assert.Empty(t, *dialed)
	})
	t.Run("any port when the rule fixes none", func(t *testing.T) {
		broker, _, _ := newBroker(t, anyPort)
		for _, port := range []int{443, 5432, 9092} {
			conn, err := broker.Dial(t.Context(), "api.example.net", port)
			require.NoError(t, err, port)
			_ = conn.Close()
		}
	})
	t.Run("a private address of a host no rule names needs the pipeline's allowance", func(t *testing.T) {
		hosts := []string{"db.example.net", "10.0.0.5", "localhost", "127.0.0.1", "::1", "mixed.example.net"}
		broker, run, dialed := newBroker(t, anyPort)
		for _, host := range hosts {
			_, err := broker.Dial(t.Context(), host, 5432)
			require.Error(t, err, host)
			assert.Equal(t, codes.PermissionDenied, status.Code(err), host)
			allowance := net.JoinHostPort(host, "5432")
			assert.Contains(t, err.Error(), "Pipeline orders needs approval to connect to "+allowance, host)
			assert.Contains(t, err.Error(), `--allow-host `+allowance, host)
			assert.Equal(t, allowance, lastEvent(t, run).Approve, "the refusal offers the allowance for %s", host)
		}
		assert.Empty(t, *dialed)

		allowed := make([]string, len(hosts))
		for i, host := range hosts {
			allowed[i] = net.JoinHostPort(host, "5432")
		}
		broker, _, dialed = newBroker(t, anyPort, allowed...)
		for _, host := range hosts {
			conn, err := broker.Dial(t.Context(), host, 5432)
			require.NoError(t, err, host)
			_ = conn.Close()
		}
		assert.Equal(t, []string{"10.0.0.5:5432", "10.0.0.5:5432", "127.0.0.1:5432", "127.0.0.1:5432", "[::1]:5432", "93.184.216.34:5432"}, *dialed)

		// An allowance is for its own host and port.
		broker, _, _ = newBroker(t, anyPort, "db.example.net:5433", "localhost:5432")
		_, err := broker.Dial(t.Context(), "db.example.net", 5432)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "needs approval to connect to db.example.net:5432")
	})
	t.Run("a private address of a named host still needs the pipeline's allowance", func(t *testing.T) {
		broker, run, dialed := newBroker(t, anyPort)
		_, err := broker.Dial(t.Context(), "named-db.example.net", 5432)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "needs approval to connect to named-db.example.net:5432")
		assert.Equal(t, "named-db.example.net:5432", lastEvent(t, run).Approve)
		assert.Empty(t, *dialed)

		broker, _, dialed = newBroker(t, anyPort, "named-db.example.net:5432")
		conn, err := broker.Dial(t.Context(), "named-db.example.net", 5432)
		require.NoError(t, err)
		_ = conn.Close()
		assert.Equal(t, []string{"10.0.0.6:5432"}, *dialed)
	})
	t.Run("link-local and metadata addresses whatever the rules and allowances say", func(t *testing.T) {
		withRules := pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{AnyPublicHost: true}, {Host: "metadata.example.net", Port: 80}}}
		broker, _, dialed := newBroker(t, withRules, "metadata.example.net:80", "169.254.169.254:80", "metadata6.example.net:80")
		for _, host := range []string{"metadata.example.net", "metadata6.example.net", "169.254.169.254", "fd00:ec2::254", "fe80::1"} {
			_, err := broker.Dial(t.Context(), host, 80)
			require.Error(t, err, host)
			assert.Contains(t, err.Error(), "link-local, metadata or otherwise unroutable", host)
		}
		assert.Empty(t, *dialed)
	})
	t.Run("Marmot's own endpoints by name and by another name for their address", func(t *testing.T) {
		run := NewRun("orders")
		var dialed []string
		broker := NewBroker(BrokerConfig{Permissions: onePort, Run: run, OwnEndpoints: []string{"marmot.example.net:443"}, Resolver: anyPublicHostDNS, DialContext: pipeDial(&dialed)})
		for _, host := range []string{"marmot.example.net", "alias.example.net", "93.184.216.40"} {
			_, err := broker.Dial(t.Context(), host, 443)
			require.Error(t, err, host)
			assert.Contains(t, err.Error(), "Marmot's own endpoints", host)
		}
		assert.Empty(t, dialed)
	})
	t.Run("the operator's limits", func(t *testing.T) {
		var dialed []string
		broker := NewBroker(BrokerConfig{Permissions: anyPort, Run: NewRun("orders"), AllowedPorts: []int{443}, Resolver: anyPublicHostDNS, DialContext: pipeDial(&dialed)})
		_, err := broker.Dial(t.Context(), "api.example.net", 8443)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugins.community.allowed_ports")

		run := NewRun("orders")
		run.AllowedPrivateHosts = []string{"named-db.example.net:5432"}
		broker = NewBroker(BrokerConfig{Permissions: anyPort, Run: run, DenyPrivate: true, Resolver: anyPublicHostDNS, DialContext: pipeDial(&dialed)})
		_, err = broker.Dial(t.Context(), "named-db.example.net", 5432)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugins.community.allow_private_hosts")
		assert.Empty(t, dialed)

		run = NewRun("orders")
		run.Limits = RunLimits{Connections: 1}
		broker = NewBroker(BrokerConfig{Permissions: anyPort, Run: run, Resolver: anyPublicHostDNS, DialContext: pipeDial(&dialed)})
		conn, err := broker.Dial(t.Context(), "api.example.net", 443)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_, err = broker.Dial(t.Context(), "dual.example.net", 443)
		require.Error(t, err, "the run's connection cap holds")
	})
	t.Run("without the rule nothing unnamed is reachable", func(t *testing.T) {
		broker, _, dialed := newBroker(t, pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "named-db.example.net", Port: 5432}}})
		_, err := broker.Dial(t.Context(), "api.example.net", 443)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"- {host: api.example.net, port: 443}"`)
		assert.Empty(t, *dialed)
	})
}

func TestAnyPublicHostGoesThroughTheEgressProxyByAddress(t *testing.T) {
	proxy, err := url.Parse("http://proxy.example.net:3128")
	require.NoError(t, err)
	var dialed []string
	asked := make(chan string, 1)
	broker := NewBroker(BrokerConfig{
		Permissions: pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{AnyPublicHost: true, Port: 443}}},
		EgressProxy: proxy,
		Resolver:    anyPublicHostDNS,
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			client, server := net.Pipe()
			go func() {
				defer func() { _ = server.Close() }()
				request, err := http.ReadRequest(bufio.NewReader(server))
				if err != nil {
					return
				}
				asked <- request.Method + " " + request.Host
				_, _ = server.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
			}()
			return client, nil
		},
	})
	conn, err := broker.Dial(t.Context(), "api.example.net", 443)
	require.NoError(t, err)
	_ = conn.Close()
	assert.Equal(t, []string{"proxy.example.net:3128"}, dialed)
	assert.Equal(t, "CONNECT 93.184.216.34:443", <-asked)
}

func TestAnyPublicHostLookups(t *testing.T) {
	permissions := pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{AnyPublicHost: true, Port: 443}, {Host: "named-db.example.net", Port: 5432}}}
	newBroker := func(permissions pluginsdk.Permissions, resolver NameResolver, allowed ...string) (*Broker, *[]string) {
		run := NewRun("orders")
		run.AllowedPrivateHosts = allowed
		var dialed []string
		return NewBroker(BrokerConfig{Permissions: permissions, Run: run, Resolver: resolver, DialContext: pipeDial(&dialed)}), &dialed
	}

	t.Run("a name no rule names is answered with its public addresses unless the pipeline allows it", func(t *testing.T) {
		broker, _ := newBroker(permissions, anyPublicHostDNS)
		addrs, err := broker.LookupHost(t.Context(), "dual.example.net")
		require.NoError(t, err)
		assert.Equal(t, []string{"93.184.216.34", "2606:4700:4700::1111"}, addrs)

		addrs, err = broker.LookupHost(t.Context(), "mixed.example.net")
		require.NoError(t, err)
		assert.Equal(t, []string{"93.184.216.34"}, addrs, "the private address is left out without the pipeline's allowance")

		for _, name := range []string{"db.example.net", "metadata.example.net", "localhost"} {
			_, err = broker.LookupHost(t.Context(), name)
			var dnsErr *net.DNSError
			require.ErrorAs(t, err, &dnsErr, name)
			assert.True(t, dnsErr.IsNotFound, name)
		}

		broker, _ = newBroker(permissions, anyPublicHostDNS, "mixed.example.net:5432", "db.example.net:5432", "metadata.example.net:80")
		addrs, err = broker.LookupHost(t.Context(), "mixed.example.net")
		require.NoError(t, err)
		assert.Equal(t, []string{"93.184.216.34", "10.0.0.5"}, addrs)
		addrs, err = broker.LookupHost(t.Context(), "db.example.net")
		require.NoError(t, err)
		assert.Equal(t, []string{"10.0.0.5"}, addrs)
		_, err = broker.LookupHost(t.Context(), "metadata.example.net")
		require.Error(t, err, "a metadata address is never given out")
	})
	t.Run("a named host keeps its private addresses when the pipeline allows it", func(t *testing.T) {
		broker, _ := newBroker(permissions, anyPublicHostDNS, "named-db.example.net:5432")
		addrs, err := broker.LookupHost(t.Context(), "named-db.example.net")
		require.NoError(t, err)
		assert.Equal(t, []string{"10.0.0.6"}, addrs)
	})
	t.Run("TXT", func(t *testing.T) {
		broker, _ := newBroker(permissions, anyPublicHostDNS)
		records, err := broker.LookupTXT(t.Context(), "api.example.net")
		require.NoError(t, err)
		assert.Equal(t, []string{"v=spf1 -all"}, records)
	})
	t.Run("SRV targets of a name no rule names are not remembered", func(t *testing.T) {
		dns := srvDNS{staticDNS: staticDNS{"shard-0.cluster.example.net": {"93.184.216.35"}, "shard-1.cluster.example.net": {"10.0.0.7"}}, srv: map[string][]*net.SRV{
			"_mongodb._tcp.cluster.example.net": {{Target: "shard-0.cluster.example.net.", Port: 27017}, {Target: "shard-1.cluster.example.net.", Port: 443}},
		}}
		broker, dialed := newBroker(permissions, dns)
		_, records, err := broker.LookupSRV(t.Context(), "", "", "_mongodb._tcp.cluster.example.net")
		require.NoError(t, err)
		require.Len(t, records, 2)

		_, err = broker.Dial(t.Context(), "shard-0.cluster.example.net", 27017)
		require.Error(t, err, "a target on a port the rule does not cover stays out of reach")
		assert.Contains(t, err.Error(), "is not allowed to connect to shard-0.cluster.example.net:27017")
		_, err = broker.Dial(t.Context(), "shard-1.cluster.example.net", 443)
		require.Error(t, err, "a private target still needs the pipeline's allowance")
		assert.Contains(t, err.Error(), "needs approval to connect to shard-1.cluster.example.net:443")
		assert.Empty(t, *dialed)
	})
	t.Run("without the rule an unnamed name is not looked up", func(t *testing.T) {
		broker, _ := newBroker(pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "named-db.example.net", Port: 5432}}}, anyPublicHostDNS)
		_, err := broker.LookupHost(t.Context(), "api.example.net")
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		_, err = broker.LookupTXT(t.Context(), "api.example.net")
		require.Error(t, err)
	})
}
