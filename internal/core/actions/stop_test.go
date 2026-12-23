package actions

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/pluginserve"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// slowHub is a runner whose plugin works until it is called off.
type slowHub struct {
	*fakeHub
	during func()
	took   time.Duration
}

func (f *slowHub) ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	f.mu.Lock()
	f.executes = append(f.executes, call)
	f.mu.Unlock()
	f.during()
	start := time.Now()
	select {
	case <-ctx.Done():
		f.took = time.Since(start)
		return nil, nil, status.FromContextError(ctx.Err()).Err()
	case <-time.After(20 * time.Second):
		return nil, nil, status.Error(codes.Internal, "nobody called it off")
	}
}

func TestStoppingCallsOffAChangeItsRunnerHas(t *testing.T) {
	for name, letGoOn := range map[string]bool{"stopped": false, "stopped and let go on at once": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := h.propose(h.request("bob", "scale"))
			slow := &slowHub{fakeHub: h.hub, during: func() {
				_, err := h.Pause(t.Context(), h.principal("admin"), "incident")
				assert.NoError(t, err)
				if letGoOn {
					_, err = h.Resume(t.Context(), h.person("admin"), "over")
					assert.NoError(t, err)
				}
			}}
			h.deps.Hub = slow
			got, err := h.approve("alice", p.ID)
			require.NoError(t, err)
			assert.Less(t, slow.took, 10*time.Second)
			assert.Equal(t, []string{StatusFailed, CodeOutcomeUnknown}, []string{got.Status, got.ErrorCode})
			assert.Contains(t, got.Error, "Everything was stopped while it was running")
			assert.Len(t, h.hub.executes, 1, "it is never sent again")
			h.logVerifies()
		})
	}
}
