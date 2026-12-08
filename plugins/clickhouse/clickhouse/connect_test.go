package clickhouse

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseConfig_ConnectionChecks(t *testing.T) {
	base := func(extra pluginsdk.RawConfig) pluginsdk.RawConfig {
		raw := pluginsdk.RawConfig{"host": "clickhouse.example.com", "user": "marmot"}
		for k, v := range extra {
			raw[k] = v
		}
		return raw
	}

	// secure defaults to true, so the cases about plaintext settings turn it off explicitly, the opt-out they describe.
	tests := []struct {
		name    string
		config  pluginsdk.RawConfig
		wantErr string
	}{
		{name: "client certificate over https without a password", config: base(pluginsdk.RawConfig{"protocol": "http", "port": 8443, "secure": true, "ca_file": "/certs/ca.crt", "cert_file": "/certs/tls.crt", "key_file": "/certs/tls.key", "server_name": "clickhouse.internal"})},
		{name: "client certificate over native", config: base(pluginsdk.RawConfig{"port": 9440, "secure": true, "cert_file": "/certs/tls.crt", "key_file": "/certs/tls.key"})},
		{name: "http on a custom port", config: base(pluginsdk.RawConfig{"protocol": "http", "port": 443, "secure": true})},
		{name: "secure native on the old default port still validates", config: base(pluginsdk.RawConfig{"secure": true})},
		{name: "unknown protocol", config: base(pluginsdk.RawConfig{"protocol": "grpc"}), wantErr: "protocol"},
		{name: "cert without key", config: base(pluginsdk.RawConfig{"secure": true, "cert_file": "/certs/tls.crt"}), wantErr: "cert_file and key_file go together"},
		{name: "key without cert", config: base(pluginsdk.RawConfig{"secure": true, "key_file": "/certs/tls.key"}), wantErr: "cert_file and key_file go together"},
		{name: "certificate files without secure", config: base(pluginsdk.RawConfig{"secure": false, "cert_file": "/certs/tls.crt", "key_file": "/certs/tls.key"}), wantErr: "cert_file only applies over TLS, so turn secure on"},
		{name: "server name without secure", config: base(pluginsdk.RawConfig{"secure": false, "server_name": "clickhouse.internal"}), wantErr: "server_name only applies over TLS"},
		{name: "http on the native port", config: base(pluginsdk.RawConfig{"protocol": "http", "port": 9000}), wantErr: "port 9000 is ClickHouse's native port, but the http protocol needs the HTTP port, usually 8443 with secure on or 8123 without"},
		{name: "http on the secure native port", config: base(pluginsdk.RawConfig{"protocol": "http", "port": 9440, "secure": true}), wantErr: "native port"},
		{name: "https on the plain http port", config: base(pluginsdk.RawConfig{"protocol": "http", "port": 8123, "secure": true}), wantErr: "usually 8443"},
		{name: "plain http on the https port", config: base(pluginsdk.RawConfig{"protocol": "http", "port": 8443, "secure": false}), wantErr: "port 8443 is ClickHouse's HTTPS port, so turn secure on"},
		{name: "native on the http port", config: base(pluginsdk.RawConfig{"port": 8443, "secure": true}), wantErr: "so set protocol to http"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseConfig(tt.config)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestParseConfig_DefaultPortFollowsProtocol(t *testing.T) {
	tests := []struct {
		protocol string
		secure   bool
		want     int
	}{
		// Native with secure on defaults to its TLS port 9440, by the user's secure-by-default decision; it used to stay on 9000.
		{"", false, 9000},
		{"", true, 9440},
		{"native", true, 9440},
		{"http", false, 8123},
		{"http", true, 8443},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s secure=%t", tt.protocol, tt.secure), func(t *testing.T) {
			raw := pluginsdk.RawConfig{"host": "localhost", "user": "marmot", "secure": tt.secure}
			if tt.protocol != "" {
				raw["protocol"] = tt.protocol
			}
			c, err := parseConfig(raw)
			require.NoError(t, err)
			assert.Equal(t, tt.want, c.Port)
			if tt.protocol == "" {
				assert.Equal(t, "native", c.Protocol)
			}
		})
	}
}

func TestConfigSpec_MarksTheCertificateFiles(t *testing.T) {
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		fields[f.Name] = f
	}
	for _, name := range []string{"ca_file", "cert_file", "key_file", "server_name"} {
		f, ok := fields[name]
		require.Truef(t, ok, "%s is in the config spec", name)
		assert.Equal(t, "Authentication", f.Group, name)
		require.NotNil(t, f.ShowWhen, name)
		assert.Equal(t, "secure", f.ShowWhen.Field, name)
	}
	require.Contains(t, fields, "protocol")
	assert.Empty(t, fields["protocol"].Group, "protocol is a connection essential")
	assert.Equal(t, pluginsdk.FieldTypeSelect, fields["protocol"].Type)
	assert.False(t, fields["password"].Required, "password is optional so a client certificate can sign in alone")
}

func TestTLSConfig_ReportsUnreadableFilesPlainly(t *testing.T) {
	pki := newTestPKI(t, "marmot")

	_, err := tlsConfig(&Config{Secure: true, CAFile: pki.Dir + "/missing.crt"})
	require.ErrorContains(t, err, "reading ca_file")

	_, err = tlsConfig(&Config{Secure: true, CAFile: pki.ClientKeyFile})
	require.ErrorContains(t, err, "holds no PEM certificate")

	_, err = tlsConfig(&Config{Secure: true, CertFile: pki.ClientCertFile, KeyFile: pki.ServerKeyFile})
	require.ErrorContains(t, err, "loading the client certificate from cert_file and key_file")

	cfg, err := tlsConfig(&Config{Secure: false, CertFile: pki.ClientCertFile, KeyFile: pki.ClientKeyFile})
	require.NoError(t, err)
	assert.Nil(t, cfg, "secure off means no TLS")
}

