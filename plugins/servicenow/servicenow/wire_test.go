package servicenow

import (
	"context"
	"net/http"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fake instance and runs a read tool and a planned write. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	f.serverPages()
	f.incident(nil)
	f.override(route{Method: http.MethodPatch, Path: table("incident/" + idIncident), Query: "*", Body: map[string]any{"result": incidentRow(map[string]string{"assignment_group": idGroupPay})}})

	env := []string{"SSL_CERT_FILE=" + f.certFile(t), "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: env})
	ctx := context.Background()

	found, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, found.Assets, 8)
	assert.Len(t, found.Lineage, 7)

	config := toolConfig(f)
	f.override(route{Method: http.MethodGet, Path: table("sys_journal_field"), Query: "*", Body: result()})
	read, err := bin.ExecuteTool(ctx, config, request(toolGetIncident, map[string]any{"incident_number": "INC0010023"}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.Contains(t, string(read.Output), `"number":"INC0010023"`)

	req := request(toolAssignIncident, map[string]any{"incident_number": "INC0010023", "assignment_group": idGroupPay})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, idGroupOps, done.Undo.Params["assignment_group"])
	assert.Len(t, f.calls(http.MethodPatch, table("incident/"+idIncident)), 1)
}
