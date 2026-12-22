package census

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the access token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Syncs           []string `json:"syncs,omitempty" description:"IDs of the syncs tools may change. Empty allows none; reads need no entry here"`
	AllowFullResync bool     `json:"allow_full_resync,omitempty" label:"Allow full resyncs" description:"Let trigger_full_resync send every row of a sync's source again. Off by default"`
}

var syncIDPattern = regexp.MustCompile(`^[0-9]{1,18}$`)

func (c *ToolsConfig) validate() error {
	for _, v := range c.Syncs {
		if !syncIDPattern.MatchString(v) {
			return fmt.Errorf("tools.syncs: %q is not a sync ID", v)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(syncID int64) bool {
	return slices.Contains(c.Syncs, id(syncID))
}

// Target kinds, for policy to scope tools by what they change.
const kindSync pluginsdk.TargetKind = "census/sync"

// Tool names.
const (
	toolSyncStatus   = "get_sync_status"
	toolListRuns     = "list_sync_runs"
	toolTriggerSync  = "trigger_sync"
	toolFullResync   = "trigger_full_resync"
	toolPauseSync    = "pause_sync"
	toolUnpauseSync  = "unpause_sync"
	defaultRunsLimit = 10
	maxRunsLimit     = 50
	defaultWindowHrs = 168
	maxWindowHrs     = 720
)

var (
	// syncIDParam takes only digits, so a value can only ever name a sync, never a path.
	syncIDParam = pluginsdk.ToolParam{
		Name: "sync_id", Description: "Census sync ID, as the sync's sync_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 18, Pattern: `[0-9]+`,
	}
	runIDParam = pluginsdk.ToolParam{
		Name: "run_id", Description: "ID of one run of the sync, as trigger_sync returns it", Type: pluginsdk.ParamInt, Min: 1, Max: 1<<53 - 1,
	}
)

// inProgress reports whether a run status means the run has not finished.
func inProgress(st string) bool {
	return st == "working" || st == "queued"
}

// ToolSpecs is the plugin's tool manifest. The reads return a sync's status and recent runs. Each write changes one existing sync through one fixed Census call: none creates, deletes or reconfigures a sync, dataset or destination.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSyncStatus, Version: 1,
			Title:         "Read a sync's status",
			Description:   "Returns a Census sync's status, whether it is paused, its schedule and its latest run, or one of its runs when a run ID is given.",
			Targets:       []pluginsdk.TargetKind{kindSync},
			Params:        []pluginsdk.ToolParam{syncIDParam, runIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolListRuns, Version: 1,
			Title:       "Read a sync's recent runs",
			Description: "Returns a Census sync's most recent runs, newest first, with their status, record counts and errors.",
			Targets:     []pluginsdk.TargetKind{kindSync},
			Params: []pluginsdk.ToolParam{
				syncIDParam,
				{Name: "limit", Description: "How many runs to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxRunsLimit},
				{Name: "within_hours", Description: "Only runs started in this many past hours. Defaults to 168, a week", Type: pluginsdk.ParamInt, Min: 1, Max: maxWindowHrs},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolTriggerSync, Version: 1,
			Title:       "Start a sync run",
			Description: "Starts a run of a Census sync now, as its schedule would, sending only the records that changed since the last run. Refused while the sync is paused or a run is in progress.",
			Targets:     []pluginsdk.TargetKind{kindSync},
			Params:      []pluginsdk.ToolParam{syncIDParam},
			// The run sends the changes the schedule would send anyway, and the sync returns to its schedule afterwards.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolFullResync, Version: 1,
			Title:       "Start a full resync",
			Description: "Starts a full sync, which sends every record of the sync's source to the destination again, ignoring what earlier runs sent. Refused unless tools.allow_full_resync is on, for append syncs, and while the sync is paused or a run is in progress.",
			Targets:     []pluginsdk.TargetKind{kindSync},
			Params:      []pluginsdk.ToolParam{syncIDParam},
			// Every record in the destination is written again, overwriting changes made there since, and the destination's API quota is spent on all records.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolPauseSync, Version: 1,
			Title:         "Pause a sync",
			Description:   "Pauses a Census sync so its schedule and triggers start no runs; unpause_sync undoes it.",
			Targets:       []pluginsdk.TargetKind{kindSync},
			Params:        []pluginsdk.ToolParam{syncIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnpauseSync,
		},
		{
			Name: toolUnpauseSync, Version: 1,
			Title:         "Unpause a sync",
			Description:   "Unpauses a paused Census sync so its schedule and triggers start runs again; pause_sync undoes it.",
			Targets:       []pluginsdk.TargetKind{kindSync},
			Params:        []pluginsdk.ToolParam{syncIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolPauseSync,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errStale is returned when a sync has moved on since its tool was planned.
	errStale = errors.New("the sync has changed since the tool was planned; plan it again")
	// errRefused is a tool that cannot run against the sync as it is, such as pausing one already paused.
	errRefused = errors.New("refused")
	// errOutOfScope is a sync the runner's config does not let tools change.
	errOutOfScope = errors.New("outside the tools scope")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	config, c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, c, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	config, c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, c, config, req)
	return result, wireError(err)
}

func (s *Source) toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig) (*Config, *client, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	return config, s.client(ctx, config), nil
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

func syncTarget(sid int64) string { return "sync/" + id(sid) }

// precondition binds an execution to the state a plan saw: Census has no version on a sync, so it is a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func syncIDOf(req pluginsdk.ToolRequest) (int64, error) {
	v := req.StringParam("sync_id")
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || !syncIDPattern.MatchString(v) {
		return 0, fmt.Errorf("sync_id %q is not a sync ID", v)
	}
	return n, nil
}

// lastRun is the run state a write depends on: the newest run's ID and status, or zero values when the sync has never run.
type lastRun struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

func latest(ctx context.Context, c *client, sid int64) (lastRun, error) {
	runs, err := c.latestRuns(ctx, sid, 1)
	if err != nil {
		return lastRun{}, err
	}
	if len(runs) == 0 {
		return lastRun{}, nil
	}
	return lastRun{ID: runs[0].ID, Status: runs[0].Status}, nil
}

func plan(ctx context.Context, c *client, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	sid, err := syncIDOf(req)
	if err != nil {
		return nil, err
	}
	// The scope is checked before anything is read, so a sync outside it is never touched.
	if !config.Tools.writable(sid) {
		return nil, fmt.Errorf("sync %d is %w: allow it in tools.syncs", sid, errOutOfScope)
	}
	if req.Tool == toolFullResync && !config.Tools.AllowFullResync {
		return nil, fmt.Errorf("a full resync is %w: it needs tools.allow_full_resync in the pipeline's settings", errOutOfScope)
	}
	s, err := c.getSync(ctx, sid)
	if err != nil {
		return nil, fmt.Errorf("reading Census sync %d: %w", sid, err)
	}
	label := fmt.Sprintf("Census sync %q (%d)", s.Label, s.ID)

	switch req.Tool {
	case toolTriggerSync, toolFullResync:
		full := req.Tool == toolFullResync
		if s.Paused {
			return nil, refuse("%s is paused; unpause it first", label)
		}
		if full && s.Operation == "append" {
			return nil, refuse("%s appends records, and Census runs no full sync for append syncs", label)
		}
		last, err := latest(ctx, c, s.ID)
		if err != nil {
			return nil, fmt.Errorf("reading the latest run of %s: %w", label, err)
		}
		if inProgress(last.Status) {
			return nil, refuse("%s has a run in progress (run %d is %s)", label, last.ID, last.Status)
		}
		before := map[string]any{"status": s.Status, "last_run_id": last.ID, "last_run_status": last.Status}
		state := map[string]any{"paused": s.Paused, "operation": s.Operation, "status": s.Status, "last_run": last}
		summary := fmt.Sprintf("Start a run of %s now, sending the records that changed since its last run", label)
		var warnings []string
		if full {
			summary = fmt.Sprintf("Start a full resync of %s, sending every record of its source again", label)
			warnings = []string{"A full resync writes every record again, overwriting changes made in the destination since, and spends the destination's API quota on all records. It cannot be undone."}
		}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: syncTarget(s.ID), TargetKind: kindSync,
				Summary:      summary,
				Before:       raw(before),
				After:        raw(map[string]any{"last_run_status": "queued", "full_sync": full}),
				Precondition: precondition(state),
				Warnings:     warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				runID, err := c.triggerRun(ctx, s.ID, full)
				if err != nil {
					return nil, fmt.Errorf("starting a run of %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: syncTarget(s.ID), TargetKind: kindSync,
					Summary:  fmt.Sprintf("Started run %d of %s", runID, label),
					Before:   raw(before),
					After:    raw(map[string]any{"run_id": runID, "full_sync": full}),
					Warnings: warnings,
				}, nil
			},
		}, nil

	case toolPauseSync, toolUnpauseSync:
		pause := req.Tool == toolPauseSync
		if s.Paused == pause {
			word := "unpaused"
			if pause {
				word = "paused"
			}
			return nil, refuse("%s is already %s", label, word)
		}
		undo, summary := toolUnpauseSync, fmt.Sprintf("Pause %s so its schedule and triggers start no runs", label)
		var warnings []string
		if !pause {
			undo, summary = toolPauseSync, fmt.Sprintf("Unpause %s so its schedule and triggers start runs again", label)
			warnings = []string{"a run may start soon after if the schedule is due"}
		}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: syncTarget(s.ID), TargetKind: kindSync,
				Summary:      summary,
				Before:       raw(map[string]any{"paused": s.Paused}),
				After:        raw(map[string]any{"paused": pause}),
				Diff:         fmt.Sprintf("- paused: %t\n+ paused: %t\n", s.Paused, pause),
				Precondition: precondition(map[string]any{"paused": s.Paused}),
				Warnings:     warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				updated, err := c.setPaused(ctx, s.ID, pause)
				if err != nil {
					return nil, fmt.Errorf("changing %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: syncTarget(s.ID), TargetKind: kindSync,
					Summary: summary,
					Before:  raw(map[string]any{"paused": s.Paused}),
					After:   raw(map[string]any{"paused": updated.Paused}),
					Undo:    &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"sync_id": id(s.ID)}},
				}, nil
			},
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func execute(ctx context.Context, c *client, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolSyncStatus:
		return readStatus(ctx, c, req)
	case toolListRuns:
		return readRuns(ctx, c, req, time.Now())
	}

	// A write: plan again against the sync as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, config, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Census attributes API changes to the token's owner, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Census tool")
	return p.apply(ctx)
}

// runView is a run as the read tools return it.
type runView struct {
	ID                  int64  `json:"id"`
	Status              string `json:"status"`
	CreatedAt           string `json:"created_at,omitempty"`
	CompletedAt         string `json:"completed_at,omitempty"`
	FullSync            bool   `json:"full_sync"`
	Canceled            bool   `json:"canceled"`
	Trigger             string `json:"trigger,omitempty"`
	CurrentStep         string `json:"current_step,omitempty"`
	SourceRecordCount   *int64 `json:"source_record_count,omitempty"`
	SourceRecordUpdates *int64 `json:"source_record_updates,omitempty"`
	SourceRecordDeletes *int64 `json:"source_record_deletes,omitempty"`
	RecordsInvalid      *int64 `json:"records_invalid,omitempty"`
	RecordsProcessed    *int64 `json:"records_processed,omitempty"`
	RecordsUpdated      *int64 `json:"records_updated,omitempty"`
	RecordsFailed       *int64 `json:"records_failed,omitempty"`
	Error               string `json:"error,omitempty"`
	ErrorDetail         string `json:"error_detail,omitempty"`
}

func viewOf(r syncRun) runView {
	v := runView{
		ID: r.ID, Status: r.Status, CreatedAt: r.CreatedAt, FullSync: r.FullSync, Canceled: r.Canceled, CurrentStep: r.CurrentStep,
		SourceRecordCount: r.SourceRecordCount, SourceRecordUpdates: r.SourceRecordUpdates, SourceRecordDeletes: r.SourceRecordDeletes,
		RecordsInvalid: r.RecordsInvalid, RecordsProcessed: r.RecordsProcessed, RecordsUpdated: r.RecordsUpdated, RecordsFailed: r.RecordsFailed,
		Error: r.errorText(),
	}
	if r.CompletedAt != nil {
		v.CompletedAt = *r.CompletedAt
	}
	// Only the short tag: the longer detail names the person who started the run.
	if r.SyncTriggerReason != nil {
		v.Trigger = r.SyncTriggerReason.UITag
	}
	if r.ErrorDetail != nil {
		v.ErrorDetail = clean(*r.ErrorDetail)
	}
	return v
}

func readStatus(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	sid, err := syncIDOf(req)
	if err != nil {
		return nil, err
	}
	s, err := c.getSync(ctx, sid)
	if err != nil {
		return nil, fmt.Errorf("reading Census sync %d: %w", sid, err)
	}
	kind, detail := scheduleOf(s.Mode)
	out := map[string]any{
		"sync_id":       id(s.ID),
		"label":         s.Label,
		"status":        s.Status,
		"paused":        s.Paused,
		"operation":     s.Operation,
		"schedule_type": kind,
		"schedule":      detail,
		"activation_id": s.ActivationID,
	}
	summary := fmt.Sprintf("Census sync %q is %s", s.Label, s.Status)
	if runID, ok := req.IntParam("run_id"); ok {
		run, err := c.getRun(ctx, sid, runID)
		if err != nil {
			return nil, fmt.Errorf("reading run %d of Census sync %d: %w", runID, sid, err)
		}
		if run == nil {
			return nil, status.Errorf(codes.NotFound, "Census sync %d has no run %d", sid, runID)
		}
		out["run"] = viewOf(*run)
		summary = fmt.Sprintf("Run %d of Census sync %q is %s", run.ID, s.Label, run.Status)
	} else {
		runs, err := c.latestRuns(ctx, sid, 1)
		if err != nil {
			return nil, fmt.Errorf("reading the latest run of Census sync %d: %w", sid, err)
		}
		if len(runs) > 0 {
			out["last_run"] = viewOf(runs[0])
		}
	}
	data, err := jsonOutput(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: syncTarget(s.ID), TargetKind: kindSync,
		Summary: summary,
		Output:  data,
		// Run errors carry text from the destination.
		Untrusted: true,
	}, nil
}

func readRuns(ctx context.Context, c *client, req pluginsdk.ToolRequest, now time.Time) (*pluginsdk.ToolResult, error) {
	sid, err := syncIDOf(req)
	if err != nil {
		return nil, err
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultRunsLimit
	}
	hours, ok := req.IntParam("within_hours")
	if !ok {
		hours = defaultWindowHrs
	}
	runs, err := c.latestRuns(ctx, sid, int(limit))
	if err != nil {
		return nil, fmt.Errorf("reading the runs of Census sync %d: %w", sid, err)
	}
	// Census filters runs by nothing but page, so the window is applied here to the newest runs.
	since := now.Add(-time.Duration(hours) * time.Hour)
	views := make([]runView, 0, len(runs))
	for _, r := range runs {
		if t, err := time.Parse(time.RFC3339Nano, r.CreatedAt); err == nil && t.Before(since) {
			continue
		}
		views = append(views, viewOf(r))
	}
	data, err := jsonOutput(map[string]any{"sync_id": id(sid), "runs": views})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: syncTarget(sid), TargetKind: kindSync,
		Summary:   fmt.Sprintf("Last %d runs of Census sync %d", len(views), sid),
		Output:    data,
		Untrusted: true,
	}, nil
}
