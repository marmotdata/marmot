package dataform

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// googleHosts are every host the plugin calls: the token endpoint in the key, Dataform and Data Lineage.
var googleHosts = []string{"oauth2.googleapis.com", "dataform.googleapis.com", "datalineage.googleapis.com"}

// mitmProxy is an HTTPS proxy that answers CONNECT for Google's hosts itself, with a certificate from a test CA, and serves the fake behind it. The plugin has no endpoint setting, so this is how the compiled binary reaches the fake.
type mitmProxy struct {
	addr   string
	caFile string
}

func newMITMProxy(t *testing.T, f *fake) *mitmProxy {
	t.Helper()
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dataform test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	ca, err := x509.ParseCertificate(caDER)
	require.NoError(t, err)
	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "googleapis.com"}, DNSNames: googleHosts,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, &leafKey.PublicKey, caKey)
	require.NoError(t, err)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600))
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}, MinVersion: tls.VersionTLS12}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"` + testToken + `","expires_in":3599,"token_type":"Bearer"}`))
			return
		}
		f.serve(w, r)
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				host, _, _ := net.SplitHostPort(req.Host)
				if !strings.HasSuffix(host, ".googleapis.com") {
					_, _ = conn.Write([]byte("HTTP/1.1 403 Forbidden\r\n\r\n"))
					return
				}
				_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
				tlsConn := tls.Server(conn, tlsConfig)
				srv := &http.Server{Handler: inner, ReadHeaderTimeout: 10 * time.Second}
				_ = srv.Serve(&oneConnListener{conn: tlsConn, done: make(chan struct{})})
			}(conn)
		}
	}()
	return &mitmProxy{addr: ln.Addr().String(), caFile: caFile}
}

// oneConnListener serves a single connection and then blocks until it closes.
type oneConnListener struct {
	conn net.Conn
	done chan struct{}
	used bool
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	if !l.used {
		l.used = true
		return &closeNotifyConn{Conn: l.conn, done: l.done}, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotifyConn struct {
	net.Conn
	done chan struct{}
	once bool
}

func (c *closeNotifyConn) Close() error {
	if !c.once {
		c.once = true
		close(c.done)
	}
	return c.Conn.Close()
}

func serviceAccountKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	raw, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": testProject, "private_key_id": "test",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "marmot@acme-analytics.iam.gserviceaccount.com", "client_id": "1",
		"token_uri": "https://oauth2.googleapis.com/token",
	})
	return string(raw)
}

// The compiled plugin, over the gRPC protocol Marmot speaks, signs in with a service account key, discovers the fixture repository and runs a read tool and a write tool. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	withWorkflowGets(f)
	withInvocations(f, invocation("old", "nightly", "SUCCEEDED", "2026-12-18T02:00:00Z", "2026-12-18T02:04:00Z"))
	f.set("POST /v1/"+testRepo+"/workflowInvocations", invocation("new", "nightly", "RUNNING", "2026-12-19T10:00:00Z", ""))
	px := newMITMProxy(t, f)

	env := []string{"HTTPS_PROXY=http://" + px.addr, "SSL_CERT_FILE=" + px.caFile, "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: env})
	ctx := context.Background()
	config := baseConfig(map[string]any{
		"credentials": map[string]any{"credentials_json": serviceAccountKey(t)},
		"tools":       map[string]any{"workflow_configs": []string{"analytics/nightly"}},
	})

	result, err := bin.Discover(ctx, config)
	require.NoError(t, err)
	assert.Len(t, result.Assets, 10)
	assert.Len(t, result.Lineage, 17)

	read, err := bin.ExecuteTool(ctx, config, pluginsdk.ToolRequest{Tool: toolListInvocations, Origin: origin, Identity: "user:ada@example.com", Params: map[string]any{"repository": "analytics", "workflow_config": "nightly"}})
	require.NoError(t, err)
	assert.Contains(t, string(read.Output), `"invocation":"old"`)

	req := pluginsdk.ToolRequest{Tool: toolRunWorkflow, Origin: origin, Identity: "user:ada@example.com", Params: map[string]any{"repository": "analytics", "workflow_config": "nightly"}}
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	assert.Contains(t, done.Summary, "new")
	assert.Equal(t, 1, f.count("POST /v1/"+testRepo+"/workflowInvocations"))
}
