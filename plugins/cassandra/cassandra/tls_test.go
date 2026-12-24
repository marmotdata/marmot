package cassandra

import (
	"crypto/tls"
	"encoding/pem"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With a dialer of its own the plugin makes the TLS settings itself, so which certificates it accepts is checked against a server.
func TestConnect_AcceptsOnlyACertificateItWasToldToTrust(t *testing.T) {
	signed := httptest.NewUnstartedServer(nil)
	signed.StartTLS()
	defer signed.Close()

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: signed.Certificate().Raw}), 0o600))

	for name, tc := range map[string]struct {
		caCert     string
		skipVerify bool
		host       string
		trusted    bool
	}{
		"its CA":                    {caCert: caFile, host: "127.0.0.1", trusted: true},
		"its CA, another address":   {caCert: caFile, host: "127.0.0.2"},
		"no CA":                     {host: "127.0.0.1"},
		"no CA and no verification": {skipVerify: true, host: "127.0.0.1", trusted: true},
	} {
		t.Run(name, func(t *testing.T) {
			listener, err := tls.Listen("tcp4", net.JoinHostPort(tc.host, "0"), &tls.Config{Certificates: signed.TLS.Certificates, MinVersion: tls.VersionTLS12})
			if err != nil && tc.host == "127.0.0.2" {
				t.Skip("this system has only 127.0.0.1")
			}
			require.NoError(t, err)
			defer listener.Close()
			trusted := make(chan bool, 16)
			go func() {
				for {
					c, err := listener.Accept()
					if err != nil {
						return
					}
					// Only a client that accepts the certificate sends anything after the handshake.
					n, _ := c.Read(make([]byte, 1))
					trusted <- n == 1
					_ = c.Close()
				}
			}()

			_, err = connect(&Config{Hosts: []string{tc.host}, Port: listener.Addr().(*net.TCPAddr).Port, SSL: true, SSLCACert: tc.caCert, SSLSkipVerify: tc.skipVerify, ConnectTimeoutSeconds: 5})
			require.Error(t, err, "the server speaks no CQL")
			assert.Equal(t, tc.trusted, <-trusted)
		})
	}
}

func TestConnect_NamesTheCAFileItCannotUse(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.pem")
	_, err := connect(&Config{Hosts: []string{"127.0.0.1"}, Port: 1, SSL: true, SSLCACert: missing, ConnectTimeoutSeconds: 1})
	require.ErrorContains(t, err, missing)

	empty := filepath.Join(t.TempDir(), "empty.pem")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	_, err = connect(&Config{Hosts: []string{"127.0.0.1"}, Port: 1, SSL: true, SSLCACert: empty, ConnectTimeoutSeconds: 1})
	require.ErrorContains(t, err, "no certificate in "+empty)
}
