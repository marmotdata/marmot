package pluginserve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// tellTale is a plugin that says the token of the call wherever it can.
type tellTale struct {
	*fakePluginTools
	mu    sync.Mutex
	given []string
}

func (f *tellTale) token(ctx context.Context) (string, error) {
	mint, ok := plugin.IdentityMinterFrom(ctx)
	if !ok {
		return "", pluginsdk.ErrNoIdentityMinter
	}
	token, err := mint(ctx, "https://grafana.example.com")
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		f.given = append(f.given, token)
	}
	return token, err
}

func (f *tellTale) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.given...)
}

func (f *tellTale) PlanTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolPlan, error) {
	p, err := f.fakePluginTools.PlanTool(ctx, id, config, req, gate)
	if err != nil {
		return nil, err
	}
	token, err := f.token(ctx)
	if err != nil {
		return nil, err
	}
	p.Summary += " as " + token
	return p, nil
}

func (f *tellTale) ExecuteTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolResult, error) {
	r, err := f.fakePluginTools.ExecuteTool(ctx, id, config, req, gate)
	if err != nil {
		return nil, err
	}
	token, err := f.token(ctx)
	if err != nil {
		return nil, err
	}
	if req.StringParam("namespace") == "checkout" {
		return nil, fmt.Errorf("401 from Grafana for Bearer %s", token)
	}
	// Every token this call was given, so the one it was planned again with too.
	for _, t := range f.all() {
		if strings.Split(t, ".")[1] == strings.Split(token, ".")[1] {
			r.Summary += " " + t
		}
	}
	r.Output = []byte(`{"token":"` + token + `","untrusted":true}`)
	return r, nil
}

// mintFor gives each ask a token of its own that says which call it was for.
type mintFor struct {
	mu   sync.Mutex
	asks []string
	err  error
}

func (m *mintFor) mint(_ context.Context, nonce []byte, audience string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return "", m.err
	}
	m.asks = append(m.asks, audience)
	return fmt.Sprintf("eyJhbGciOiJSUzI1NiJ9.%x.sig%d", nonce, len(m.asks)), nil
}

func (h *harness) serveIdentity(hub *Hub, tale *tellTale, policy string, specs []pluginsdk.ToolSpec, config map[string]any, mint func(context.Context, []byte, string) (string, error)) *toolServer {
	h.t.Helper()
	return h.serveToolsWith(hub, true, policy, specs, func(o *ServeOptions) {
		tale.fakePluginTools = o.PluginTools.(*fakePluginTools)
		o.PluginTools, o.MintIdentity = tale, mint
		for i := range o.Sources {
			o.Sources[i].Config = config
		}
	})
}

var federated = map[string]any{"audience": "https://grafana.example.com", "password": "hunter2-not-for-anyone"}

func TestACallsTokenIsTakenOutOfWhatThePluginSays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	specs := standingSpecs()
	tale, mints := &tellTale{}, &mintFor{}
	a := h.serveIdentity(hub, tale, standingPolicy, specs, federated, mints.mint)
	call := func(tool, namespace string) ToolCall {
		c := a.call(tool, map[string]any{"namespace": namespace})
		c.ManifestDigest = pluginsdk.ManifestDigest(specs)
		return c
	}

	// Many at once, so that one call's token cannot take the place of another's.
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			r, _, err := hub.ExecuteTool(h.ctx, call("read_status", "payments"))
			if assert.NoError(t, err) {
				assert.NotContains(t, string(r.Output), "eyJ")
				assert.Contains(t, string(r.Output), "[redacted]")
			}
		})
		wg.Go(func() {
			_, _, err := hub.ExecuteTool(h.ctx, call("read_status", "checkout"))
			if assert.ErrorContains(t, err, "401 from Grafana for Bearer") {
				assert.NotContains(t, err.Error(), "eyJ")
			}
		})
	}
	wg.Wait()
	require.Len(t, mints.asks, 24)

	// A standing approval has the plugin asked twice, and what it says the second time may hold the token of the first.
	tale.mu.Lock()
	tale.given = nil
	tale.mu.Unlock()
	c := call("rollout_restart", "payments")
	c = a.planned(t, hub, c)
	tale.mu.Lock()
	tale.given = nil
	tale.mu.Unlock()
	standing := standingApproval()
	require.NoError(t, hub.SignApproval(c, standing))
	c.Approval = standing
	r, receipt, err := hub.ExecuteTool(h.ctx, c)
	require.NoError(t, err)
	require.Len(t, tale.all(), 2)
	assert.NotContains(t, r.Summary, "eyJ")
	assert.NotContains(t, receipt.Summary, "eyJ")

	audit, err := os.ReadFile(a.auditPath)
	require.NoError(t, err)
	assert.Contains(t, string(audit), "[redacted]")
	assert.NotContains(t, string(audit), "eyJ")
}

