package mongodb

import (
	"bufio"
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
	"go.mongodb.org/mongo-driver/bson"
)

// peeked is a connection whose first bytes were looked at.
type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p peeked) Read(b []byte) (int, error) { return p.r.Read(b) }

// serve starts a server that answers MongoDB's hello and ping in plain text, and hands a TLS handshake to onTLS.
func serve(t *testing.T, onTLS func(net.Conn)) *Source {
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
				if err != nil {
					return
				}
				if first[0] == 0x16 {
					onTLS(p)
					return
				}
				answerMongo(p)
			}()
		}
	}()
	return &Source{config: &Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, TLS: true}}
}

func answerMongo(conn net.Conn) {
	const opReply, opQuery, opMsg = 1, 2004, 2013
	doc, _ := bson.Marshal(bson.M{"ok": 1, "ismaster": true, "isWritablePrimary": true, "helloOk": true, "minWireVersion": 0, "maxWireVersion": 21, "maxBsonObjectSize": 16777216, "maxMessageSizeBytes": 48000000, "maxWriteBatchSize": 100000})
	for {
		head := make([]byte, 16)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		if _, err := io.CopyN(io.Discard, conn, int64(binary.LittleEndian.Uint32(head))-16); err != nil {
			return
		}
		code, body := uint32(opMsg), append(make([]byte, 5), doc...)
		if binary.LittleEndian.Uint32(head[12:]) == opQuery {
			code, body = opReply, append(make([]byte, 20), doc...)
			binary.LittleEndian.PutUint32(body[16:], 1)
		}
		out := binary.LittleEndian.AppendUint32(nil, uint32(16+len(body))) //nolint:gosec // G115: a few hundred bytes
		out = binary.LittleEndian.AppendUint32(out, 1)
		out = append(out, head[4:8]...)
		out = binary.LittleEndian.AppendUint32(out, code)
		if _, err := conn.Write(append(out, body...)); err != nil {
			return
		}
	}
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
	config := func(max uint16, auth tls.ClientAuthType) *tls.Config {
		return &tls.Config{Certificates: []tls.Certificate{certificate(t)}, ClientAuth: auth, MaxVersion: max}
	}
	handshake := func(c *tls.Config) func(net.Conn) {
		return func(conn net.Conn) { _ = tls.Server(conn, c).Handshake() }
	}
	for what, tc := range map[string]struct {
		onTLS func(net.Conn)
		want  bool
	}{
		"hangs up on a handshake":                                     {func(net.Conn) {}, true},
		"answers a handshake in plain text":                           {func(c net.Conn) { _, _ = c.Write([]byte("no such command\r\n")) }, true},
		"takes both, and closes after the handshake":                  {handshake(config(0, tls.NoClientCert)), false},
		"takes both, and wants a client certificate":                  {handshake(config(0, tls.RequireAnyClientCert)), false},
		"takes both, and wants a client certificate in the handshake": {handshake(config(tls.VersionTLS12, tls.RequireAnyClientCert)), false},
	} {
		t.Run(what, func(t *testing.T) {
			assert.Equal(t, tc.want, serve(t, tc.onTLS).speaksPlainText(t.Context()))
		})
	}
}
