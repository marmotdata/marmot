package suggest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testerPassword = "canary-value"

// testerServer keeps every byte that reaches it.
type testerServer struct {
	addr  string
	mu    sync.Mutex
	heard bytes.Buffer
}

func (s *testerServer) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heard.Write(b)
}

func (s *testerServer) said() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heard.String()
}

type testerConn struct {
	net.Conn
	heard io.Writer
}

func (c testerConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	_, _ = c.heard.Write(b[:n])
	return n, err
}

func testerListen(t *testing.T, handle func(net.Conn)) *testerServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	s := &testerServer{addr: listener.Addr().String()}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(time.Minute))
				handle(testerConn{conn, s})
			}()
		}
	}()
	return s
}

// testerBroker does as Kafka does without TLS: it hangs up on a handshake, whose first bytes it takes for a length that is too great, and says which versions it knows.
func testerBroker(c net.Conn) {
	for {
		head := make([]byte, 12)
		if _, err := io.ReadFull(c, head); err != nil {
			return
		}
		size := binary.BigEndian.Uint32(head)
		if size < 8 || size > 1<<20 {
			return
		}
		if _, err := io.CopyN(io.Discard, c, int64(size)-8); err != nil {
			return
		}
		// The correlation of the request, no error and no versions
		_, _ = c.Write(append(append([]byte{0, 0, 0, 10}, head[8:12]...), 0, 0, 0, 0, 0, 0))
	}
}

// testerCertificate vouches for itself. The path is of the file a client can trust it by.
func testerCertificate(t *testing.T, until time.Time) (*tls.Config, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	of := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kafka"}, NotBefore: until.Add(-48 * time.Hour), NotAfter: until,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, of, of, &key.PublicKey, key)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}, path
}

func TestTesterKafkaIsOfferedToGoOnWithoutTLSOnlyWhereTheBrokerHasNone(t *testing.T) {
	valid, ca := testerCertificate(t, time.Now().Add(time.Hour))
	expired, expiredCA := testerCertificate(t, time.Now().Add(-time.Hour))
	over := func(config *tls.Config, then func(net.Conn)) func(net.Conn) {
		return func(c net.Conn) {
			if secured := tls.Server(c, config); secured.Handshake() == nil {
				then(secured)
			}
		}
	}
	hold := func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }
	plain := testerListen(t, testerBroker)
	secure := testerListen(t, over(valid, testerBroker))
	servers := []*testerServer{
		plain, secure,
		testerListen(t, over(expired, testerBroker)),
		testerListen(t, over(valid, func(net.Conn) {})),
		testerListen(t, hold),
		testerListen(t, func(net.Conn) {}),
		testerListen(t, func(c net.Conn) { _, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) }),
	}
	yes := &runs.LessSafeSetting{Reason: "plaintext", Setting: "tls.enabled", Value: false}
	type group = map[string]any
	cases := map[string]struct {
		servers string
		tls     any
		want    *runs.LessSafeSetting
	}{
		"plain, tls left out":                        {plain.addr, nil, yes},
		"plain, tls on":                              {plain.addr, group{"enabled": true}, yes},
		"plain, as the form sends it":                {plain.addr, group{"enabled": true, "ca_cert_path": "", "skip_verify": false}, yes},
		"plain, a certificate is given":              {plain.addr, group{"ca_cert_path": ca}, yes},
		"plain, any certificate would do":            {plain.addr, group{"skip_verify": true}, yes},
		"plain, after an absent one":                 {"127.0.0.1:1, " + plain.addr, nil, yes},
		"plain beside one with TLS":                  {plain.addr + "," + secure.addr, nil, nil},
		"one with TLS beside plain":                  {secure.addr + "," + plain.addr, nil, nil},
		"an unknown certificate":                     {secure.addr, nil, nil},
		"an expired certificate":                     {servers[2].addr, group{"ca_cert_path": expiredCA}, nil},
		"hangs up after TLS, as on a wrong password": {servers[3].addr, group{"ca_cert_path": ca}, nil},
		"hangs":                    {servers[4].addr, nil, nil},
		"hangs up on anyone":       {servers[5].addr, nil, nil},
		"the port of a web server": {servers[6].addr, nil, nil},
		"absent":                   {"127.0.0.1:1", nil, nil},
	}
	for _, id := range []string{"kafka", "redpanda", "confluent"} {
		source := builtPlugin(t, id)
		entry, err := plugin.GetRegistry().Get(id)
		require.NoError(t, err)
		for name, tc := range cases {
			t.Run(id+"/"+name, func(t *testing.T) {
				t.Parallel()
				config := plugin.RawPluginConfig{"bootstrap_servers": tc.servers, "authentication": group{"type": "sasl_ssl", "mechanism": "PLAIN", "username": "marmot", "password": testerPassword}}
				if tc.tls != nil {
					config["tls"] = tc.tls
				}
				validated, err := source.Validate(config)
				require.NoError(t, err)
				result := runs.TestConnection(t.Context(), pluginsdk.Meta{}, source, validated, 0)
				require.False(t, result.Succeeded)
				want := tc.want
				if id == "confluent" {
					want = nil
				}
				assert.Equal(t, want, runs.FindLessSafeSetting(result.Error, entry.Meta.ConfigSpec, config), result.Error)
				t.Logf("%d ms: %s", result.DurationMs, result.Error)
			})
		}
		// Whoever writes tls.enabled: false for Confluent by hand still gets TLS
		if id == "confluent" {
			t.Run("confluent/TLS off by hand", func(t *testing.T) {
				config := plugin.RawPluginConfig{"bootstrap_servers": plain.addr, "tls": group{"enabled": false}, "authentication": group{"username": "marmot", "password": testerPassword}}
				validated, err := source.Validate(config)
				require.NoError(t, err)
				result := runs.TestConnection(t.Context(), pluginsdk.Meta{}, source, validated, 0)
				assert.Nil(t, runs.FindLessSafeSetting(result.Error, entry.Meta.ConfigSpec, config), result.Error)
			})
		}
	}
	t.Cleanup(func() {
		for _, s := range servers {
			assert.False(t, strings.Contains(s.said(), testerPassword), "the password went out without TLS")
		}
	})
}
