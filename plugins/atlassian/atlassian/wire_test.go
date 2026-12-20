package atlassian

import (
	"context"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, runs a read tool and a planned write against the fake site, with the SDK's own checks in between. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newToolFake(t)
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()
	config := f.config(nil)

	read, err := bin.ExecuteTool(ctx, config, request(toolGetIssue, map[string]any{"issue_key": "ENG-1"}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.Contains(t, string(read.Output), `"summary":"Orders table is late"`)

	req := request(toolAddLabel, map[string]any{"issue_key": "ENG-1", "label": "wire"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolRemoveLabel, done.Undo.Tool)
	assert.Contains(t, f.issues["ENG-1"].Labels, "wire")

	// A request without a task run origin never reaches the plugin's code.
	req = request(toolAddLabel, map[string]any{"issue_key": "ENG-1", "label": "other"})
	req.Origin = "user:ada"
	_, err = bin.PlanTool(ctx, config, req)
	assert.Error(t, err)
}
