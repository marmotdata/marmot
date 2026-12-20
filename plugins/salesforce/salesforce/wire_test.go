package salesforce

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	wireLogin    = "login.salesforce.com"
	wireInstance = "acme.my.salesforce.com"
)

// salesforceTLS starts a fake under Salesforce's own names: a certificate for the login and instance hosts, and an HTTPS proxy that sends every connection to the fake, as the plugin binary checks hosts against Salesforce's domains. It returns the certificate's file and the proxy's address.
func salesforceTLS(t *testing.T, f *fakeOrg) (certFile, proxyURL string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake Salesforce"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{wireLogin, wireInstance}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	f.server.Close()
	f.server = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	f.server.StartTLS()
	t.Cleanup(f.server.Close)
	f.login, f.instance = "https://"+wireLogin, "https://"+wireInstance

	certFile = filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))

	target := f.server.Listener.Addr().String()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || (r.Host != wireLogin+":443" && r.Host != wireInstance+":443") {
			http.Error(w, "not proxied", http.StatusForbidden)
			return
		}
		upstream, err := net.Dial("tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		go func() { _, _ = io.Copy(upstream, conn); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(conn, upstream); _ = conn.Close() }()
	}))
	t.Cleanup(proxy.Close)
	return certFile, proxy.URL
}

// The compiled plugin, over the gRPC protocol Marmot speaks, signs in with the JWT bearer flow at login.salesforce.com, discovers the org at the instance the token response names, runs a query, a read tool and a planned write. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	certFile, proxyURL := salesforceTLS(t, f)
	f.reports()

	env := []string{"SSL_CERT_FILE=" + certFile, "HTTPS_PROXY=" + proxyURL, "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: env})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "salesforce", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsQuery)
	assert.True(t, meta.SupportsDataPreview)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 4)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	config := f.config(pluginsdk.RawConfig{"include_reports": true, "tools": map[string]any{"count_objects": []any{"Case"}, "case_queues": []any{idQueue}}})
	found, err := bin.Discover(ctx, config)
	require.NoError(t, err)
	assert.Len(t, found.Assets, 8)
	assert.Len(t, found.Lineage, 8)
	assert.Equal(t, "https://"+wireInstance+"/lightning/setup/ObjectManager/Account/Details/view", found.Assets[0].ExternalLinks[0].URL)

	f.on(http.MethodGet, apiPrefix+"/query/", "SELECT COUNT() FROM Case WHERE Priority = 'High'", 200, map[string]any{"totalSize": 4, "done": true, "records": []any{}})
	read, err := bin.ExecuteTool(ctx, config, request(toolCountRecords, map[string]any{"object": "Case", "field": "Priority", "operator": "=", "value": "High"}))
	require.NoError(t, err)
	assert.Contains(t, string(read.Output), `"count":4`)

	f.caseRow(idQueue, "New", "2026-12-20T10:00:00.000+0000")
	f.on(http.MethodPatch, apiPrefix+"/sobjects/Case/"+idCase, "", 204, nil)
	req := request(toolSetCaseStatus, map[string]any{"case_number": "00001026", "status": "Escalated"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, "New", done.Undo.Params["status"])
	assert.Len(t, f.calls(http.MethodPatch, apiPrefix+"/sobjects/Case/"+idCase), 1)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"login_url": "https://login.example.com", "client_id": testClientID, "username": testUser, "private_key": testKeyPEM()})
	assert.Error(t, err)
}
