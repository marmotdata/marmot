package zendesk

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// connectProxy is an HTTPS proxy that tunnels <subdomain>.zendesk.com:443 to the fake's server for that subdomain, so the compiled plugin reaches the fake under Zendesk's own host names. Any other host is refused.
func (f *fakeZendesk) connectProxy(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		sub := strings.TrimSuffix(host, zendeskDomain)
		target, ok := f.servers[sub]
		if r.Method != http.MethodConnect || !ok || sub == host {
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		u, _ := url.Parse(target.URL)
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

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fake account and runs a read tool and a planned write. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	f.ticket(nil)
	f.override(route{Method: http.MethodPut, Path: "/api/v2/tickets/35436", Body: ticketBody(map[string]any{"group_id": 42})})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/search", Body: map[string]any{"results": []map[string]any{{"id": 31, "title": "Reset your password", "section_id": 22, "user_segment_id": nil}}}})

	env := []string{"SSL_CERT_FILE=" + f.certFile(t), "HTTPS_PROXY=" + f.connectProxy(t), "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: env})
	ctx := context.Background()

	found, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, found.Assets, 20)
	assert.Len(t, found.Lineage, 10)
	assert.Len(t, found.Documentation, 2)

	config := toolConfig(f, nil)
	read, err := bin.ExecuteTool(ctx, config, request(toolSearchArticles, map[string]any{"query": "password"}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.Contains(t, string(read.Output), `"title":"Reset your password"`)

	req := request(toolUpdateTicket, map[string]any{"ticket_id": "35436", "group_id": "42"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, "41", done.Undo.Params["group_id"])
	assert.Len(t, f.calls(http.MethodPut, "/api/v2/tickets/35436"), 1)
}
