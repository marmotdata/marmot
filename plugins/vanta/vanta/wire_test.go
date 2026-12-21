package vanta

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// connectProxy is an HTTPS proxy that tunnels api.vanta.com:443 to the fake, so the compiled plugin reaches the fake under Vanta's own host name. Any other host is refused.
func (f *fakeVanta) connectProxy(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		if r.Method != http.MethodConnect || host != "api.vanta.com" {
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		u, _ := url.Parse(f.srv.URL)
		upstream, err := net.Dial("tcp", u.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, _ := w.(http.Hijacker)
		w.WriteHeader(http.StatusOK)
		conn, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		go func() { _, _ = io.Copy(upstream, conn); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(conn, upstream); _ = conn.Close() }()
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The compiled plugin, over the gRPC protocol Marmot speaks, signs in at api.vanta.com and discovers the fake program.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	env := []string{"SSL_CERT_FILE=" + f.certFile(t), "HTTPS_PROXY=" + f.connectProxy(t), "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: env})

	found, err := bin.Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Len(t, found.Assets, 10)
	assert.Len(t, found.Lineage, 7)
	assert.Len(t, found.Documentation, 3)
	assert.Len(t, found.Statistics, 7)
	assert.Len(t, f.calls(http.MethodPost, "/oauth/token"), 1)
}
