package pluginserve

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// HubFunc is a Hub that may not be there yet. Without one nothing is connected, and it says so.
type HubFunc func() *Hub

var _ ToolRunner = HubFunc(nil)

func (f HubFunc) PlanTool(ctx context.Context, call ToolCall) (*pluginsdk.ToolPlan, *ToolReceipt, error) {
	if h := f(); h != nil {
		return h.PlanTool(ctx, call)
	}
	return nil, nil, ErrNotConnected
}

func (f HubFunc) ExecuteTool(ctx context.Context, call ToolCall) (*pluginsdk.ToolResult, *ToolReceipt, error) {
	if h := f(); h != nil {
		return h.ExecuteTool(ctx, call)
	}
	return nil, nil, ErrNotConnected
}

func (f HubFunc) ServedTools(ctx context.Context, source string) (*ServedTools, bool, error) {
	if h := f(); h != nil {
		return h.ServedTools(ctx, source)
	}
	return nil, false, ErrNotConnected
}

func (f HubFunc) SignApproval(call ToolCall, approval *Approval) error {
	if h := f(); h != nil {
		return h.SignApproval(call, approval)
	}
	return ErrNotConnected
}
