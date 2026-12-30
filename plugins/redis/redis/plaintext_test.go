package redis

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serve starts a server that does this with every connection.
func serve(t *testing.T, with func(net.Conn)) *Source {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				with(conn)
			}()
		}
	}()
	return &Source{config: &Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, TLS: true}}
}

// certificate is a self-signed one for a test server.
func certificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestSpeaksPlainText(t *testing.T) {
	answer := func(with string) func(net.Conn) {
		return func(conn net.Conn) {
			if line, err := bufio.NewReader(conn).ReadString('\n'); err == nil && line == "PING\r\n" {
				_, _ = conn.Write([]byte(with))
			}
		}
	}
	for what, tc := range map[string]struct {
		with func(net.Conn)
		want bool
	}{
		"answers":              {answer("+PONG\r\n"), true},
		"wants a password":     {answer("-NOAUTH Authentication required.\r\n"), true},
		"is in protected mode": {answer("-DENIED Redis is running in protected mode\r\n"), true},
		"is something else":    {answer("HTTP/1.1 400 Bad Request\r\n"), false},
		"hangs up":             {func(net.Conn) {}, false},
		"speaks TLS": {func(c net.Conn) {
			_ = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{certificate(t)}}).Handshake()
		}, false},
		"wants a client's papers": {func(c net.Conn) {
			_ = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{certificate(t)}, ClientAuth: tls.RequireAnyClientCert}).Handshake()
		}, false},
	} {
		t.Run(what, func(t *testing.T) {
			assert.Equal(t, tc.want, serve(t, tc.with).speaksPlainText(t.Context()))
		})
	}
}

// A server that takes the handshake and then says nothing is slow or stuck, and does not speak plain text.
func TestASilentTLSServerIsNotTakenForPlainText(t *testing.T) {
	config := &tls.Config{Certificates: []tls.Certificate{certificate(t)}}
	s := serve(t, func(conn net.Conn) {
		if tls.Server(conn, config).Handshake() == nil {
			time.Sleep(time.Minute)
		}
	})
	s.config.TLSInsecure = true
	client, err := s.createClient()
	require.NoError(t, err)
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), firstWait+4*time.Second)
	defer cancel()
	assert.NotContains(t, s.ping(ctx, client).Error(), "TLS handshake")
}
