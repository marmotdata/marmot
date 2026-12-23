package tailscale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	toolDevice = "device_status"
	toolHealth = "tailnet_health"
	toolCheck  = "check_policy_change"

	kindDevice  pluginsdk.TargetKind = "tailscale/device"
	kindTailnet pluginsdk.TargetKind = "tailscale/tailnet"
	kindPolicy  pluginsdk.TargetKind = "tailscale/policy"

	defaultDays = 30
)

// Tools is the plugin's tool manifest. Every tool here only reads.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	read := func(name, title, description string, target pluginsdk.TargetKind, params ...pluginsdk.ToolParam) pluginsdk.ToolSpec {
		return pluginsdk.ToolSpec{
			Name: name, Version: 1, Title: title, Description: description,
			Targets: []pluginsdk.TargetKind{target}, Params: params,
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		}
	}
	return []pluginsdk.ToolSpec{
		read(toolDevice, "Read a device's status",
			"Returns whether a device is online, when it was last seen, when its key expires, whether Tailscale needs an update there, and the routes, exit node and SSH it offers. With from and port it also has Tailscale test whether the access policy lets another device reach it, such as a phone and a NAS.", kindDevice,
			pluginsdk.ToolParam{Name: "name", Description: "Name, address or ID of the device", Type: pluginsdk.ParamString, Required: true, MaxLength: 255},
			pluginsdk.ToolParam{Name: "from", Description: "Name of the other device, to test whether it may reach this one", Type: pluginsdk.ParamString, MaxLength: 255},
			pluginsdk.ToolParam{Name: "port", Description: "TCP port to test together with from, such as 443 for a web page or 22 for SSH", Type: pluginsdk.ParamInt, Min: 1, Max: 65535}),
		read(toolHealth, "Read what needs attention in the tailnet",
			"Returns the devices whose key expires soon or has expired, servers that are offline, devices nobody has seen for a month, those that need a Tailscale update, and routes and devices that wait for approval. Use it first when something in Tailscale seems broken.", kindTailnet,
			pluginsdk.ToolParam{Name: "days", Description: "How many days ahead to look for keys that expire. Leave it out for 30", Type: pluginsdk.ParamInt, Min: 1, Max: 180}),
		read(toolCheck, "Check a change to the access policy",
			"Has Tailscale check a proposed policy file and run its tests, and returns whether it would be accepted and which rules, groups and hosts it adds or removes. Nothing in Tailscale changes. Comments and settings of applications are never returned.", kindPolicy,
			pluginsdk.ToolParam{Name: "policy", Description: "The whole proposed policy file, not only the part that changes, at most 64 KiB", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxLongStringParamLength, Multiline: true}),
	}
}

// PlanTool refuses, because a read has no plan.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Errorf(codes.InvalidArgument, "%s only reads, so there is nothing to plan", req.Tool)
}

// ExecuteTool runs a read.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(s.Tools(), req, true); err != nil {
		return nil, err
	}
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := connect(ctx, config, toolTimeout)
	if err != nil {
		return nil, wireError(err)
	}
	defer c.close()
	result, err := c.read(ctx, req)
	return result, wireError(err)
}

// maxOutput stays below the 16 KiB of an answer that Marmot passes on.
const maxOutput = 15 << 10

// shortened is an answer that can leave out the later entries of its lists.
type shortened interface{ short(most int) any }

// encode keeps as many entries of each list as fit in one answer.
func encode(out any) (data []byte, err error) {
	list, ok := out.(shortened)
	if !ok {
		return json.Marshal(out)
	}
	for most := 64; most > 0; most /= 2 {
		if data, err = json.Marshal(list.short(most)); err != nil || len(data) <= maxOutput {
			break
		}
	}
	return data, err
}

func (c *client) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	result := &pluginsdk.ToolResult{}
	var out any
	var err error
	switch req.Tool {
	case toolDevice:
		port, _ := req.IntParam("port")
		var d *device
		if d, out, result.Summary, err = c.deviceStatus(ctx, req.StringParam("name"), req.StringParam("from"), int(port)); d != nil {
			result.Target, result.TargetKind = "device/"+d.short(), kindDevice
		}
	case toolHealth:
		days, ok := req.IntParam("days")
		if !ok {
			days = defaultDays
		}
		result.Target, result.TargetKind = "tailnet", kindTailnet
		out, result.Summary, err = c.health(ctx, int(days))
	case toolCheck:
		result.Target, result.TargetKind = "policy", kindPolicy
		out, result.Summary, err = c.checkPolicy(ctx, req.StringParam("policy"))
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	if result.Output, err = encode(out); err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	// Whoever owns a device picks its name, so no answer is trusted.
	result.Untrusted = true
	return result, nil
}

// wireError gives an error the gRPC code that says what to do about it, since errors otherwise all arrive as Unknown.
func wireError(err error) error {
	var e *apiError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errSignIn):
		return status.Error(codes.Unauthenticated, err.Error())
	case !errors.As(err, &e):
		return err
	case e.status == http.StatusUnauthorized:
		return status.Error(codes.Unauthenticated, err.Error())
	case e.status == http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case e.status == http.StatusTooManyRequests, e.status >= 500:
		return status.Error(codes.Unavailable, err.Error())
	}
	return err
}
