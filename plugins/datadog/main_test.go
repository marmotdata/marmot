package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestOverTheWire runs the built binary as Marmot does, so the tool and trigger manifests survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "datadog", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 8)
	assert.Len(t, meta.Triggers, 1)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"api_key": "0123456789abcdef0123456789abcdef", "application_key": "0123456789abcdef0123456789abcdef01234567", "site": "datadoghq.eu"})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"api_key": "0123456789abcdef0123456789abcdef", "application_key": "0123456789abcdef0123456789abcdef01234567", "site": "mars.example.com"})
	assert.Error(t, err)

	// Tool refusals cross the wire with the code that says what to do, before any call to Datadog.
	config := pluginsdk.RawConfig{"api_key": "0123456789abcdef0123456789abcdef", "application_key": "0123456789abcdef0123456789abcdef01234567"}
	req := pluginsdk.ToolRequest{Tool: "schedule_service_downtime", Params: map[string]any{"service": "checkout-api", "minutes": 60, "reason": "Failover"}, Identity: "user:ada@example.com", Origin: "task_run:run-1"}
	_, err = bin.PlanTool(ctx, config, req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "no services allows no changes: %v", err)
	req.Params["reason"] = "ping @oncall"
	_, err = bin.PlanTool(ctx, config, req)
	assert.Error(t, err, "a reason that would notify people is refused by the manifest")
}
