package powerbi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools read a semantic model's refresh history and schedule, start and cancel a refresh, and turn its scheduled refresh off and on. Writes reach only the workspaces tools.workspaces lists. None changes a model's definition, its data sources, its credentials or who owns it: taking a model over moves its data source credentials to the plugin's identity, which only the former owner can take back, so there is no such tool.

// Target kinds, for policy to scope tools by what they touch.
const (
	kindDataset pluginsdk.TargetKind = "powerbi/dataset"
	kindRefresh pluginsdk.TargetKind = "powerbi/refresh"
)

// Tool names.
const (
	toolRefreshHistory  = "get_refresh_history"
	toolRefreshSchedule = "get_refresh_schedule"
	toolRefresh         = "refresh_dataset"
	toolCancelRefresh   = "cancel_refresh"
	toolDisableSchedule = "disable_scheduled_refresh"
	toolEnableSchedule  = "enable_scheduled_refresh"
)

// Refresh statuses Power BI reports. Unknown is a refresh still running.
const (
	refreshRunning   = "Unknown"
	refreshCompleted = "Completed"
	refreshFailed    = "Failed"
)

const (
	uuidChars         = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	defaultHistoryTop = 10
	maxHistoryTop     = 60
)

var (
	workspaceParam = pluginsdk.ToolParam{Name: "workspace_id", Description: "ID of the workspace holding the semantic model", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
	datasetParam   = pluginsdk.ToolParam{Name: "dataset_id", Description: "ID of the semantic model (dataset)", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	model := []pluginsdk.ToolParam{workspaceParam, datasetParam}
	return []pluginsdk.ToolSpec{
		{
			Name: toolRefresh, Version: 1, Title: "Refresh a semantic model",
			Description: "Starts a full refresh of a semantic model, which reloads its data from its sources, without e-mail notifications. Refused while a refresh is already running. A refresh replaces the model's data and uses capacity; on shared capacity it counts towards the eight refreshes a day Power BI allows.",
			Targets:     []pluginsdk.TargetKind{kindDataset}, Params: model,
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolCancelRefresh, Version: 1, Title: "Cancel a refresh",
			Description: "Cancels a semantic model refresh that is still running. The model keeps the data it had before the refresh started.",
			Targets:     []pluginsdk.TargetKind{kindRefresh},
			Params: append(slices.Clone(model), pluginsdk.ToolParam{
				Name: "refresh_id", Description: "ID of the running refresh, its requestId in the refresh history", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars,
			}),
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolDisableSchedule, Version: 1, Title: "Turn off scheduled refresh",
			Description: "Turns off a semantic model's scheduled refresh and changes nothing else about the schedule. Undone by turning it back on.",
			Targets:     []pluginsdk.TargetKind{kindDataset}, Params: model,
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolEnableSchedule,
		},
		{
			Name: toolEnableSchedule, Version: 1, Title: "Turn on scheduled refresh",
			Description: "Turns a semantic model's scheduled refresh back on with the days and times it already has. Refused when the schedule has no days. Undone by turning it off.",
			Targets:     []pluginsdk.TargetKind{kindDataset}, Params: model,
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDisableSchedule,
		},
		{
			Name: toolRefreshHistory, Version: 1, Title: "Read refresh history",
			Description: "Returns a semantic model's most recent refreshes, newest first: type, status, start and end times and, for a failed one, the error Power BI recorded.",
			Targets:     []pluginsdk.TargetKind{kindDataset},
			Params: append(slices.Clone(model), pluginsdk.ToolParam{
				Name: "top", Description: "How many refreshes to return, from 1 to 60. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHistoryTop,
			}),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolRefreshSchedule, Version: 1, Title: "Read refresh schedule",
			Description: "Returns a semantic model's refresh schedule: whether it is on, its days, times and time zone.",
			Targets:     []pluginsdk.TargetKind{kindDataset}, Params: model,
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a workspace tools.workspaces does not list.
	ErrOutOfScope = errors.New("outside the tools scope: the workspace is not in tools.workspaces")
	// ErrNotReady is returned when the model is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	plan, _, err := e.plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

type engine struct {
	config *Config
	client *client
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The run that asked is stamped on every call, so Power BI's activity log, which records each call's user agent, traces a change back to it.
	c, err := newClient(ctx, config, s, "marmot-plugin-powerbi ("+req.Origin+")")
	if err != nil {
		return nil, err
	}
	return &engine{config: config, client: c}, nil
}

// refresh is one entry of a refresh history.
type refresh struct {
	RequestID            string `json:"requestId"`
	RefreshType          string `json:"refreshType"`
	Status               string `json:"status"`
	StartTime            string `json:"startTime,omitempty"`
	EndTime              string `json:"endTime,omitempty"`
	ServiceExceptionJSON string `json:"serviceExceptionJson,omitempty"`
}

// schedule is a refresh schedule as Power BI returns it.
type schedule struct {
	Days            []string `json:"days"`
	Times           []string `json:"times"`
	Enabled         bool     `json:"enabled"`
	LocalTimeZoneID string   `json:"localTimeZoneId"`
	NotifyOption    string   `json:"notifyOption,omitempty"`
}

func datasetPath(req pluginsdk.ToolRequest) string {
	return "/groups/" + strings.ToLower(req.StringParam("workspace_id")) + "/datasets/" + strings.ToLower(req.StringParam("dataset_id"))
}

func datasetTarget(req pluginsdk.ToolRequest) string {
	return "dataset/" + strings.ToLower(req.StringParam("workspace_id")) + "/" + strings.ToLower(req.StringParam("dataset_id"))
}

func (e *engine) history(ctx context.Context, req pluginsdk.ToolRequest, top int64) ([]refresh, error) {
	var out struct {
		Value []refresh `json:"value"`
	}
	// $top is written as the REST reference writes it.
	if _, err := e.client.do(ctx, http.MethodGet, datasetPath(req)+"/refreshes?$top="+strconv.FormatInt(top, 10), nil, &out); err != nil {
		return nil, fmt.Errorf("reading the refresh history: %w", err)
	}
	return out.Value, nil
}

func (e *engine) schedule(ctx context.Context, req pluginsdk.ToolRequest) (*schedule, error) {
	var out schedule
	if _, err := e.client.do(ctx, http.MethodGet, datasetPath(req)+"/refreshSchedule", nil, &out); err != nil {
		return nil, fmt.Errorf("reading the refresh schedule: %w", err)
	}
	return &out, nil
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

func (e *engine) inScope(req pluginsdk.ToolRequest) error {
	ws := strings.ToLower(req.StringParam("workspace_id"))
	if !slices.ContainsFunc(e.config.Tools.Workspaces, func(w string) bool { return strings.ToLower(w) == ws }) {
		return ErrOutOfScope
	}
	return nil
}

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, any, error) {
	if err := e.inScope(req); err != nil {
		return nil, nil, err
	}
	target := datasetTarget(req)
	switch req.Tool {
	case toolRefresh:
		latest, err := e.history(ctx, req, 1)
		if err != nil {
			return nil, nil, err
		}
		var last *refresh
		if len(latest) > 0 {
			last = &latest[0]
			if last.Status == refreshRunning {
				return nil, nil, fmt.Errorf("refresh %s is still running: %w", last.RequestID, ErrNotReady)
			}
		}
		before := map[string]any{"last_refresh": last}
		return &pluginsdk.ToolPlan{
			Target: target, TargetKind: kindDataset,
			Summary:      "Start a full refresh of semantic model " + req.StringParam("dataset_id") + ", without e-mail notifications",
			Before:       mustJSON(before),
			After:        mustJSON(map[string]any{"refresh": "requested"}),
			Precondition: fingerprint(toolRefresh, last),
			Warnings:     []string{"A refresh replaces the model's data and cannot be undone. On shared capacity it counts towards the eight refreshes a day Power BI allows."},
		}, last, nil
	case toolCancelRefresh:
		id := strings.ToLower(req.StringParam("refresh_id"))
		recent, err := e.history(ctx, req, maxHistoryTop)
		if err != nil {
			return nil, nil, err
		}
		i := slices.IndexFunc(recent, func(r refresh) bool { return strings.ToLower(r.RequestID) == id })
		if i < 0 {
			return nil, nil, status.Error(codes.NotFound, "refresh "+id+" is not among the model's 60 most recent refreshes")
		}
		if recent[i].Status != refreshRunning {
			return nil, nil, fmt.Errorf("refresh %s is %s, not running: %w", id, recent[i].Status, ErrNotReady)
		}
		return &pluginsdk.ToolPlan{
			Target: "refresh/" + strings.ToLower(req.StringParam("dataset_id")) + "/" + id, TargetKind: kindRefresh,
			Summary:      "Cancel running refresh " + id + " of semantic model " + req.StringParam("dataset_id"),
			Before:       mustJSON(map[string]any{"status": recent[i].Status}),
			After:        mustJSON(map[string]any{"status": "cancelled"}),
			Precondition: fingerprint(toolCancelRefresh, recent[i]),
		}, recent[i], nil
	case toolDisableSchedule, toolEnableSchedule:
		sched, err := e.schedule(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		enable := req.Tool == toolEnableSchedule
		if sched.Enabled == enable {
			return nil, nil, fmt.Errorf("scheduled refresh is already %s: %w", onOff(enable), ErrNotReady)
		}
		if enable && len(sched.Days) == 0 {
			return nil, nil, fmt.Errorf("the schedule has no days to refresh on; set them in Power BI first: %w", ErrNotReady)
		}
		verb := "Turn off"
		if enable {
			verb = "Turn on"
		}
		return &pluginsdk.ToolPlan{
			Target: target, TargetKind: kindDataset,
			Summary:      verb + " scheduled refresh of semantic model " + req.StringParam("dataset_id"),
			Before:       mustJSON(map[string]any{"enabled": sched.Enabled}),
			After:        mustJSON(map[string]any{"enabled": enable}),
			Diff:         fmt.Sprintf("- enabled: %t\n+ enabled: %t\n", sched.Enabled, enable),
			Precondition: fingerprint(req.Tool, sched),
		}, sched, nil
	}
	return nil, nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolRefreshHistory:
		top, ok := req.IntParam("top")
		if !ok {
			top = defaultHistoryTop
		}
		refreshes, err := e.history(ctx, req, top)
		if err != nil {
			return nil, err
		}
		if refreshes == nil {
			refreshes = []refresh{}
		}
		return &pluginsdk.ToolResult{
			Target: datasetTarget(req), TargetKind: kindDataset,
			Summary: fmt.Sprintf("%d refreshes of semantic model %s", len(refreshes), req.StringParam("dataset_id")),
			Output:  mustJSON(map[string]any{"refreshes": refreshes}),
			// A failure's serviceExceptionJson carries text from the data source.
			Untrusted: true,
		}, nil
	case toolRefreshSchedule:
		sched, err := e.schedule(ctx, req)
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: datasetTarget(req), TargetKind: kindDataset,
			Summary: "Refresh schedule of semantic model " + req.StringParam("dataset_id"),
			Output:  mustJSON(sched),
		}, nil
	}

	plan, _, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	result := &pluginsdk.ToolResult{Target: plan.Target, TargetKind: plan.TargetKind, Before: plan.Before, After: plan.After}
	switch req.Tool {
	case toolRefresh:
		resp, err := e.client.do(ctx, http.MethodPost, datasetPath(req)+"/refreshes", map[string]any{"notifyOption": "NoNotification"}, nil)
		if err != nil {
			return nil, fmt.Errorf("starting the refresh: %w", err)
		}
		result.Summary = "Started a full refresh of semantic model " + req.StringParam("dataset_id")
		if id := resp.Header.Get("x-ms-request-id"); uuidPattern.MatchString(id) {
			result.Summary += " as refresh " + strings.ToLower(id)
			result.After = mustJSON(map[string]any{"refresh_id": strings.ToLower(id)})
		}
	case toolCancelRefresh:
		id := strings.ToLower(req.StringParam("refresh_id"))
		if _, err := e.client.do(ctx, http.MethodDelete, datasetPath(req)+"/refreshes/"+id, nil, nil); err != nil {
			return nil, fmt.Errorf("cancelling the refresh: %w", err)
		}
		result.Summary = "Cancelled refresh " + id + " of semantic model " + req.StringParam("dataset_id")
	case toolDisableSchedule, toolEnableSchedule:
		enable := req.Tool == toolEnableSchedule
		// A request that turns the schedule off or on carries nothing else, so the days and times stay as they were.
		if _, err := e.client.do(ctx, http.MethodPatch, datasetPath(req)+"/refreshSchedule", map[string]any{"value": map[string]any{"enabled": enable}}, nil); err != nil {
			return nil, fmt.Errorf("updating the refresh schedule: %w", err)
		}
		result.Summary = "Turned " + onOff(enable) + " scheduled refresh of semantic model " + req.StringParam("dataset_id")
		inverse := toolEnableSchedule
		if enable {
			inverse = toolDisableSchedule
		}
		result.Undo = &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"workspace_id": req.StringParam("workspace_id"), "dataset_id": req.StringParam("dataset_id")}}
	}
	return result, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errConnectionNotExchanged):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
