package kafka

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kfake"
)

const notTLS = "first record does not look like a TLS handshake"

func testCertificate(t *testing.T) *tls.Config {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	server.StartTLS()
	t.Cleanup(server.Close)
	return &tls.Config{Certificates: server.TLS.Certificates}
}

func brokers(t *testing.T, opts ...kfake.Opt) string {
	t.Helper()
	c, err := kfake.NewCluster(append(opts, kfake.NumBrokers(1))...)
	require.NoError(t, err)
	t.Cleanup(c.Close)
	return c.ListenAddrs()[0]
}

// serve answers every connection with handle.
func serve(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				handle(conn)
			}()
		}
	}()
	return l.Addr().String()
}

func TestABrokerWithoutTLSIsNamedAsOne(t *testing.T) {
	signIn := pluginsdk.RawConfig{"type": "sasl_plaintext", "username": "marmot", "password": "hunter2", "mechanism": "SCRAM-SHA-256"}
	plain := brokers(t)
	guarded := brokers(t, kfake.EnableSASL(), kfake.Superuser("SCRAM-SHA-256", "marmot", "hunter2"))
	for name, config := range map[string]pluginsdk.RawConfig{
		"no TLS":                          {"bootstrap_servers": plain},
		"no TLS, sign in first":           {"bootstrap_servers": guarded, "authentication": map[string]any(signIn)},
		"no TLS, after one that is down":  {"bootstrap_servers": "127.0.0.1:1," + plain},
		"no TLS, though a CA is accepted": {"bootstrap_servers": plain, "tls": map[string]any{"skip_verify": true}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Discover(t.Context(), config)
			require.ErrorContains(t, err, notTLS)
			config["tls"] = map[string]any{"enabled": false}
			_, err = (&Source{}).Discover(t.Context(), config)
			require.NoError(t, err, "without TLS it connects")
		})
	}
}

func TestOnlyABrokerWithoutTLSIsNamedAsOne(t *testing.T) {
	cert := testCertificate(t)
	secure := brokers(t, kfake.TLS(cert), kfake.EnableSASL(), kfake.Superuser("SCRAM-SHA-256", "marmot", "hunter2"))
	wrong := map[string]any{"type": "sasl_ssl", "username": "marmot", "password": "wrong", "mechanism": "SCRAM-SHA-256"}
	trusting := map[string]any{"skip_verify": true}
	for name, config := range map[string]pluginsdk.RawConfig{
		"a certificate nobody vouches for": {"bootstrap_servers": secure, "authentication": wrong},
		"a wrong password over TLS":        {"bootstrap_servers": secure, "authentication": wrong, "tls": trusting},
		"no sign-in where one is needed":   {"bootstrap_servers": secure, "tls": trusting},
		"nothing there":                    {"bootstrap_servers": "127.0.0.1:1"},
		"hangs up on everyone":             {"bootstrap_servers": serve(t, func(net.Conn) {})},
		"is no broker":                     {"bootstrap_servers": serve(t, func(c net.Conn) { _, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) })},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := (&Source{}).Discover(t.Context(), config)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), notTLS)
		})
	}
}

// What is sent without TLS to find out holds neither the user nor the password.
func TestAskingWithoutTLSSendsNothingSecret(t *testing.T) {
	seen := make(chan []byte, 100)
	addr := serve(t, func(c net.Conn) {
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		got, _ := io.ReadAll(io.LimitReader(c, 1<<16))
		seen <- got
	})
	s := &Source{config: &Config{BootstrapServers: addr, Authentication: &AuthConfig{Type: "sasl_ssl", Username: "marmot", Password: "hunter2", Mechanism: "PLAIN"}}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	s.speaksPlainText(ctx)
	answersPlainText(ctx, addr)
	require.Eventually(t, func() bool { return len(seen) >= 2 }, 3*time.Second, 10*time.Millisecond)
	for len(seen) > 0 {
		got := string(<-seen)
		assert.NotContains(t, got, "marmot")
		assert.NotContains(t, got, "hunter2")
	}
}