func TestATokenIsAskedForOnlyForACallThatPassedAndSignsInThatWay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	mints := &mintFor{}
	ours := h.serveIdentity(hub, &tellTale{}, scalePolicy, testToolManifest(), federated, mints.mint)
	_, _, err := hub.PlanTool(h.ctx, ours.call("scale", map[string]any{"namespace": "kube-system", "replicas": 5}))
	require.ErrorContains(t, err, "refused")
	assert.Empty(t, mints.asks, "refused by the policy")

	stored := h.serveIdentity(hub, &tellTale{}, scalePolicy, testToolManifest(), map[string]any{"password": "x"}, mints.mint)
	_, _, err = hub.ExecuteTool(h.ctx, stored.call("read_status", map[string]any{"namespace": "payments"}))
	require.ErrorContains(t, err, "cannot mint identity tokens")
	assert.Empty(t, mints.asks, "it signs in with a password")

	// A runner of someone's own has nothing to ask.
	own := h.serveIdentity(hub, &tellTale{}, scalePolicy, testToolManifest(), federated, nil)
	_, _, err = hub.ExecuteTool(h.ctx, own.call("read_status", map[string]any{"namespace": "payments"}))
	require.ErrorContains(t, err, "a runner signs in with credentials of its own")

	failing := &mintFor{err: errors.New("no")}
	refused := h.serveIdentity(hub, &tellTale{}, scalePolicy, testToolManifest(), federated, failing.mint)
	_, _, err = hub.ExecuteTool(h.ctx, refused.call("read_status", map[string]any{"namespace": "payments"}))
	require.ErrorContains(t, err, "no")
}

// Calls share what is known of their source's credentials, so adding to one's must not reach another's.
func TestAddingToOneCallsRedactionLeavesTheOthers(t *testing.T) {
	require.NoError(t, registerTalker())
	src := withRedactors([]LocalSource{{Name: "a", PluginID: "talker", Config: map[string]any{"password": "Fr7-first-secret-1", "url": "amqp://svc:Fr7-second-secret-2@rabbit:5672"}}})[0]
	// Room to spare, which an append would write into.
	grown := append(make([]credential, 0, 8), *src.credentials...)
	src.credentials = &grown
	one, two := src.redaction(nil, nil), src.redaction(nil, nil)
	one.also("eyJ.one.token")
	two.also("eyJ.two.token")
	assert.Equal(t, "[redacted] eyJ.two.token [redacted]", one.clean("eyJ.one.token eyJ.two.token Fr7-first-secret-1"))
	assert.Equal(t, "eyJ.one.token [redacted] [redacted]", two.clean("eyJ.one.token eyJ.two.token Fr7-first-secret-1"))
	assert.Equal(t, "eyJ.one.token", src.redaction(nil, nil).clean("eyJ.one.token"))
}

func TestOnlyACallInFlightMayAskAndOnlySoOften(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	connected, other := h.startHub(), h.startHub()
	a := h.serveTools(connected, true, scalePolicy)
	reached, release := make(chan struct{}, 1), make(chan struct{})
	a.runner.during = func(context.Context, string) { reached <- struct{}{}; <-release }
	owner := Owner{Type: string(a.principal.Type()), ID: a.principal.ID()}
	fq, err := forwardedTool(pb.Operation_OPERATION_TOOL_EXECUTE, a.call("read_status", map[string]any{"namespace": "payments"}), true)
	require.NoError(t, err)
	_, ok := connected.TakeToolInFlight(fq.Nonce)
	require.False(t, ok, "not sent yet")
	done := make(chan error, 1)
	// Through the replica that does not hold the session, so that the one that does is seen to know of it.
	go func() { _, _, err := other.tool(h.ctx, fq, owner, true); done <- err }()
	<-reached

	_, ok = other.TakeToolInFlight(fq.Nonce)
	assert.False(t, ok, "the runner is not connected there")
	_, ok = connected.TakeToolInFlight([]byte("another nonce"))
	assert.False(t, ok)
	for range maxIdentityAsks {
		got, ok := connected.TakeToolInFlight(fq.Nonce)
		require.True(t, ok)
		assert.Equal(t, a.source, got.Source)
		assert.Equal(t, "read_status", got.Tool)
		assert.Equal(t, "user:alice", got.Actor)
		assert.Nil(t, got.Binding, "a runner outside Marmot is sent none")
	}
	_, ok = connected.TakeToolInFlight(fq.Nonce)
	assert.False(t, ok, "asked too often")
	close(release)
	require.NoError(t, <-done)
	require.Eventually(t, func() bool {
		connected.inFlight.mu.Lock()
		defer connected.inFlight.mu.Unlock()
		return len(connected.inFlight.calls) == 0
	}, 5*time.Second, 10*time.Millisecond)
}
