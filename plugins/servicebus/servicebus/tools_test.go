package servicebus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var testNow = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

func code(err error) codes.Code {
	return status.Code(err)
}

func req(tool, ns, entity string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Origin: "task_run:7", Params: map[string]any{"namespace": ns, "entity": entity}}
}

func allowARM(entities ...any) pluginsdk.RawConfig {
	return secretConfig(map[string]any{"tools": map[string]any{"entities": entities}})
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestDisableAndEnableThroughResourceManager(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	cfg := allowARM("Sales-SB/orders")

	plan, err := s.PlanTool(ctx, cfg, req(toolDisable, "sales-sb", "orders"))
	require.NoError(t, err)
	assert.Equal(t, "sales-sb/orders", plan.Target)
	assert.Equal(t, kindQueue, plan.TargetKind)
	assert.JSONEq(t, `{"status":"Active"}`, string(plan.Before))
	assert.JSONEq(t, `{"status":"Disabled"}`, string(plan.After))
	assert.NotEmpty(t, plan.Warnings)

	r := req(toolDisable, "sales-sb", "orders")
	r.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, cfg, r)
	require.NoError(t, err)
	assert.Equal(t, toolEnable, res.Undo.Tool)
	assert.Equal(t, "Disabled", f.ordersStatus)

	var put struct {
		Properties map[string]any `json:"properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(f.puts[nsBase+"/queues/orders"]), &put))
	assert.Equal(t, "Disabled", put.Properties["status"])
	assert.Equal(t, "kept", put.Properties["newSetting"], "settings the plugin does not know are sent back unchanged")
	assert.Equal(t, "orders-dlq", put.Properties["forwardDeadLetteredMessagesTo"])
	for _, k := range []string{"messageCount", "countDetails", "sizeInBytes", "createdAt", "updatedAt", "accessedAt"} {
		assert.NotContains(t, put.Properties, k)
	}
	assert.Contains(t, f.agents, "marmot-plugin-servicebus (task_run:7)")

	// The same precondition is now stale, and disabling again is refused.
	_, err = s.ExecuteTool(ctx, cfg, r)
	assert.Equal(t, codes.FailedPrecondition, code(err))

	plan, err = s.PlanTool(ctx, cfg, *res.Undo)
	require.NoError(t, err)
	u := *res.Undo
	u.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, cfg, u)
	require.NoError(t, err)
	assert.Equal(t, "Active", f.ordersStatus)
}

func TestStalePlanIsRefused(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := allowARM("Sales-SB/orders")
	plan, err := s.PlanTool(context.Background(), cfg, req(toolDisable, "Sales-SB", "orders"))
	require.NoError(t, err)
	f.ordersUpdated = "2026-12-20T08:59:00Z"
	r := req(toolDisable, "Sales-SB", "orders")
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, r)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.puts)
}

func TestDisableAndEnableThroughTheManagementEndpoint(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	cfg := f.atomConfig(map[string]any{"tools": map[string]any{"entities": []any{"sbemulatorns/orders"}}})
	plan, err := s.PlanTool(ctx, cfg, req(toolDisable, "sbemulatorns", "orders"))
	require.NoError(t, err)
	r := req(toolDisable, "sbemulatorns", "orders")
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, cfg, r)
	require.NoError(t, err)
	assert.Equal(t, "Disabled", f.ordersStatus)
	body := f.puts["/orders"]
	assert.Contains(t, body, "<Status>Disabled</Status>")
	assert.Contains(t, body, "<LockDuration>PT1M</LockDuration>", "the rest of the description is sent back")
	assert.Contains(t, body, "<ForwardDeadLetteredMessagesTo>"+f.srv.URL+"/orders-dlq</ForwardDeadLetteredMessagesTo>")
	for _, gone := range []string{"CountDetails", "<MessageCount>", "<SizeInBytes>", "<CreatedAt>", "<UpdatedAt>", "EntityAvailabilityStatus"} {
		assert.NotContains(t, body, gone)
	}
	h := f.putHeaders["/orders"]
	assert.Contains(t, h.Get("ServiceBusDlqSupplementaryAuthorization"), "SharedAccessSignature sr=")
	assert.Equal(t, "*", h.Get("If-Match"))
}

func TestToolScope(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	_, err := s.PlanTool(ctx, secretConfig(nil), req(toolDisable, "sales-sb", "orders"))
	assert.Equal(t, codes.PermissionDenied, code(err), "an empty allow-list allows no write")
	_, err = s.PlanTool(ctx, allowARM("Sales-SB/orders-dlq"), req(toolDisable, "sales-sb", "orders"))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.PlanTool(ctx, allowARM("other-ns/orders"), req(toolDisable, "other-ns", "orders"))
	assert.Equal(t, codes.PermissionDenied, code(err), "a namespace the config does not read")
	_, err = s.PlanTool(ctx, allowARM("Sales-SB/orders"), req(toolEnable, "sales-sb", "orders"))
	assert.Equal(t, codes.FailedPrecondition, code(err), "enabling an active queue")
	_, err = s.PlanTool(ctx, secretConfig(nil), req(toolRuntime, "sales-sb", "orders"))
	assert.Equal(t, codes.InvalidArgument, code(err))
	_, err = s.ExecuteTool(ctx, secretConfig(nil), req("purge", "sales-sb", "orders"))
	assert.Equal(t, codes.InvalidArgument, code(err))
	_, err = s.ExecuteTool(ctx, secretConfig(nil), req(toolRuntime, "sales-sb", "/"))
	assert.Equal(t, codes.InvalidArgument, code(err))
	f.failPath = nsBase + "/queues/orders"
	_, err = s.ExecuteTool(ctx, secretConfig(nil), req(toolRuntime, "sales-sb", "orders"))
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestRuntimeNeedsNoAllowList(t *testing.T) {
	f := newFake(t)
	res, err := f.source().ExecuteTool(context.Background(), secretConfig(nil), req(toolRuntime, "sales-sb", "events/Subscriptions/billing"))
	require.NoError(t, err)
	assert.Equal(t, kindSubscription, res.TargetKind)
	assert.JSONEq(t, `{"status":"Active","message_count":3,"active_message_count":3,"dead_letter_message_count":0,"scheduled_message_count":0,"transfer_message_count":0,"transfer_dead_letter_message_count":0}`, string(res.Output))

	res, err = f.source().ExecuteTool(context.Background(), f.atomConfig(nil), req(toolRuntime, "sbemulatorns", "orders"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"status":"Active","message_count":4,"active_message_count":3,"dead_letter_message_count":1,"scheduled_message_count":0,"transfer_message_count":0,"transfer_dead_letter_message_count":0,"size_in_bytes":0}`, string(res.Output))

	_, err = f.source().ExecuteTool(context.Background(), f.atomConfig(nil), req(toolRuntime, "sbemulatorns", "missing"))
	assert.Equal(t, codes.NotFound, code(err), "an empty feed is an entity that does not exist")
}
