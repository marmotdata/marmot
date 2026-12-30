package truenas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	toolHealth  = "nas_health"
	toolPool    = "pool_status"
	toolDataset = "dataset_usage"
	toolApp     = "app_status"

	kindSystem  pluginsdk.TargetKind = "truenas/system"
	kindPool    pluginsdk.TargetKind = "truenas/pool"
	kindDataset pluginsdk.TargetKind = "truenas/dataset"
	kindApp     pluginsdk.TargetKind = "truenas/app"

	toolTimeout = 45 * time.Second
	// maxOutput stays below the 16 KiB of an answer that Marmot passes on.
	maxOutput = 15 << 10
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
	name := func(description string) pluginsdk.ToolParam {
		return pluginsdk.ToolParam{Name: "name", Description: description, Type: pluginsdk.ParamString, Required: true, MaxLength: 1024}
	}
	return []pluginsdk.ToolSpec{
		read(toolHealth, "Read what needs attention on the NAS",
			"Returns TrueNAS's own active alerts, pools with a problem, apps that crashed or have an update, replication tasks that failed, and datasets that no snapshot or replication task covers. Use it first when something on the NAS seems wrong.", kindSystem),
		read(toolPool, "Read a pool's status",
			"Returns whether a pool is healthy, how full it is, when its data was last checked, and its disks with their temperature and error counts.", kindPool, name("Name of the pool, such as tank")),
		read(toolDataset, "Read what fills a dataset",
			"Returns how much space a dataset or pool uses for its own data, its snapshots and what is below it, the largest datasets directly below it, how many snapshots it has, which tasks look after it, and which shares, apps and machines use it.", kindDataset, name("Name of the dataset or pool, such as tank/media, or its folder, such as /mnt/tank/media")),
		read(toolApp, "Read an app's status",
			"Returns whether an app runs, its version and whether TrueNAS offers a newer one, its containers with their state, its ports, and the datasets it uses.", kindApp, name("Name of the app")),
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
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	c, err := connect(ctx, config)
	if err != nil {
		return nil, wireError(err)
	}
	defer c.close()
	result, err := (&nas{c: c}).answer(ctx, req)
	return result, wireError(err)
}

// shortened is an answer that can leave out the later entries of its lists.
type shortened interface{ short(most int) any }

// answer runs one tool.
func (n *nas) answer(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	// Names, alerts and errors come from whoever set them, so no answer is trusted.
	result := &pluginsdk.ToolResult{Untrusted: true}
	var out shortened
	var err error
	name := req.StringParam("name")
	switch req.Tool {
	case toolHealth:
		result.Target, result.TargetKind = "system", kindSystem
		out, result.Summary, err = n.health(ctx)
	case toolPool:
		result.Target, result.TargetKind = "pool/"+name, kindPool
		out, result.Summary, err = n.poolStatus(ctx, name)
	case toolDataset:
		result.Target, result.TargetKind = "dataset/"+name, kindDataset
		out, result.Summary, err = n.datasetUsage(ctx, name)
	case toolApp:
		result.Target, result.TargetKind = "app/"+name, kindApp
		out, result.Summary, err = n.appStatus(ctx, name)
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	// Marmot passes on 1,000 bytes of it.
	result.Summary = clip(result.Summary, 990)
	for most := 64; most > 0; most /= 2 {
		if result.Output, err = json.Marshal(out.short(most)); err != nil || len(result.Output) <= maxOutput {
			break
		}
	}
	if err == nil && len(result.Output) > maxOutput {
		return nil, errors.New("the answer is too long to pass on")
	}
	return result, err
}

// wireError gives an error the gRPC code that says what to do about it, since errors otherwise all arrive as Unknown.
func wireError(err error) error {
	var refused *callError
	var untrusted *pluginsdk.CertificateError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &untrusted):
		// It has its code already, and the fingerprint with it.
		return err
	case errors.Is(err, errSignIn):
		return status.Error(codes.Unauthenticated, err.Error())
	case errors.As(err, &refused) && refused.denied():
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}
