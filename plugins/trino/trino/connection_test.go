package trino

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	trinoclient "github.com/trinodb/trino-go-client/trino"
)

func TestDriverConfig_KeepsALoginApartFromTheHost(t *testing.T) {
	for _, odd := range []string{"x@other.example:1/?custom_client=y&", "a:b@c/d?e#f%41 g"} {
		cfg := (&Config{Host: "trino.internal", Port: 8443, User: odd, Password: odd, Secure: true, SSLCertPath: ""}).driverConfig()
		_, err := trinoclient.NewConnector(cfg)
		require.NoError(t, err)

		server, err := url.Parse(cfg.ServerURI)
		require.NoError(t, err)
		password, _ := server.User.Password()
		assert.Equal(t, []string{"https", "trino.internal:8443", odd, odd}, []string{server.Scheme, server.Host, server.User.Username(), password})
		assert.Empty(t, cfg.CustomClientName)
	}
}

func TestDriverConfig_SendsAPasswordOnlyOverHTTPS(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config Config
		want   string
	}{
		{"plain HTTP", Config{Password: "pw"}, "http://me@h:1"},
		{"HTTPS", Config{Password: "pw", Secure: true}, "https://me:pw@h:1"},
		{"an access token signs in instead", Config{Password: "pw", AccessToken: "t&x=1", Secure: true}, "https://me@h:1"},
	} {
		tc.config.Host, tc.config.Port, tc.config.User = "h", 1, "me"
		cfg := tc.config.driverConfig()

		assert.Equal(t, tc.want, cfg.ServerURI, tc.name)
		assert.Equal(t, tc.config.AccessToken, cfg.AccessToken, tc.name)
	}
}

func TestOpenDB_SignsInWithThePassword(t *testing.T) {
	const odd = "a@c/d?e#f%41 g"
	var user, password string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); ok {
			user, password = u, p
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	cert := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	number, err := strconv.Atoi(port)
	require.NoError(t, err)

	_, err = openDB(context.Background(), &Config{Host: host, Port: number, User: "me", Password: odd, Secure: true, SSLCertPath: cert})

	require.Error(t, err)
	assert.Equal(t, []string{"me", odd}, []string{user, password})
}

func TestOpenDB_SaysWhyAPasswordIsNotSentOverHTTP(t *testing.T) {
	var sent bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = sent || r.Header.Get("Authorization") != ""
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	number, err := strconv.Atoi(port)
	require.NoError(t, err)

	_, err = openDB(context.Background(), &Config{Host: host, Port: number, User: "me", Password: "pw"})

	require.ErrorContains(t, err, "the password isn't sent, as Trino takes one over HTTPS only")
	assert.False(t, sent)
}

func TestValidate_RefusesMoreThanAHost(t *testing.T) {
	for _, host := range []string{"https://trino.internal", "me:s3cret@trino.internal"} {
		_, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": host, "user": "me"})
		require.ErrorContains(t, err, "host must be")
		assert.NotContains(t, err.Error(), "s3cret")
	}
}
