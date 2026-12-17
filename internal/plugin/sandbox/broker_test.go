package sandbox

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTargetAcceptsOnlyNamesAndCanonicalAddresses(t *testing.T) {
	for _, host := range []string{"api.example.com", "API.Example.COM", "db-1.internal", "localhost", "xn--bcher-kva.example", "10.0.0.5", "2001:db8::1", "::ffff:10.0.0.1", "a.b.c.d.e"} {
		_, err := parseTarget(host)
		assert.NoError(t, err, host)
	}
	for name, host := range map[string]string{
		"empty":              "",
		"NUL inside":         "api.example.com\x00.attacker.net",
		"decimal address":    "2130706433",
		"hex address":        "0x7f000001",
		"hex octets":         "0x7f.0.0.1",
		"octal octets":       "0177.0.0.1",
		"leading zero":       "127.0.0.01",
		"short address":      "127.1",
		"three parts":        "10.0.1",
		"numeric last label": "example.123",
		"underscore":         "my_host.example.com",
		"space":              "api.example.com attacker.net",
		"slash":              "api.example.com/path",
		"at sign":            "user@api.example.com",
		"port inside":        "api.example.com:443",
		"zone":               "fe80::1%eth0",
		"wildcard":           "*.example.com",
		"empty label":        "api..example.com",
		"leading hyphen":     "-api.example.com",
		"trailing hyphen":    "api-.example.com",
		"non-ASCII":          "bücher.example",
		"fullwidth dot":      "api。example。com",
		"percent escape":     "api%2eexample.com",
		"label too long":     strings.Repeat("a", 64) + ".example.com",
		"name too long":      strings.Repeat("a.", 127) + "com",
		"newline":            "api.example.com\nHost: evil",
		"carriage return":    "api.example.com\r",
		"tab":                "api.example.com\t",
		"backslash":          "api.example.com\\@evil",
		"only dots":          "...",
		"hex mapped address": "::ffff:0x7f.0.0.1",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseTarget(host)
			assert.Error(t, err, "%q was accepted", host)
		})
	}
}

func TestClassifyAddresses(t *testing.T) {
	never := []string{"169.254.169.254", "169.254.1.1", "fe80::1", "::ffff:169.254.169.254", "fd00:ec2::254", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "255.255.255.255", "100.100.100.200", "64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "192.0.0.192"}
	private := []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "100.64.0.1", "fc00::1", "fd12:3456::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "2002:a00:1::1", "198.18.0.1"}
	public := []string{"93.184.216.34", "8.8.8.8", "2606:4700:4700::1111", "::ffff:8.8.8.8", "172.32.0.1", "100.128.0.1"}
	for _, text := range never {
		assert.Equal(t, addrNever, classify(netip.MustParseAddr(text)), text)
	}
	for _, text := range private {
		assert.Equal(t, addrPrivate, classify(netip.MustParseAddr(text)), text)
	}
	for _, text := range public {
		assert.Equal(t, addrPublic, classify(netip.MustParseAddr(text)), text)
	}
}

// staticDNS answers every name with the same addresses.
type staticDNS map[string][]string

func (s staticDNS) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	var addrs []netip.Addr
	for _, text := range s[host] {
		addrs = append(addrs, netip.MustParseAddr(text))
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return addrs, nil
}

func (staticDNS) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	return "", nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

func (s staticDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if records, ok := s["txt:"+name]; ok {
		return records, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func TestBrokerDialsThroughTheEgressProxyByAddress(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	asked := make(chan string, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				reader := bufio.NewReader(conn)
				request, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				asked <- request.Method + " " + request.Host
				_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\npong"))
			}()
		}
	}()
	proxy, err := url.Parse("http://" + listener.Addr().String())
	require.NoError(t, err)

	run := NewRun("orders")
	run.AllowedPrivateHosts = []string{"db.internal:5432"}
	direct := make(chan string, 4)
	broker := NewBroker(BrokerConfig{
		Permissions: pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "api.example.com", Port: 443}, {Host: "db.internal", Port: 5432}}},
		Run:         run,
		EgressProxy: proxy,
		Resolver:    staticDNS{"api.example.com": {"93.184.216.34"}, "db.internal": {"10.0.0.5"}},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != listener.Addr().String() {
				direct <- address
				client, server := net.Pipe()
				_ = server.Close()
				return client, nil
			}
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, address)
		},
	})

	conn, err := broker.Dial(t.Context(), "api.example.com", 443)
	require.NoError(t, err)
	buf := make([]byte, 4)
	_, err = conn.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "pong", string(buf))
	_ = conn.Close()
	// The proxy is asked for the address that was checked, never the name, so it cannot resolve the name to somewhere else.
	assert.Equal(t, "CONNECT 93.184.216.34:443", <-asked)

	// A private address the pipeline allows is reached directly: the proxy is for the way out.
	conn, err = broker.Dial(t.Context(), "db.internal", 5432)
	require.NoError(t, err)
	_ = conn.Close()
	assert.Equal(t, "10.0.0.5:5432", <-direct)
}

