package airbyte

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the credentials themselves may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Connections []string `json:"connections,omitempty" description:"IDs of the connections tools may change. Empty allows none; reads need no entry here"`
	AllowClear  bool     `json:"allow_clear,omitempty" label:"Allow clearing" description:"Let clear_connection delete the data a connection wrote to its destination. Off by default"`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range c.Connections {
		if !uuidPattern.MatchString(id) {
			return invalid("tools.connections", fmt.Sprintf("%q is not a connection ID", id))
		}
	}
	return nil
}

func (c *ToolsConfig) writable(connectionID string) bool {
	return slices.ContainsFunc(c.Connections, func(id string) bool { return strings.EqualFold(id, connectionID) })
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindConnection pluginsdk.TargetKind = "airbyte/connection"
	kindJob        pluginsdk.TargetKind = "airbyte/job"
)

// Tool names.
const (
	toolGetJob            = "get_job"
	toolListJobs          = "list_jobs"
	toolTriggerSync       = "trigger_sync"
	toolCancelJob         = "cancel_job"
	toolClearConnection   = "clear_connection"
	toolDisableConnection = "disable_connection"
	toolEnableConnection  = "enable_connection"
)

const maxListJobs = 100

var (
	connectionParam = pluginsdk.ToolParam{
		Name: "connection_id", Description: "Connection ID", Type: pluginsdk.ParamString, Required: true,
		MaxLength: 36, Pattern: `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`,
	}
	jobParam = pluginsdk.ToolParam{
		Name: "job_id", Description: "Job ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1,
	}
	jobStatuses = []string{"pending", "queued", "running", "incomplete", "failed", "succeeded", "cancelled"}
	jobTypes    = []string{"sync", "reset", "refresh", "clear"}
)

