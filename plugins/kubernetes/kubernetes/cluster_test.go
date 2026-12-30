package kubernetes

import (
	"encoding/json"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// TestToolsOnCluster runs the change tools listed in MARMOT_TEST_TOOLS, a JSON list of tool, params and whether it is refused, on the cluster of MARMOT_TEST_TOOLS_KUBECONFIG, with the tools settings of MARMOT_TEST_TOOLS_CONFIG, for .github/chart-tools-policy.sh. A real API server and admission policy see exactly what the plugin sends.
func TestToolsOnCluster(t *testing.T) {
	path := os.Getenv("MARMOT_TEST_TOOLS_KUBECONFIG")
	if path == "" {
		t.Skip("MARMOT_TEST_TOOLS_KUBECONFIG is not set")
	}
	config, err := clientcmd.BuildConfigFromFlags("", path)
	require.NoError(t, err)
	client, err := k8s.NewForConfig(config)
	require.NoError(t, err)
	var tools ToolsConfig
	if c := os.Getenv("MARMOT_TEST_TOOLS_CONFIG"); c != "" {
		require.NoError(t, json.Unmarshal([]byte(c), &tools))
	}
	e, err := NewToolEngine(client, tools)
	require.NoError(t, err)

	var calls []struct {
		Tool    string         `json:"tool"`
		Params  map[string]any `json:"params"`
		Refused bool           `json:"refused"`
	}
	require.NoError(t, json.Unmarshal([]byte(os.Getenv("MARMOT_TEST_TOOLS")), &calls))
	require.NotEmpty(t, calls)
	for _, c := range calls {
		if r, ok := c.Params["replicas"].(float64); ok {
			c.Params["replicas"] = int64(r)
		}
		t.Run(c.Tool, func(t *testing.T) {
			// A controller may write the status between the read and the patch, which the plugin refuses and a person plans again.
			for attempt := 0; ; attempt++ {
				req := pluginsdk.ToolRequest{Tool: c.Tool, Params: c.Params, Identity: "user:alice", Origin: "task_run:1"}
				plan, err := e.Plan(t.Context(), req)
				if err == nil {
					req.Precondition = plan.Precondition
					_, err = e.Execute(t.Context(), req)
				}
				if c.Refused {
					require.ErrorContains(t, err, "The Marmot runner may")
					return
				}
				if err == nil {
					return
				}
				require.NotContains(t, err.Error(), "The Marmot runner may")
				require.Less(t, attempt, 5, err)
			}
		})
	}
}
