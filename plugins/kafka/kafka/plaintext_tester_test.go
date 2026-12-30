package kafka

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kfake"
)

// testerLimit is the ten seconds the client gets, the five of the question asked after it and some slack for a busy machine.
const testerLimit = 20 * time.Second

func testerDiscover(t *testing.T, config pluginsdk.RawConfig) (string, time.Duration) {
	t.Helper()
	start := time.Now()
	_, err := (&Source{}).Discover(t.Context(), config)
	require.Error(t, err)
	return err.Error(), time.Since(start)
}

// testerPipe passes everything on to a broker in both directions.
func testerPipe(client net.Conn, addr string) {
	broker, err := net.Dial("tcp", addr)
	if err != nil {
		return
	}
	defer broker.Close()
	go func() { _, _ = io.Copy(broker, client); broker.Close() }()
	_, _ = io.Copy(client, broker)
}

func TestTesterFailuresThatAreNotAPlainTextBroker(t *testing.T) {
	cert := testCertificate(t)
	plain := brokers(t)
	withTLS := func(change func(*tls.Config), then func(net.Conn)) func(net.Conn) {
		config := cert.Clone()
		change(config)
		return func(c net.Conn) {
			secured := tls.Server(c, config)
			_ = secured.SetDeadline(time.Now().Add(30 * time.Second))
			if secured.Handshake() == nil {
				then(secured)
			}
		}
	}
	wantsClient := func(version uint16) func(*tls.Config) {
		return func(c *tls.Config) {
			c.ClientAuth, c.ClientCAs, c.MinVersion, c.MaxVersion = tls.RequireAndVerifyClientCert, x509.NewCertPool(), version, version
		}
	}
	hold := func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }
	for name, handle := range map[string]func(net.Conn){
		"wants a client certificate, TLS 1.2": withTLS(wantsClient(tls.VersionTLS12), hold),
		"wants a client certificate, TLS 1.3": withTLS(wantsClient(tls.VersionTLS13), hold),
		"only TLS 1.0":                        withTLS(func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS10 }, hold), //nolint:gosec // G402: a server too old for the client
		"TLS, then hangs up":                  withTLS(func(*tls.Config) {}, func(net.Conn) {}),
		"TLS, then silent":                    withTLS(func(*tls.Config) {}, hold),
		"silent":                              hold,
		"repeats what it hears":               func(c net.Conn) { _, _ = io.Copy(c, c) },
		"resets":                              func(c net.Conn) { _ = c.(*net.TCPConn).SetLinger(0) },
		"drips": func(c net.Conn) {
			for {
				if _, err := c.Write([]byte{0}); err != nil {
					return
				}
				time.Sleep(300 * time.Millisecond)
			}
		},
		"speaks first": func(c net.Conn) { _, _ = c.Write([]byte("220 mail.example.com ESMTP\r\n")); hold(c) },
		// A gateway that finds the broker by the name asked for, and speaks plain text to nobody
		"hangs up without a server name": func(c net.Conn) {
			named := false
			config := cert.Clone()
			config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				named = hello.ServerName != ""
				if !named {
					c.Close()
				}
				return nil, nil
			}
			if secured := tls.Server(c, config); secured.Handshake() == nil {
				testerPipe(secured, plain)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, sign := range []map[string]any{nil, {"type": "sasl_ssl", "username": "marmot", "password": "hunter2", "mechanism": "PLAIN"}} {
				config := pluginsdk.RawConfig{"bootstrap_servers": serve(t, handle), "tls": map[string]any{"skip_verify": true}}
				if sign != nil {
					config["authentication"] = sign
				}
				message, took := testerDiscover(t, config)
				t.Logf("%s: %s", took.Round(time.Millisecond), message)
				assert.NotContains(t, message, notTLS)
				assert.Less(t, took, testerLimit)
			}
		})
	}
}

func TestTesterAFloodIsBounded(t *testing.T) {
	block := bytes.Repeat([]byte{0x16, 3, 3, 0x40, 0}, 1<<14)
	for name, first := range map[string][]byte{"of zeros": make([]byte, 1<<16), "of TLS records": block} {
		var sent atomic.Int64
		addr := serve(t, func(c net.Conn) {
			for {
				n, err := c.Write(first)
				sent.Add(int64(n))
				if err != nil {
					return
				}
			}
		})
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		message, took := testerDiscover(t, pluginsdk.RawConfig{"bootstrap_servers": addr})
		runtime.ReadMemStats(&after)
		t.Logf("%s: %s, %d KiB sent, %d KiB allocated: %s", name, took.Round(time.Millisecond), sent.Load()>>10, (after.TotalAlloc-before.TotalAlloc)>>10, message)
		assert.NotContains(t, message, notTLS)
		assert.Less(t, took, testerLimit)
		assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(64<<20))
	}
}