// A certificate renewed on disk is presented on the next connection, without building the TLS config again, which is what lets cert-manager renewals work without a restart.
func TestTLSConfig_PresentsARenewedClientCertificateOnTheNextConnection(t *testing.T) {
	pki := newTestPKI(t, "marmot-before")

	pool := x509.NewCertPool()
	pool.AddCert(pki.ca)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.TLS.PeerCertificates[0].Subject.CommonName))
	}))
	serverCert, err := tls.LoadX509KeyPair(pki.ServerCertFile, pki.ServerKeyFile)
	require.NoError(t, err)
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		MinVersion:   tls.VersionTLS12,
	}
	server.StartTLS()
	defer server.Close()

	cfg, err := tlsConfig(&Config{Secure: true, CAFile: pki.CAFile, CertFile: pki.ClientCertFile, KeyFile: pki.ClientKeyFile, ServerName: "localhost"})
	require.NoError(t, err)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}

	commonName := func() string {
		resp, err := client.Get(server.URL)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(body)
	}

	assert.Equal(t, "marmot-before", commonName())
	pki.IssueClient(t, "marmot-after", pki.ClientCertFile, pki.ClientKeyFile)
	assert.Equal(t, "marmot-after", commonName())
}

func TestFileStamp_ChangesWhenACertificateIsRenewed(t *testing.T) {
	pki := newTestPKI(t, "marmot")
	c := &Config{CAFile: pki.CAFile, CertFile: pki.ClientCertFile, KeyFile: pki.ClientKeyFile}

	before := fileStamp(c)
	assert.NotEmpty(t, before)
	pki.IssueClient(t, "marmot-renewed-with-a-longer-name", pki.ClientCertFile, pki.ClientKeyFile)
	assert.NotEqual(t, before, fileStamp(c))
	assert.Empty(t, fileStamp(&Config{}))
}

func TestRefusedSetting(t *testing.T) {
	name, ok := refusedSetting(&clickhouse.Exception{Code: 164, Message: "Cannot modify 'readonly' setting in readonly mode"})
	assert.True(t, ok)
	assert.Equal(t, "readonly", name)

	name, ok = refusedSetting(fmt.Errorf("executing statement: %w", &clickhouse.Exception{Code: 164, Message: "Cannot modify 'max_execution_time' setting in readonly mode"}))
	assert.True(t, ok)
	assert.Equal(t, "max_execution_time", name)

	_, ok = refusedSetting(&clickhouse.Exception{Code: 164, Message: "Cannot execute query in readonly mode"})
	assert.False(t, ok, "a refused write is not a refused setting")

	_, ok = refusedSetting(&clickhouse.Exception{Code: 60, Message: "Cannot modify 'readonly' setting in readonly mode"})
	assert.False(t, ok, "only the READONLY code counts")

	_, ok = refusedSetting(errors.New("connection refused"))
	assert.False(t, ok)

	_, ok = refusedSetting(nil)
	assert.False(t, ok)
}

// clickhouse-go overwrites max_execution_time with a context's remaining time plus five seconds, so apply hides the deadline and sends the limit itself: a ten minute discovery asked a profile capped at 60 for 605 and was refused.
func TestSettingsAllowance_SendsTheTimeLimitItself(t *testing.T) {
	now := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	withDeadline := func(d time.Duration) context.Context {
		ctx, cancel := context.WithDeadline(context.Background(), now.Add(d))
		t.Cleanup(cancel)
		return ctx
	}
	allowed := settingsAllowance{readonly: true, limits: true}

	tests := []struct {
		name  string
		ctx   context.Context
		allow settingsAllowance
		want  clickhouse.Settings
	}{
		{name: "a discovery's ten minutes is capped at the query limit", ctx: withDeadline(10 * time.Minute), allow: allowed,
			want: clickhouse.Settings{"readonly": 1, "max_execution_time": queryExecutionTimeoutSeconds}},
		{name: "a sooner deadline still holds on the server", ctx: withDeadline(20*time.Second + 300*time.Millisecond), allow: allowed,
			want: clickhouse.Settings{"readonly": 1, "max_execution_time": 21}},
		{name: "a deadline almost passed asks for one second", ctx: withDeadline(100 * time.Millisecond), allow: allowed,
			want: clickhouse.Settings{"readonly": 1, "max_execution_time": 1}},
		{name: "no deadline sends the query limit", ctx: context.Background(), allow: allowed,
			want: clickhouse.Settings{"readonly": 1, "max_execution_time": queryExecutionTimeoutSeconds}},
		{name: "a profile that refuses limits gets none", ctx: withDeadline(10 * time.Minute), allow: settingsAllowance{readonly: true},
			want: clickhouse.Settings{"readonly": 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.allow.settings(tt.ctx, true, 0, now))
		})
	}
}

func TestSettingsAllowance_ApplyHidesTheDeadlineButKeepsCancellation(t *testing.T) {
	for _, allow := range []settingsAllowance{{readonly: true, limits: true}, {}} {
		parent, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		ctx := allow.apply(parent, true, 100)
		_, hasDeadline := ctx.Deadline()
		assert.False(t, hasDeadline, "clickhouse-go must not see a deadline to turn into max_execution_time")
		cancel()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("cancelling the parent must still stop the query")
		}
	}
}