func TestBrokerPolicyLimits(t *testing.T) {
	dns := staticDNS{"api.example.com": {"93.184.216.34"}, "db.internal": {"10.0.0.5"}, "marmot-db.internal": {"10.0.0.9"}, "alias.example.com": {"10.0.0.9"}}
	rules := pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "api.example.com", Port: 443}, {Host: "api.example.com", Port: 8443}, {Host: "db.internal", Port: 5432}, {Host: "marmot-db.internal", Port: 5432}, {Host: "alias.example.com", Port: 5432}}}
	dial := func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() { _ = server.Close() }()
		return client, nil
	}
	newRun := func() *Run {
		run := NewRun("orders")
		run.AllowedPrivateHosts = []string{"db.internal:5432", "marmot-db.internal:5432", "alias.example.com:5432"}
		return run
	}

	t.Run("private addresses can be turned off for every pipeline", func(t *testing.T) {
		broker := NewBroker(BrokerConfig{Permissions: rules, Run: newRun(), DenyPrivate: true, Resolver: dns, DialContext: dial})
		_, err := broker.Dial(t.Context(), "db.internal", 5432)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugins.community.allow_private_hosts")
	})
	t.Run("ports outside the allowed list", func(t *testing.T) {
		broker := NewBroker(BrokerConfig{Permissions: rules, Run: newRun(), AllowedPorts: []int{443}, Resolver: dns, DialContext: dial})
		_, err := broker.Dial(t.Context(), "api.example.com", 8443)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugins.community.allowed_ports")
		conn, err := broker.Dial(t.Context(), "api.example.com", 443)
		require.NoError(t, err)
		_ = conn.Close()
	})
	t.Run("Marmot's own database by name and by any other name for its address", func(t *testing.T) {
		broker := NewBroker(BrokerConfig{Permissions: rules, Run: newRun(), OwnEndpoints: []string{"marmot-db.internal:5432"}, Resolver: dns, DialContext: dial})
		for _, host := range []string{"marmot-db.internal", "alias.example.com"} {
			_, err := broker.Dial(t.Context(), host, 5432)
			require.Error(t, err, host)
			assert.Contains(t, err.Error(), "Marmot's own endpoints", host)
		}
		conn, err := broker.Dial(t.Context(), "db.internal", 5432)
		require.NoError(t, err)
		_ = conn.Close()
	})
	t.Run("bytes", func(t *testing.T) {
		run := newRun()
		run.Limits = RunLimits{Bytes: 8}
		broker := NewBroker(BrokerConfig{Permissions: rules, Run: run, Resolver: dns, DialContext: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				buf := make([]byte, 64)
				for {
					if _, err := server.Read(buf); err != nil {
						return
					}
				}
			}()
			return client, nil
		}})
		conn, err := broker.Dial(t.Context(), "api.example.com", 443)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_, err = conn.Write([]byte("12345678"))
		require.NoError(t, err)
		_, err = conn.Write([]byte("9"))
		require.Error(t, err)
	})
	t.Run("large TXT answers", func(t *testing.T) {
		run := newRun()
		run.Limits = RunLimits{TXTBytes: 16}
		big := staticDNS{"txt:api.example.com": {strings.Repeat("x", 64)}}
		broker := NewBroker(BrokerConfig{Permissions: rules, Run: run, Resolver: big})
		_, err := broker.LookupTXT(t.Context(), "api.example.com")
		require.Error(t, err)
	})
	t.Run("without a manifest nothing is reachable", func(t *testing.T) {
		broker := NewBroker(BrokerConfig{Run: newRun(), Resolver: dns, DialContext: dial})
		_, err := broker.Dial(t.Context(), "api.example.com", 443)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"- {host: api.example.com, port: 443}"`)
	})
}