// ToolSpecs is the plugin's tool manifest. The reads return jobs. The writes start a sync, cancel a job, pause and resume a connection, and clear a connection's data when the runner allows it; none creates, edits or deletes a source, destination or connection.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:          toolGetJob,
			Version:       1,
			Title:         "Get a job",
			Description:   "Returns a job's status, type, connection, start time, duration and the rows and bytes it synced.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{jobParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListJobs,
			Version:     1,
			Title:       "List recent jobs",
			Description: "Returns a connection's most recent jobs, newest first, at most 100, optionally only those of one status or type.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				connectionParam,
				{Name: "limit", Description: "How many jobs to return", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxListJobs},
				{Name: "status", Description: "Only jobs with this status", Type: pluginsdk.ParamEnum, Enum: jobStatuses},
				{Name: "job_type", Description: "Only jobs of this type", Type: pluginsdk.ParamEnum, Enum: jobTypes},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolTriggerSync,
			Version:     1,
			Title:       "Start a sync",
			Description: "Starts a sync of an active connection that has no job running. The sync moves data as a scheduled one would and uses compute in Airbyte and the destination; cancel_job stops it.",
			Targets:     []pluginsdk.TargetKind{kindConnection},
			Params:      []pluginsdk.ToolParam{connectionParam},
			// A sync is what the connection's schedule does anyway, and the next sync carries on from where it ends, so the connection returns to its steady state by itself.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name:          toolCancelJob,
			Version:       1,
			Title:         "Cancel a job",
			Description:   "Cancels a pending, queued, running or incomplete job. An incremental sync that is cancelled carries on from its last checkpoint at the next sync.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{jobParam},
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name:        toolClearConnection,
			Version:     1,
			Title:       "Clear a connection",
			Description: "Starts a clear job, which deletes the data the connection wrote to its destination for every stream and resets its sync state, so the next sync starts again from the beginning. Refused unless tools.allow_clear is on, and while a job of the connection is unfinished.",
			Targets:     []pluginsdk.TargetKind{kindConnection},
			Params:      []pluginsdk.ToolParam{connectionParam},
			// Deleted destination data comes back only by syncing everything again, if the source still has it.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskDestructive,
		},
		{
			Name:          toolDisableConnection,
			Version:       1,
			Title:         "Pause a connection",
			Description:   "Sets an active connection to inactive, so its schedule starts no more syncs while a running job carries on; enable_connection undoes it.",
			Targets:       []pluginsdk.TargetKind{kindConnection},
			Params:        []pluginsdk.ToolParam{connectionParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEnableConnection,
		},
		{
			Name:          toolEnableConnection,
			Version:       1,
			Title:         "Resume a connection",
			Description:   "Sets an inactive connection to active, so its schedule starts syncs again; disable_connection undoes it.",
			Targets:       []pluginsdk.TargetKind{kindConnection},
			Params:        []pluginsdk.ToolParam{connectionParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDisableConnection,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a connection the runner's config does not let tools touch.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotReady refuses a change the target's state does not allow, such as a sync while one runs.
	ErrNotReady = errors.New("not in a state that allows it")
)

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
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// engine plans and executes tools against one Airbyte.
type engine struct {
	client *client
	config *Config
}

func newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	return &engine{client: newClient(ctx, config, fmt.Sprintf("marmot-plugin-airbyte/tools (origin %s)", origin)), config: config}, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target:       p.target,
		TargetKind:   p.kind,
		Summary:      p.summary,
		Before:       before,
		After:        after,
		Precondition: p.precondition,
		Warnings:     p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. The API has no conditional writes, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	switch req.Tool {
	case toolGetJob, toolListJobs:
		return e.read(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w", p.target, ErrStale)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target:     p.target,
		TargetKind: p.kind,
		Summary:    p.summary,
		Before:     before,
		After:      after,
		Undo:       undo,
		Warnings:   p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

// precondition binds an execution to the state a plan read.
func precondition(state any) string {
	data, _ := json.Marshal(state)
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:16])
}

// connectionInScope reads a connection and refuses one outside the configured workspaces, so a tool reaches only what the pipeline catalogues.
func (e *engine) connectionInScope(ctx context.Context, id string) (*connection, error) {
	conn, err := e.client.getConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(e.config.Workspaces) > 0 && !slices.ContainsFunc(e.config.Workspaces, func(w string) bool { return strings.EqualFold(w, conn.WorkspaceID) }) {
		return nil, fmt.Errorf("connection %s is in workspace %s, which is %w", id, conn.WorkspaceID, ErrOutOfScope)
	}
	return conn, nil
}

// writableConnection refuses a connection outside tools.connections before anything is read, then reads it.
func (e *engine) writableConnection(ctx context.Context, id string) (*connection, error) {
	if !e.config.Tools.writable(id) {
		return nil, fmt.Errorf("connection %s is %w: allow it in tools.connections", id, ErrOutOfScope)
	}
	return e.connectionInScope(ctx, id)
}

// latestJob is a connection's newest job, or nil when it has none.
func (e *engine) latestJob(ctx context.Context, connectionID string) (*job, error) {
	jobs, err := e.client.listJobs(ctx, jobFilter{ConnectionID: connectionID, OrderBy: "createdAt|DESC", Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	return &jobs[0], nil
}

// activeJob reports whether a job status means the job has not finished.
func activeJob(status string) bool {
	switch status {
	case "pending", "queued", "running", "incomplete":
		return true
	}
	return false
}

type connectionState struct {
	ConnectionID string `json:"connection_id"`
	Status       string `json:"status"`
	LatestJobID  int64  `json:"latest_job_id,omitempty"`
	LatestJob    string `json:"latest_job_status,omitempty"`
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolTriggerSync:
		return e.startJob(ctx, req.StringParam("connection_id"), "sync")
	case toolClearConnection:
		if !e.config.Tools.AllowClear {
			return nil, fmt.Errorf("clearing a connection is %w: it needs tools.allow_clear in the pipeline's settings", ErrOutOfScope)
		}
		return e.startJob(ctx, req.StringParam("connection_id"), "clear")
	case toolCancelJob:
		id, _ := req.IntParam("job_id")
		return e.cancel(ctx, id)
	case toolDisableConnection:
		return e.setStatus(ctx, req.StringParam("connection_id"), "active", "inactive", toolEnableConnection)
	case toolEnableConnection:
		return e.setStatus(ctx, req.StringParam("connection_id"), "inactive", "active", toolDisableConnection)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// startJob plans a sync or a clear of an active connection with no job running.
func (e *engine) startJob(ctx context.Context, id, jobType string) (*prepared, error) {
	conn, err := e.writableConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	if conn.Status != "active" {
		return nil, fmt.Errorf("connection %s is %s, %w: only an active connection can start a job", id, conn.Status, ErrNotReady)
	}
	latest, err := e.latestJob(ctx, conn.ConnectionID)
	if err != nil {
		return nil, err
	}
	state := connectionState{ConnectionID: conn.ConnectionID, Status: conn.Status}
	if latest != nil {
		if activeJob(latest.Status) {
			return nil, fmt.Errorf("connection %s has job %d %s, %w: cancel it or wait for it to finish", id, latest.JobID, latest.Status, ErrNotReady)
		}
		state.LatestJobID, state.LatestJob = latest.JobID, latest.Status
	}
	p := &prepared{
		target:       "connection/" + conn.ConnectionID,
		kind:         kindConnection,
		before:       state,
		after:        map[string]string{"job_type": jobType, "job_status": "pending"},
		precondition: precondition(state),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			j, err := e.client.createJob(ctx, conn.ConnectionID, jobType)
			if err != nil {
				return nil, nil, err
			}
			return j, nil, nil
		},
	}
	switch jobType {
	case "sync":
		p.summary = fmt.Sprintf("Start a sync of connection %s", conn.ConnectionID)
		p.warnings = []string{"A sync moves data and uses compute in Airbyte and in the destination."}
	case "clear":
		p.summary = fmt.Sprintf("Clear connection %s: delete its data in the destination and reset its sync state", conn.ConnectionID)
		p.warnings = []string{
			fmt.Sprintf("Deletes the data of all %d streams in the destination. It cannot be undone; the next sync reads everything again, if the source still has it.", len(conn.Configurations.Streams)),
		}
	}
	return p, nil
}

type jobState struct {
	JobID        int64  `json:"job_id"`
	ConnectionID string `json:"connection_id"`
	Status       string `json:"status"`
	JobType      string `json:"job_type"`
}

func (e *engine) cancel(ctx context.Context, id int64) (*prepared, error) {
	j, err := e.client.getJob(ctx, id)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.writable(j.ConnectionID) {
		return nil, fmt.Errorf("job %d belongs to connection %s, which is %w: allow it in tools.connections", id, j.ConnectionID, ErrOutOfScope)
	}
	if _, err := e.connectionInScope(ctx, j.ConnectionID); err != nil {
		return nil, err
	}
	if !activeJob(j.Status) {
		return nil, fmt.Errorf("job %d is %s, %w: only an unfinished job can be cancelled", id, j.Status, ErrNotReady)
	}
	state := jobState{JobID: j.JobID, ConnectionID: j.ConnectionID, Status: j.Status, JobType: j.JobType}
	return &prepared{
		target:       fmt.Sprintf("job/%d", j.JobID),
		kind:         kindJob,
		summary:      fmt.Sprintf("Cancel %s job %d of connection %s", j.JobType, j.JobID, j.ConnectionID),
		before:       state,
		after:        map[string]string{"status": "cancelled"},
		precondition: precondition(state),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			out, err := e.client.cancelJob(ctx, j.JobID)
			if err != nil {
				return nil, nil, err
			}
			return out, nil, nil
		},
	}, nil
}

// setStatus plans moving a connection from one status to another, with the inverse tool as its undo.
func (e *engine) setStatus(ctx context.Context, id, from, to, inverse string) (*prepared, error) {
	conn, err := e.writableConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	if conn.Status != from {
		return nil, fmt.Errorf("connection %s is %s, %w: it must be %s", id, conn.Status, ErrNotReady, from)
	}
	state := connectionState{ConnectionID: conn.ConnectionID, Status: conn.Status}
	verb := "Pause"
	if to == "active" {
		verb = "Resume"
	}
	return &prepared{
		target:       "connection/" + conn.ConnectionID,
		kind:         kindConnection,
		summary:      fmt.Sprintf("%s connection %s: set its status from %s to %s", verb, conn.ConnectionID, from, to),
		before:       map[string]string{"status": from},
		after:        map[string]string{"status": to},
		precondition: precondition(state),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			updated, err := e.client.setConnectionStatus(ctx, conn.ConnectionID, to)
			if err != nil {
				return nil, nil, err
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"connection_id": conn.ConnectionID}}
			return map[string]string{"status": updated.Status}, undo, nil
		},
	}, nil
}

// read runs a read tool.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolGetJob:
		id, _ := req.IntParam("job_id")
		j, err := e.client.getJob(ctx, id)
		if err != nil {
			return nil, err
		}
		if _, err := e.connectionInScope(ctx, j.ConnectionID); err != nil {
			return nil, err
		}
		out, err := json.Marshal(j)
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{Target: fmt.Sprintf("job/%d", j.JobID), TargetKind: kindJob, Summary: fmt.Sprintf("Job %d is %s", j.JobID, j.Status), Output: out}, nil
	case toolListJobs:
		id := req.StringParam("connection_id")
		conn, err := e.connectionInScope(ctx, id)
		if err != nil {
			return nil, err
		}
		limit, _ := req.IntParam("limit")
		jobs, err := e.client.listJobs(ctx, jobFilter{
			ConnectionID: conn.ConnectionID,
			Status:       req.StringParam("status"),
			JobType:      req.StringParam("job_type"),
			OrderBy:      "createdAt|DESC",
			Limit:        int(limit),
		})
		if err != nil {
			return nil, err
		}
		if jobs == nil {
			jobs = []job{}
		}
		out, err := json.Marshal(map[string]any{"connection_id": conn.ConnectionID, "jobs": jobs})
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{Target: "connection/" + conn.ConnectionID, TargetKind: kindConnection, Summary: fmt.Sprintf("%d jobs of connection %s", len(jobs), conn.ConnectionID), Output: out}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}
