package docker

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
	toolStatus = "container_status"
	toolLogs   = "container_logs"
	toolStats  = "container_stats"

	kindContainer pluginsdk.TargetKind = "docker/container"

	maxTailLines    = 200
	maxSinceMinutes = 1440
)

// containerParam takes a name in Docker's own form, so it can only ever name a container and never smuggle a path.
var containerParam = pluginsdk.ToolParam{
	Name: "name", Description: "Name of the container, as docker ps shows it", Type: pluginsdk.ParamString,
	Required: true, MaxLength: 255, Pattern: `[a-zA-Z0-9][a-zA-Z0-9_.-]*`,
}

// Tools is the plugin's tool manifest: three reads and three changes, each of one container that exists.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	read := func(name, title, description string, params ...pluginsdk.ToolParam) pluginsdk.ToolSpec {
		return pluginsdk.ToolSpec{
			Name: name, Version: 1, Title: title, Description: description,
			Targets: []pluginsdk.TargetKind{kindContainer}, Params: append([]pluginsdk.ToolParam{containerParam}, params...),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		}
	}
	return []pluginsdk.ToolSpec{
		read(toolStatus, "Read a container's status",
			"Returns whether a container runs, its exit code when it is not running now, how often Docker restarted it, whether its last health check passed, its image, ports, mounts and networks, and what manages it. Environment variables are listed by name only."),
		read(toolLogs, "Read a container's logs",
			"Returns the last lines a container logged, the output of its earlier starts included, as the program wrote them, secrets included if it logs any. Each line is cut at 2 KiB. The text is marked untrusted.",
			pluginsdk.ToolParam{Name: "tail_lines", Description: "How many of the last lines to return", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxTailLines},
			pluginsdk.ToolParam{Name: "since_minutes", Description: "Return only lines logged in the last so many minutes", Type: pluginsdk.ParamInt, Min: 1, Max: maxSinceMinutes}),
		read(toolStats, "Read a container's resource use",
			"Returns one sample of a running container's processor and memory use, the bytes it moved over the network and disk since it started, and its number of processes. Memory is left out where the host does not measure it. It takes about two seconds."),
		{
			Name: toolRestart, Version: 1, Title: "Restart a container",
			Description: "Stops a running container and starts it again with the same settings, or starts one that is stopped, then watches for up to half a minute whether it runs and is healthy. The plan names the containers that depend on it.",
			Targets:     []pluginsdk.TargetKind{kindContainer}, Params: []pluginsdk.ToolParam{containerParam},
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
		{
			Name: toolStop, Version: 1, Title: "Stop a container",
			Description: "Stops a running container. What it serves is down until it is started again. The plan names the containers that depend on it. Undone by starting it.",
			Targets:     []pluginsdk.TargetKind{kindContainer}, Params: []pluginsdk.ToolParam{containerParam},
			// It can be taken back, but until then it is an outage.
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolStart,
		},
		{
			Name: toolStart, Version: 1, Title: "Start a container",
			Description: "Starts a stopped container with the settings it has, then watches for up to half a minute whether it runs and is healthy. Undone by stopping it.",
			Targets:     []pluginsdk.TargetKind{kindContainer}, Params: []pluginsdk.ToolParam{containerParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolStop,
		},
	}
}

// PlanTool says what a change would do, without doing it.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(s.Tools(), req, false); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	config, ep, c, err := open(ctx, raw)
	if err != nil {
		return nil, wireError(err)
	}
	defer c.close()
	ch, err := c.planChange(ctx, config, ep, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &ch.plan, nil
}

// ExecuteTool runs a read, or a change against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(s.Tools(), req, true)
	if err != nil {
		return nil, err
	}
	config, ep, c, err := open(ctx, raw)
	if err != nil {
		return nil, wireError(err)
	}
	defer c.close()
	if spec.ReadOnly() {
		result, err := c.read(ctx, req)
		return result, wireError(err)
	}
	result, err := c.makeChange(ctx, config, ep, req)
	return result, wireError(err)
}

func open(ctx context.Context, raw pluginsdk.RawConfig) (*Config, *endpoint, *client, error) {
	config, ep, err := parseConfig(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	c, err := connect(ctx, ep)
	return config, ep, c, err
}

func (c *client) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	info, err := c.named(ctx, req.StringParam("name"))
	if err != nil {
		return nil, err
	}
	var out any
	var summary string
	switch req.Tool {
	case toolStatus:
		out, summary, err = c.containerStatus(ctx, info)
	case toolLogs:
		out, summary, err = c.containerLogs(ctx, info, req)
	case toolStats:
		out, summary, err = c.containerStats(ctx, info)
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	// Whoever starts a container picks its name and labels, and programs write the rest, so no answer is trusted.
	return &pluginsdk.ToolResult{Target: "container/" + info.Name, TargetKind: kindContainer, Summary: summary, Output: data, Untrusted: true}, nil
}

// errNotRunning is returned for a sample of a container that uses nothing.
var errNotRunning = errors.New("the container is not running, so it uses nothing now")

// wireError gives an error the gRPC code that says what to do about it, since errors otherwise all arrive as Unknown.
func wireError(err error) error {
	var e *apiError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errNotRunning), errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errDenied):
		return status.Error(codes.PermissionDenied, err.Error())
	case !errors.As(err, &e):
		return err
	case e.status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case e.status == http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}
