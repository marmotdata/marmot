package pluginserve

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// flakyOwners makes a hub's lookup of a source's owner fail while the switch is on, as a database that is away does.
func (h *harness) flakyOwners(hub *Hub) *atomic.Bool {
	var away atomic.Bool
	hub.owners = func(ctx context.Context, source string) (Owner, error) {
		if away.Load() {
			return Owner{}, errors.New("the database is away")
		}
		return h.owners(ctx, source)
	}
	return &away
}

func (a *toolServer) approvedScale(t *testing.T, hub *Hub) ToolCall {
	t.Helper()
	call := a.call("scale", map[string]any{"namespace": "payments", "replicas": 5})
	call.Request.Precondition = "0"
	call.Approval = approve(t, hub, call, 5*time.Minute, alice)
	return call
}

func TestAToolThatNeverLeftMarmotSaysSo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	connected, other := h.startHub(), h.startHub()
	here, there := h.flakyOwners(connected), h.flakyOwners(other)
	a := h.serveTools(connected, true, scalePolicy)

	for name, tc := range map[string]struct {
		hub  *Hub
		away *atomic.Bool
	}{
		"on the replica with the runner":    {connected, here},
		"on the replica that was asked":     {other, there},
		"on the replica it is forwarded to": {other, here},
	} {
		t.Run(name, func(t *testing.T) {
			tc.away.Store(true)
			defer tc.away.Store(false)
			_, receipt, err := tc.hub.ExecuteTool(h.ctx, a.approvedScale(t, tc.hub))
			assert.True(t, IsNotSent(err), "%v", err)
			assert.Nil(t, receipt)
		})
	}
	_, executes := a.runner.calls()
	assert.Zero(t, executes)
	_, _, err := other.ExecuteTool(h.ctx, a.approvedScale(t, other))
	require.NoError(t, err, "control: it runs once the database is back")
}

func TestAReplicaThatIsGoneWasSentNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	connected, other := h.startHub(), h.startHub()
	connected.cfg.ReplicaAddress = "127.0.0.1:1"
	a := h.serveTools(connected, true, scalePolicy)
	_, _, err := other.ExecuteTool(h.ctx, a.approvedScale(t, other))
	assert.True(t, IsNotSent(err), "%v", err)
}

// hangingTools takes a tool and never answers.
type hangingTools struct {
	*fakePluginTools
	entered chan struct{}
}

func (f hangingTools) ExecuteTool(ctx context.Context, _ string, _ map[string]any, _ pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolResult, error) {
	if err := gate(f.specs); err != nil {
		return nil, err
	}
	close(f.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAConnectionLostOnTheWayIsNotCalledUnsent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	tools := hangingTools{newFakePluginTools(), make(chan struct{})}
	a := h.serveToolsWith(hub, true, scalePolicy, testToolManifest(), func(o *ServeOptions) { o.PluginTools = tools })
	call := a.approvedScale(t, hub)
	failed := make(chan error, 1)
	go func() {
		_, _, err := hub.ExecuteTool(h.ctx, call)
		failed <- err
	}()
	<-tools.entered
	hub.Stop()
	err := <-failed
	require.Error(t, err)
	assert.False(t, IsNotSent(err), "%v", err)
	assert.NotContains(t, []codes.Code{codes.PermissionDenied, codes.InvalidArgument, codes.NotFound}, status.Code(err), "%v", err)
	assert.NotContains(t, err.Error(), ErrNotConnected.Error())
}