// Everything a broker without TLS is ever sent, from the first try to the question.
func TestTesterNothingAboutThePipelineIsSentWithoutTLS(t *testing.T) {
	plain := brokers(t)
	var mu sync.Mutex
	var heard bytes.Buffer
	addr := serve(t, func(c net.Conn) {
		broker, err := net.Dial("tcp", plain)
		if err != nil {
			return
		}
		defer broker.Close()
		go func() { _, _ = io.Copy(c, broker); c.Close() }()
		buf := make([]byte, 4096)
		for {
			n, err := c.Read(buf)
			mu.Lock()
			heard.Write(buf[:n])
			mu.Unlock()
			if n > 0 {
				_, _ = broker.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	})
	for _, mechanism := range []string{"PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512"} {
		message, took := testerDiscover(t, pluginsdk.RawConfig{
			"bootstrap_servers": addr, "client_id": "secret-client", "consumer_config": map[string]any{"a": "secret-setting"},
			"authentication": map[string]any{"type": "sasl_ssl", "username": "secret-user", "password": "secret-password", "mechanism": mechanism},
		})
		t.Log(took.Round(time.Millisecond))
		assert.Contains(t, message, notTLS)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.NotZero(t, heard.Len())
	assert.NotContains(t, heard.String(), "secret")
}

func TestTesterListsOfServers(t *testing.T) {
	cert := testCertificate(t)
	plain := brokers(t)
	secure := brokers(t, kfake.TLS(cert), kfake.EnableSASL(), kfake.Superuser("PLAIN", "marmot", "hunter2"))
	wrong := map[string]any{"type": "sasl_ssl", "username": "marmot", "password": "wrong", "mechanism": "PLAIN"}
	try := func(servers string) string {
		message, took := testerDiscover(t, pluginsdk.RawConfig{"bootstrap_servers": servers, "authentication": wrong, "tls": map[string]any{"skip_verify": true}})
		t.Logf("%s: %s", took.Round(time.Millisecond), message)
		return message
	}
	t.Run("a wrong password over TLS, with another server first that has none", func(t *testing.T) {
		assert.NotContains(t, try(plain+","+secure), notTLS)
	})
	t.Run("a wrong password over TLS, with another server last that has none", func(t *testing.T) {
		assert.NotContains(t, try(secure+","+plain), notTLS)
	})
	t.Run("several without TLS", func(t *testing.T) {
		assert.Contains(t, try(plain+","+brokers(t)), notTLS)
	})
	t.Run("a space in the list", func(t *testing.T) {
		servers := "127.0.0.1:1, " + plain
		if strings.Contains(try(servers), notTLS) {
			_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"bootstrap_servers": servers, "tls": map[string]any{"enabled": false}})
			assert.NoError(t, err, "turning TLS off is offered, so it has to help")
		}
	})
}

func TestTesterServersWrittenByHand(t *testing.T) {
	plain := brokers(t)
	off := map[string]any{"enabled": false}
	for _, servers := range []string{" " + plain, plain + " ", plain + ",", "," + plain, " , " + plain + " ,, ", "\t" + plain + "\n"} {
		_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"bootstrap_servers": servers, "tls": off})
		assert.NoError(t, err, "%q", servers)
		message, _ := testerDiscover(t, pluginsdk.RawConfig{"bootstrap_servers": servers})
		assert.Contains(t, message, notTLS, "%q", servers)
	}
	// With no server named, the client must not turn to one of its own choosing, such as this machine
	for _, servers := range []string{" ", ",", " , "} {
		s := &Source{}
		_, err := s.Discover(t.Context(), pluginsdk.RawConfig{"bootstrap_servers": servers, "tls": off})
		require.Error(t, err, "%q", servers)
		t.Logf("%q: %v", servers, err)
		assert.NotContains(t, err.Error(), "127.0.0.1:9092", "%q", servers)
		assert.NotContains(t, err.Error(), "unable to dial", "%q", servers)
	}
}

// Three servers that differ, in every order.
func TestTesterEveryServerThatAnswersCounts(t *testing.T) {
	plain, secure := brokers(t), brokers(t, kfake.TLS(testCertificate(t)))
	silent := serve(t, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
	odd := serve(t, func(c net.Conn) { _, _ = c.Write([]byte("220 mail.example.com ESMTP\r\n")) })
	dead := "127.0.0.1:1"
	for _, c := range []struct {
		servers []string
		plain   bool
	}{
		{[]string{plain}, true},
		{[]string{plain, dead}, true},
		{[]string{dead, plain, dead}, true},
		{[]string{plain, plain, plain}, true},
		{[]string{dead, dead}, false},
		{[]string{plain, secure}, false},
		{[]string{secure, plain}, false},
		{[]string{plain, odd}, false},
		{[]string{odd, plain}, false},
		{[]string{plain, dead, secure}, false},
		{[]string{plain, silent}, false},
		{[]string{silent, plain}, false},
	} {
		s := &Source{config: &Config{BootstrapServers: strings.Join(c.servers, ", ")}}
		start := time.Now()
		assert.Equal(t, c.plain, s.speaksPlainText(t.Context()), "%v", c.servers)
		assert.Less(t, time.Since(start), 8*time.Second)
	}
}

// firstByte lets a listener see how a connection opens before it is served.
type firstByte struct {
	net.Listener
	answer string
}

type opened struct {
	net.Conn
	answer string
	begun  bool
}

func (l firstByte) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return &opened{Conn: c, answer: l.answer}, err
}

// Read answers a TLS handshake in plain text.
func (c *opened) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 && !c.begun && b[0] == 0x16 {
		_, _ = c.Conn.Write([]byte(c.answer))
		return 0, io.EOF
	}
	c.begun = c.begun || n > 0
	return n, err
}

// The bootstrap server speaks TLS and names a broker that does not: the later calls meet it, and turning TLS off would not help with the first.
func TestTesterABrokerNamedByAnotherAnswersWithoutTLS(t *testing.T) {
	for name, answer := range map[string]string{"closes": "", "says something": "this is not TLS, whatever it is\r\n"} {
		t.Run(name, func(t *testing.T) {
			plain := brokers(t, kfake.SeedTopics(1, "orders"), kfake.ListenFn(func(network, address string) (net.Listener, error) {
				l, err := net.Listen(network, address)
				return firstByte{l, answer}, err
			}))
			secure := serve(t, func(c net.Conn) {
				testerPipe(tls.Server(c, testCertificate(t)), plain)
			})
			for range 20 {
				if _, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"bootstrap_servers": secure, "tls": map[string]any{"skip_verify": true}}); err != nil {
					assert.NotContains(t, err.Error(), notTLS)
				}
			}
		})
	}
}
