package fabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools read an item's job instances, run a data pipeline, notebook or Spark job definition on demand, cancel a job instance and ask a SQL analytics endpoint to sync its metadata with the lakehouse tables under it. Writes reach only the workspaces tools.workspaces lists. None changes an item's definition, data, schedule or permissions.

// Target kinds, for policy to scope tools by what they touch.
const (
	kindItem        pluginsdk.TargetKind = "fabric/item"
	kindJob         pluginsdk.TargetKind = "fabric/job"
	kindSQLEndpoint pluginsdk.TargetKind = "fabric/sqlendpoint"
)

// Tool names.
const (
	toolGetJob         = "get_job_instance"
	toolListJobs       = "list_job_instances"
	toolRunJob         = "run_item_job"
	toolCancelJob      = "cancel_job_instance"
	toolRefreshSQLMeta = "refresh_sql_endpoint_metadata"
)

// Job statuses Fabric reports.
const (
	jobNotStarted = "NotStarted"
	jobInProgress = "InProgress"
	jobFailed     = "Failed"
)

const (
	uuidChars      = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	defaultListTop = 10
	maxListTop     = 100
	// maxJobParams, maxParamName and maxParamValue bound the parameters one run may pass.
	maxJobParams  = 16
	maxParamName  = 128
	maxParamValue = 1024
	maxParamsJSON = 8192
)

// runnableTypes are the item types run_item_job starts, with the job each one runs.
var runnableTypes = []string{"DataPipeline", "Notebook", "SparkJobDefinition"}

var paramNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var (
	workspaceParam = pluginsdk.ToolParam{Name: "workspace_id", Description: "ID of the workspace holding the item", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
	itemParam      = pluginsdk.ToolParam{Name: "item_id", Description: "ID of the item", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
	jobParam       = pluginsdk.ToolParam{Name: "job_instance_id", Description: "ID of the job instance", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	itemRef := []pluginsdk.ToolParam{workspaceParam, itemParam}
	return []pluginsdk.ToolSpec{
		{
			Name: toolRunJob, Version: 1, Title: "Run an item job",
			Description: "Starts one on-demand run of a data pipeline, notebook or Spark job definition, with the parameters given. Refused while a run of the item is queued or in progress. A run uses capacity and does whatever the item does, which cannot be undone.",
			Targets:     []pluginsdk.TargetKind{kindItem},
			Params: append(slices.Clone(itemRef),
				pluginsdk.ToolParam{Name: "item_type", Description: "Type of the item, which must match what Fabric reports", Type: pluginsdk.ParamEnum, Required: true, Enum: runnableTypes},
				pluginsdk.ToolParam{Name: "parameters", Description: `Run parameters of a data pipeline or notebook as a JSON object of names to strings, numbers or booleans, such as {"run_date": "2026-12-01", "full": false}. At most 16, each name up to 128 characters and each string up to 1024. A Spark job definition takes none`, Type: pluginsdk.ParamString, MaxLength: maxParamsJSON},
			),
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolCancelJob, Version: 1, Title: "Cancel a job instance",
			Description: "Cancels a job instance that is queued or in progress. Work it already did stays done.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params:      append(slices.Clone(itemRef), jobParam),
			// A cancelled run cannot be resumed.
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolRefreshSQLMeta, Version: 1, Title: "Sync SQL analytics endpoint metadata",
			Description: "Asks a SQL analytics endpoint to sync its table metadata with the Delta tables of the lakehouse or mirrored database under it, as it does by itself in the background. Changes no data.",
			Targets:     []pluginsdk.TargetKind{kindSQLEndpoint},
			Params: []pluginsdk.ToolParam{workspaceParam, {
				Name: "sql_endpoint_id", Description: "ID of the SQL analytics endpoint", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars,
			}},
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
		{
			Name: toolGetJob, Version: 1, Title: "Read a job instance",
			Description:   "Returns one job instance of an item: its job type, how it was started, its status, start and end times and, for a failed one, the reason Fabric recorded.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        append(slices.Clone(itemRef), jobParam),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListJobs, Version: 1, Title: "Read recent runs",
			Description: "Returns an item's most recent job instances, newest first, such as the runs of a data pipeline or notebook. Fabric keeps the last 100 finished runs.",
			Targets:     []pluginsdk.TargetKind{kindItem},
			Params: append(slices.Clone(itemRef), pluginsdk.ToolParam{
				Name: "top", Description: "How many runs to return, from 1 to 100. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxListTop,
			}),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a workspace tools.workspaces does not list.
	ErrOutOfScope = errors.New("outside the tools scope: the workspace is not in tools.workspaces")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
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
	plan, err := e.plan(ctx, req)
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
	// The run that asked is stamped on every call's user agent, so a change can be traced back to it.
	c, err := newClient(ctx, config, s, "marmot-plugin-fabric ("+req.Origin+")")
	if err != nil {
		return nil, err
	}
	return &engine{config: config, client: c}, nil
}

// jobInstance is a job instance as Fabric returns it.
type jobInstance struct {
	ID             string          `json:"id"`
	ItemID         string          `json:"itemId"`
	JobType        string          `json:"jobType"`
	InvokeType     string          `json:"invokeType"`
	Status         string          `json:"status"`
	RootActivityID string          `json:"rootActivityId,omitempty"`
	StartTimeUtc   string          `json:"startTimeUtc,omitempty"`
	EndTimeUtc     string          `json:"endTimeUtc,omitempty"`
	FailureReason  json.RawMessage `json:"failureReason,omitempty"`
}

func active(status string) bool { return status == jobNotStarted || status == jobInProgress }

func ids(req pluginsdk.ToolRequest) (ws, it string) {
	return lower(req.StringParam("workspace_id")), lower(req.StringParam("item_id"))
}

func itemPath(req pluginsdk.ToolRequest) string {
	ws, it := ids(req)
	return "/workspaces/" + ws + "/items/" + it
}

// parseJobTime reads a job time, which Fabric writes in UTC with or without a zone.
func parseJobTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.9999999", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// jobs reads an item's job instances, newest first, at most top of them.
func (e *engine) jobs(ctx context.Context, req pluginsdk.ToolRequest, top int) ([]jobInstance, error) {
	return recentJobs(ctx, e.client, itemPath(req), top)
}

// recentJobs reads the first page of an item's job instances and returns the newest top of them by start time. Fabric lists the active ones and the 100 most recently finished.
func recentJobs(ctx context.Context, c *client, itemPath string, top int) ([]jobInstance, error) {
	var out struct {
		Value []jobInstance `json:"value"`
	}
	if _, err := c.do(ctx, http.MethodGet, itemPath+"/jobs/instances", nil, &out); err != nil {
		return nil, fmt.Errorf("reading job instances: %w", err)
	}
	jobs := out.Value
	slices.SortStableFunc(jobs, func(a, b jobInstance) int {
		ta, _ := parseJobTime(a.StartTimeUtc)
		tb, _ := parseJobTime(b.StartTimeUtc)
		return tb.Compare(ta)
	})
	if len(jobs) > top {
		jobs = jobs[:top]
	}
	if jobs == nil {
		jobs = []jobInstance{}
	}
	return jobs, nil
}

func (e *engine) job(ctx context.Context, req pluginsdk.ToolRequest) (*jobInstance, error) {
	var j jobInstance
	if _, err := e.client.do(ctx, http.MethodGet, itemPath(req)+"/jobs/instances/"+lower(req.StringParam("job_instance_id")), nil, &j); err != nil {
		return nil, fmt.Errorf("reading the job instance: %w", err)
	}
	return &j, nil
}

type itemInfo struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	DisplayName string `json:"displayName"`
	WorkspaceID string `json:"workspaceId"`
}

func (e *engine) item(ctx context.Context, ws, id string) (*itemInfo, error) {
	var it itemInfo
	if _, err := e.client.do(ctx, http.MethodGet, "/workspaces/"+ws+"/items/"+id, nil, &it); err != nil {
		return nil, fmt.Errorf("reading the item: %w", err)
	}
	return &it, nil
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
	ws := lower(req.StringParam("workspace_id"))
	if !slices.ContainsFunc(e.config.Tools.Workspaces, func(w string) bool { return lower(w) == ws }) {
		return ErrOutOfScope
	}
	return nil
}

// jobParameter is one typed run parameter, in the shape of the Fabric job scheduler's Parameter.
type jobParameter struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value any    `json:"value"`
}

// parseParameters reads the parameters tool argument: a JSON object of names to strings, numbers or booleans, each typed as Text, Integer, Number or Boolean. Anything else is refused, so a run never passes a value the plan did not show.
func parseParameters(raw string) ([]jobParameter, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || dec.More() {
		return nil, status.Error(codes.InvalidArgument, "parameters must be one JSON object of names to strings, numbers or booleans")
	}
	if len(obj) > maxJobParams {
		return nil, status.Errorf(codes.InvalidArgument, "parameters may hold at most %d entries", maxJobParams)
	}
	out := make([]jobParameter, 0, len(obj))
	seen := map[string]bool{}
	for _, name := range sortedKeys(obj) {
		if len(name) > maxParamName || !paramNamePattern.MatchString(name) {
			return nil, status.Errorf(codes.InvalidArgument, "parameter name %q must be letters, digits and underscores, at most %d characters", name, maxParamName)
		}
		// Fabric compares names without case.
		if seen[lower(name)] {
			return nil, status.Errorf(codes.InvalidArgument, "parameter %q is given twice", name)
		}
		seen[lower(name)] = true
		switch v := obj[name].(type) {
		case string:
			if len(v) > maxParamValue || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return nil, status.Errorf(codes.InvalidArgument, "parameter %q must be at most %d characters with no control characters", name, maxParamValue)
			}
			out = append(out, jobParameter{Name: name, Type: "Text", Value: v})
		case bool:
			out = append(out, jobParameter{Name: name, Type: "Boolean", Value: v})
		case json.Number:
			if n, err := v.Int64(); err == nil {
				out = append(out, jobParameter{Name: name, Type: "Integer", Value: n})
				continue
			}
			f, err := v.Float64()
			if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
				return nil, status.Errorf(codes.InvalidArgument, "parameter %q is not a number Fabric can take", name)
			}
			out = append(out, jobParameter{Name: name, Type: "Number", Value: f})
		default:
			return nil, status.Errorf(codes.InvalidArgument, "parameter %q must be a string, a number or a boolean", name)
		}
	}
	return out, nil
}

// runRequest is the path and body that start a run of an item of the given type. A data pipeline runs through the generic job scheduler as a Pipeline job, a notebook and a Spark job definition through their own run endpoints, each as the REST reference documents.
func runRequest(ws, id, itemType string, params []jobParameter) (string, any) {
	var body any
	if len(params) > 0 {
		body = map[string]any{"parameters": params}
	}
	switch itemType {
	case "DataPipeline":
		return "/workspaces/" + ws + "/items/" + id + "/jobs/Pipeline/instances", body
	case "Notebook":
		return "/workspaces/" + ws + "/notebooks/" + id + "/jobs/execute/instances?beta=false", body
	}
	return "/workspaces/" + ws + "/sparkJobDefinitions/" + id + "/jobs/sparkjob/instances", nil
}

// plan reads the state a write depends on and returns the plan.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if err := e.inScope(req); err != nil {
		return nil, err
	}
	ws, id := ids(req)
	switch req.Tool {
	case toolRunJob:
		itemType := req.StringParam("item_type")
		params, err := parseParameters(req.StringParam("parameters"))
		if err != nil {
			return nil, err
		}
		if itemType == "SparkJobDefinition" && len(params) > 0 {
			return nil, status.Error(codes.InvalidArgument, "a Spark job definition takes no run parameters")
		}
		it, err := e.item(ctx, ws, id)
		if err != nil {
			return nil, err
		}
		if it.Type != itemType {
			return nil, status.Errorf(codes.InvalidArgument, "item %s is a %s, not a %s", id, it.Type, itemType)
		}
		recent, err := e.jobs(ctx, req, maxListTop)
		if err != nil {
			return nil, err
		}
		var latest *jobInstance
		for i := range recent {
			if active(recent[i].Status) {
				return nil, fmt.Errorf("run %s is %s: %w", recent[i].ID, recent[i].Status, ErrNotReady)
			}
		}
		if len(recent) > 0 {
			latest = &recent[0]
		}
		after := map[string]any{"run": "requested"}
		if len(params) > 0 {
			after["parameters"] = params
		}
		return &pluginsdk.ToolPlan{
			Target: "item/" + ws + "/" + id, TargetKind: kindItem,
			Summary:      fmt.Sprintf("Run %s %q (%s) once", it.Type, it.DisplayName, id),
			Before:       mustJSON(map[string]any{"latest_run": latest}),
			After:        mustJSON(after),
			Precondition: fingerprint(toolRunJob, it, latest, params),
			Warnings:     []string{"A run uses capacity and does whatever the item does, which cannot be undone."},
		}, nil
	case toolCancelJob:
		j, err := e.job(ctx, req)
		if err != nil {
			return nil, err
		}
		if !active(j.Status) {
			return nil, fmt.Errorf("job instance %s is %s, not queued or running: %w", lower(j.ID), j.Status, ErrNotReady)
		}
		jid := lower(req.StringParam("job_instance_id"))
		return &pluginsdk.ToolPlan{
			Target: "job/" + id + "/" + jid, TargetKind: kindJob,
			Summary:      "Cancel job instance " + jid + " of item " + id,
			Before:       mustJSON(map[string]any{"status": j.Status}),
			After:        mustJSON(map[string]any{"status": "Cancelled"}),
			Precondition: fingerprint(toolCancelJob, j.ID, j.Status, j.JobType),
		}, nil
	case toolRefreshSQLMeta:
		sid := lower(req.StringParam("sql_endpoint_id"))
		it, err := e.item(ctx, ws, sid)
		if err != nil {
			return nil, err
		}
		if it.Type != "SQLEndpoint" {
			return nil, status.Errorf(codes.InvalidArgument, "item %s is a %s, not a SQL analytics endpoint", sid, it.Type)
		}
		return &pluginsdk.ToolPlan{
			Target: "sqlendpoint/" + ws + "/" + sid, TargetKind: kindSQLEndpoint,
			Summary:      fmt.Sprintf("Sync the metadata of SQL analytics endpoint %q (%s) with its Delta tables", it.DisplayName, sid),
			After:        mustJSON(map[string]any{"metadata_sync": "requested"}),
			Precondition: fingerprint(toolRefreshSQLMeta, it),
		}, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

// jobIDFromLocation reads the job instance ID from the Location a run answers with. The URL is never followed.
func jobIDFromLocation(loc string) string {
	u, err := url.Parse(loc)
	if err != nil {
		return ""
	}
	if id := path.Base(u.Path); uuidPattern.MatchString(id) {
		return lower(id)
	}
	return ""
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ws, id := ids(req)
	switch req.Tool {
	case toolGetJob:
		j, err := e.job(ctx, req)
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: "job/" + id + "/" + lower(req.StringParam("job_instance_id")), TargetKind: kindJob,
			Summary: "Job instance " + lower(j.ID) + " is " + j.Status,
			Output:  mustJSON(j),
			// A failure reason carries text from the item's own code.
			Untrusted: true,
		}, nil
	case toolListJobs:
		top, ok := req.IntParam("top")
		if !ok {
			top = defaultListTop
		}
		jobs, err := e.jobs(ctx, req, int(top))
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: "item/" + ws + "/" + id, TargetKind: kindItem,
			Summary:   fmt.Sprintf("%d recent job instances of item %s", len(jobs), id),
			Output:    mustJSON(map[string]any{"job_instances": jobs}),
			Untrusted: true,
		}, nil
	}

	plan, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	result := &pluginsdk.ToolResult{Target: plan.Target, TargetKind: plan.TargetKind, Before: plan.Before, After: plan.After}
	switch req.Tool {
	case toolRunJob:
		params, _ := parseParameters(req.StringParam("parameters"))
		p, body := runRequest(ws, id, req.StringParam("item_type"), params)
		resp, err := e.client.do(ctx, http.MethodPost, p, body, nil)
		if err != nil {
			return nil, fmt.Errorf("starting the run: %w", err)
		}
		result.Summary = "Started a run of item " + id
		if jid := jobIDFromLocation(resp.Header.Get("Location")); jid != "" {
			result.Summary += " as job instance " + jid
			result.After = mustJSON(map[string]any{"job_instance_id": jid})
		}
	case toolCancelJob:
		jid := lower(req.StringParam("job_instance_id"))
		if _, err := e.client.do(ctx, http.MethodPost, itemPath(req)+"/jobs/instances/"+jid+"/cancel", nil, nil); err != nil {
			return nil, fmt.Errorf("cancelling the job instance: %w", err)
		}
		result.Summary = "Asked Fabric to cancel job instance " + jid + " of item " + id
	case toolRefreshSQLMeta:
		sid := lower(req.StringParam("sql_endpoint_id"))
		resp, err := e.client.do(ctx, http.MethodPost, "/workspaces/"+ws+"/sqlEndpoints/"+sid+"/refreshMetadata", map[string]any{}, nil)
		if err != nil {
			return nil, fmt.Errorf("starting the metadata sync: %w", err)
		}
		result.Summary = "Started a metadata sync of SQL analytics endpoint " + sid
		if op := resp.Header.Get("x-ms-operation-id"); uuidPattern.MatchString(op) {
			result.After = mustJSON(map[string]any{"operation_id": lower(op)})
		} else if resp.StatusCode == http.StatusOK {
			result.Summary = "Synced the metadata of SQL analytics endpoint " + sid
		}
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
