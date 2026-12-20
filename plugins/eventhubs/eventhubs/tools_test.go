package eventhubs

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func hubReq(ns, hub string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: toolHubRuntime, Origin: "task_run:42", Params: map[string]any{"namespace": ns, "event_hub": hub}}
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	for _, s := range ToolSpecs() {
		assert.True(t, s.ReadOnly(), s.Name)
	}
}

func TestHubRuntimeCountsRetainedEvents(t *testing.T) {
	r := newFakeReader()
	res, err := readerSource(r, nil).ExecuteTool(context.Background(), pluginsdk.RawConfig{"connection_string": emulatorCS, "namespace": "emulatorNs1", "event_hubs": []any{"orders"}}, hubReq("emulatorns1", "orders"))
	require.NoError(t, err)
	assert.Equal(t, kindEventHub, res.TargetKind)
	assert.Equal(t, "Event hub orders holds 10 events over 2 partitions", res.Summary)
	assert.False(t, res.Untrusted)
	var out struct {
		Retained   int64 `json:"retained_events"`
		Partitions []struct {
			ID       string `json:"partition_id"`
			Retained int64  `json:"retained_events"`
			Empty    bool   `json:"is_empty"`
			Offset   int64  `json:"last_enqueued_offset"`
		} `json:"partitions"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, int64(10), out.Retained)
	require.Len(t, out.Partitions, 2)
	assert.Equal(t, int64(10), out.Partitions[0].Retained)
	assert.Equal(t, int64(4096), out.Partitions[0].Offset)
	assert.True(t, out.Partitions[1].Empty)
	assert.Zero(t, out.Partitions[1].Retained)
	assert.True(t, r.closed)
}

func TestHubRuntimeStaysInScope(t *testing.T) {
	s := readerSource(newFakeReader(), nil)
	_, err := s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"connection_string": emulatorCS, "namespace": "emulatorNs1", "event_hubs": []any{"orders"}}, hubReq("otherns1", "orders"))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	var got string
	s = readerSource(newFakeReader(), &got)
	_, err = s.ExecuteTool(context.Background(), secretConfig(map[string]any{"namespaces": []any{"sales-eh"}}), hubReq("other-eh", "orders"))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = s.ExecuteTool(context.Background(), secretConfig(map[string]any{"namespaces": []any{"sales-eh"}}), hubReq("Sales-EH", "orders"))
	require.NoError(t, err)
	assert.Equal(t, "Sales-EH", got)

	_, err = s.ExecuteTool(context.Background(), secretConfig(nil), hubReq("Sales-EH", "missing"))
	require.ErrorContains(t, err, "missing")
	_, err = s.PlanTool(context.Background(), secretConfig(nil), hubReq("Sales-EH", "orders"))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = s.ExecuteTool(context.Background(), secretConfig(nil), pluginsdk.ToolRequest{Tool: "peek_events"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

// The client hands the Event Hubs SDK tokens for the data plane only.
func TestClientIsADataPlaneCredential(t *testing.T) {
	f := newFake(t)
	cfg, err := parseConfig(secretConfig(nil))
	require.NoError(t, err)
	c, err := newClient(context.Background(), cfg, f.source(), "ua")
	require.NoError(t, err)
	tok, err := c.GetToken(context.Background(), policyScopes(dataPlaneScope))
	require.NoError(t, err)
	assert.Equal(t, testDPTok, tok.Token)
	_, err = c.GetToken(context.Background(), policyScopes("https://storage.azure.com/.default"))
	require.Error(t, err)
}
