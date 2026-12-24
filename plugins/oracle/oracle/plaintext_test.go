package oracle

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// peeked is a connection whose first bytes were looked at.
type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p peeked) Read(b []byte) (int, error) { return p.r.Read(b) }

// refuses answers a connect packet as a listener does that has no such service.
func refuses(conn net.Conn) {
	head := make([]byte, 8)
	if _, err := io.ReadFull(conn, head); err != nil || head[4] != 1 {
		return
	}
	if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint16(head))-8); err != nil {
		return
	}
	text := "(DESCRIPTION=(ERR=12514))"
	out := binary.BigEndian.AppendUint16(nil, uint16(12+len(text))) //nolint:gosec // G115: a few bytes
	out = append(out, 0, 0, 4, 0, 0, 0, 34, 0)
	out = binary.BigEndian.AppendUint16(out, uint16(len(text))) //nolint:gosec // G115: a few bytes
	_, _ = conn.Write(append(out, text...))
}

// listen starts a server that hands a TLS handshake to onTLS and everything else to onPlain.
func listen(t *testing.T, onTLS, onPlain func(net.Conn)) *Config {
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
				p := peeked{conn, bufio.NewReader(conn)}
				first, err := p.r.Peek(1)
				switch {
				case err != nil:
				case first[0] == 0x16:
					onTLS(p)
				default:
					onPlain(p)
				}
			}()
		}
	}()
	return &Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, ServiceName: "x", User: "u", Password: "p", SSL: true}
}

func TestSpeaksPlainText(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	handshake := func(version uint16, auth tls.ClientAuthType) func(net.Conn) {
		return func(conn net.Conn) {
			_ = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, ClientAuth: auth, MaxVersion: version}).Handshake()
		}
	}
	hangUp := func(net.Conn) {}
	for what, tc := range map[string]struct {
		onTLS, onPlain func(net.Conn)
		want           bool
	}{
		"hangs up on a handshake and answers without":                 {hangUp, refuses, true},
		"hangs up on everything":                                      {hangUp, hangUp, false},
		"is another server":                                           {hangUp, func(c net.Conn) { _, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) }, false},
		"takes both, and closes after the handshake":                  {handshake(0, tls.NoClientCert), refuses, false},
		"takes both, and wants a client certificate in the handshake": {handshake(tls.VersionTLS12, tls.RequireAnyClientCert), refuses, false},
	} {
		t.Run(what, func(t *testing.T) {
			assert.Equal(t, tc.want, listen(t, tc.onTLS, tc.onPlain).speaksPlainText(t.Context()))
		})
	}
}

func TestAListenerWithoutTLSIsNamed(t *testing.T) {
	hangUp := func(net.Conn) {}
	open := func(c *Config) string {
		_, err := openConnection(context.Background(), c)
		require.Error(t, err)
		return err.Error()
	}
	assert.Contains(t, open(listen(t, hangUp, refuses)), "first record does not look like a TLS handshake")
	assert.NotContains(t, open(listen(t, hangUp, hangUp)), "TLS")
}
