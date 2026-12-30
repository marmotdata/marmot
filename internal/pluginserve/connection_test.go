package pluginserve

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// connectedTale is a plugin that keeps the settings of each call and says their token.
type connectedTale struct {
	*fakePluginTools
	mu    sync.Mutex
	calls []map[string]any
}

func (f *connectedTale) ExecuteTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolResult, error) {
	r, err := f.fakePluginTools.ExecuteTool(ctx, id, config, req, gate)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, maps.Clone(config))
	f.mu.Unlock()
	if req.StringParam("namespace") == "checkout" {
		return nil, fmt.Errorf("401 from GitHub for Bearer %v", config["token"])
	}
	r.Summary += fmt.Sprint(" as ", config["token"])
	r.Output = fmt.Appendf(nil, `{"token":"%v","untrusted":true}`, config["token"])
	return r, nil
}

// connections gives each ask a token of its own.
type connections struct {
	mu   sync.Mutex
	asks int
	err  error
}

func (c *connections) mint(context.Context, []byte) (*ConnectionToken, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks++
	if c.err != nil {
		return nil, c.err
	}
	return &ConnectionToken{Value: fmt.Sprintf("ghs_4242_eyJ.call%d.sig", c.asks), AppSlug: "marmot-acme"}, nil
}

func (h *harness) serveConnected(hub *Hub, tale *connectedTale, config map[string]any, mint MintConnectionFunc) *toolServer {
	h.t.Helper()
	return h.serveToolsWith(hub, true, scalePolicy, testToolManifest(), func(o *ServeOptions) {
		tale.fakePluginTools = o.PluginTools.(*fakePluginTools)
		o.PluginTools, o.MintConnection = tale, mint
		for i := range o.Sources {
			o.Sources[i].PluginID, o.Sources[i].Config = "github", config
		}
	})
}

// connected is what the child is told of a connection, which is no grant.
func connected() map[string]any { return map[string]any{"owner": "acme", "connection": "a-hash-of-it"} }

func TestAConnectedCallSignsInWithATokenOfItsOwnThatShowsNowhere(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	tale, minted, config := &connectedTale{}, &connections{}, connected()
	a := h.serveConnected(hub, tale, config, minted.mint)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			r, receipt, err := hub.ExecuteTool(h.ctx, a.call("read_status", map[string]any{"namespace": "payments"}))
			if assert.NoError(t, err) {
				assert.JSONEq(t, `{"token":"[redacted]","untrusted":true}`, string(r.Output))
				assert.NotContains(t, r.Summary+receipt.Summary, "ghs_")
			}
		})
		wg.Go(func() {
			_, _, err := hub.ExecuteTool(h.ctx, a.call("read_status", map[string]any{"namespace": "checkout"}))
			assert.ErrorContains(t, err, "401 from GitHub for Bearer [redacted]")
		})
	}
	wg.Wait()
	assert.Equal(t, 12, minted.asks)
	seen := map[any]bool{}
	for _, c := range tale.calls {
		seen[c["token"]] = true
		assert.Equal(t, "marmot-acme", c["app_slug"])
		assert.NotContains(t, c, "connection", "the plugin refuses to run with one")
	}
	assert.Len(t, seen, 12)
	assert.Equal(t, connected(), config, "what the process holds stays as it was")
	audit, err := os.ReadFile(a.auditPath)
	require.NoError(t, err)
	assert.NotContains(t, string(audit), "ghs_")
}

func TestAConnectionsTokenIsAskedForOnlyForACallThatPassed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	read := map[string]any{"namespace": "payments"}

	minted := &connections{}
	a := h.serveConnected(hub, &connectedTale{}, connected(), minted.mint)
	_, _, err := hub.PlanTool(h.ctx, a.call("scale", map[string]any{"namespace": "kube-system", "replicas": 5}))
	require.ErrorContains(t, err, "refused")
	assert.Zero(t, minted.asks, "refused by the policy")
	_, _, err = hub.PlanTool(h.ctx, a.call("scale", map[string]any{"namespace": "payments", "replicas": 5}))
	require.Error(t, err, "a change")
	assert.Zero(t, minted.asks, "a change is given none")

	tale := &connectedTale{}
	own := h.serveConnected(hub, tale, map[string]any{"owner": "acme", "token": "ghp_the-persons-own-token"}, minted.mint)
	_, _, err = hub.ExecuteTool(h.ctx, own.call("read_status", read))
	require.NoError(t, err)
	assert.Zero(t, minted.asks, "it has a token of its own")

	failing, tale := &connections{err: errors.New("the App may not read Checks")}, &connectedTale{}
	refused := h.serveConnected(hub, tale, connected(), failing.mint)
	_, _, err = hub.ExecuteTool(h.ctx, refused.call("read_status", read))
	require.ErrorContains(t, err, "the App may not read Checks")
	assert.Empty(t, tale.calls, "the plugin is not called without one")

	// A runner of someone's own has nothing to ask.
	tale = &connectedTale{}
	outside := h.serveConnected(hub, tale, connected(), nil)
	_, _, err = hub.ExecuteTool(h.ctx, outside.call("read_status", read))
	require.Error(t, err)
	assert.Empty(t, tale.calls)
}

func TestTheServerKnowsTheRepositoryOfACallInFlight(t *testing.T) {
	for params, want := range map[string]string{`{"repo":"a","path":"x"}`: "a", `{"number":3}`: "", `{"repo":7}`: "", ``: ""} {
		h := &Hub{}
		done := h.inFlight.add(&pb.ForwardedQuery{Nonce: []byte("n"), Source: "gh", Tool: "read_file", ParamsJson: []byte(params)})
		got, ok := h.TakeToolInFlight([]byte("n"))
		require.True(t, ok)
		assert.Equal(t, want, got.Repo, params)
		done()
	}
}
