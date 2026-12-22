package hightouch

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
	"sort"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the API key itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Syncs           []string `json:"syncs,omitempty" description:"IDs of the syncs tools may change. Empty allows none; reads need no entry here"`
	AllowFullResync bool     `json:"allow_full_resync,omitempty" label:"Allow full resyncs" description:"Let trigger_full_resync send every row of a sync's model again. Off by default"`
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
const kindSync pluginsdk.TargetKind = "hightouch/sync"

// Tool names.
const (
	toolSyncStatus   = "get_sync_status"
	toolListRuns     = "list_sync_runs"
	toolTriggerSync  = "trigger_sync"
	toolFullResync   = "trigger_full_resync"
	toolDisableSync  = "disable_sync"
	toolEnableSync   = "enable_sync"
	defaultRunsLimit = 10
	maxRunsLimit     = 50
	defaultWindowHrs = 168
	maxWindowHrs     = 720
	// maxRunsRead bounds how many runs list_sync_runs reads to find the newest.
	maxRunsRead = 1000
)

var (
	// syncIDParam takes only digits, so a value can only ever name a sync, never a path.
	syncIDParam = pluginsdk.ToolParam{
		Name: "sync_id", Description: "Hightouch sync ID, as the sync's sync_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 18, Pattern: `[0-9]+`,
	}
	runIDParam = pluginsdk.ToolParam{
		Name: "run_id", Description: "ID of one run of the sync, as trigger_sync returns it", Type: pluginsdk.ParamInt, Min: 1, Max: 1<<53 - 1,
	}
)

// inProgress reports whether a sync status means a run has not finished.
func inProgress(st string) bool {
	switch st {
	case "pending", "queued", "querying", "processing", "reporting":
		return true
	}
	return false
}

// ToolSpecs is the plugin's tool manifest. The reads return a sync's status and recent runs. Each write changes one existing sync through one fixed Hightouch call: none creates, deletes or reconfigures a sync, model or destination.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSyncStatus, Version: 1,
			Title:         "Read a sync's status",
			Description:   "Returns a Hightouch sync's status, whether it is disabled, when it last ran and its schedule, and one of its runs when a run ID is given.",
			Targets:       []pluginsdk.TargetKind{kindSync},
			Params:        []pluginsdk.ToolParam{syncIDParam, runIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolListRuns, Version: 1,
			Title:       "Read a sync's recent runs",
			Description: "Returns a Hightouch sync's most recent runs, newest first, with their status, row counts and errors.",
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
			Description: "Starts a run of a Hightouch sync now, as its schedule would, sending only the rows that changed since the last run. Refused while the sync is disabled or a run is in progress.",
			Targets:     []pluginsdk.TargetKind{kindSync},
			Params:      []pluginsdk.ToolParam{syncIDParam},
			// The run sends the changes the schedule would send anyway, and the sync returns to its schedule afterwards.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolFullResync, Version: 1,
			Title:       "Start a full resync",
			Description: "Starts a run that sends every row of the sync's model to the destination again, ignoring what earlier runs sent. Refused unless tools.allow_full_resync is on, and while the sync is disabled or a run is in progress.",
			Targets:     []pluginsdk.TargetKind{kindSync},
			Params:      []pluginsdk.ToolParam{syncIDParam},
			// Every record in the destination is written again, overwriting changes made there since, and the destination's API quota is spent on all rows.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolDisableSync, Version: 1,
			Title:         "Disable a sync",
			Description:   "Disables a Hightouch sync so its schedule starts no runs; enable_sync undoes it.",
			Targets:       []pluginsdk.TargetKind{kindSync},
			Params:        []pluginsdk.ToolParam{syncIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEnableSync,
		},
		{
			Name: toolEnableSync, Version: 1,
			Title:         "Enable a sync",
			Description:   "Enables a disabled Hightouch sync so its schedule starts runs again; disable_sync undoes it.",
			Targets:       []pluginsdk.TargetKind{kindSync},
			Params:        []pluginsdk.ToolParam{syncIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDisableSync,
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
	// errRefused is a tool that cannot run against the sync as it is, such as disabling one already disabled.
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

// precondition binds an execution to the state a plan saw: Hightouch has no version on a sync, so it is a digest of the fields the tool depends on.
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
		return nil, fmt.Errorf("reading Hightouch sync %d: %w", sid, err)
	}
	label := fmt.Sprintf("Hightouch sync %s (%d)", s.Slug, s.ID)

	switch req.Tool {
	case toolTriggerSync, toolFullResync:
		full := req.Tool == toolFullResync
		if s.Disabled {
			return nil, refuse("%s is disabled; enable it first", label)
		}
		if inProgress(s.Status) {
			return nil, refuse("%s has a run in progress (%s)", label, s.Status)
		}
		state := map[string]any{"disabled": s.Disabled, "status": s.Status, "last_run_at": s.lastRun()}
		summary := fmt.Sprintf("Start a run of %s now, sending the rows that changed since its last run", label)
		var warnings []string
		if full {
			summary = fmt.Sprintf("Start a full resync of %s, sending every row of its model again", label)
			warnings = []string{"A full resync writes every record again, overwriting changes made in the destination since, and spends the destination's API quota on all rows. It cannot be undone."}
		}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: syncTarget(s.ID), TargetKind: kindSync,
				Summary:      summary,
				Before:       raw(map[string]any{"status": s.Status, "last_run_at": s.lastRun()}),
				After:        raw(map[string]any{"status": "queued", "full_resync": full}),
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
					Summary:  fmt.Sprintf("Started run %s of %s", runID, label),
					Before:   raw(map[string]any{"status": s.Status, "last_run_at": s.lastRun()}),
					After:    raw(map[string]any{"run_id": runID, "full_resync": full}),
					Warnings: warnings,
				}, nil
			},
		}, nil

	case toolDisableSync, toolEnableSync:
		disable := req.Tool == toolDisableSync
		if s.Disabled == disable {
			word := "enabled"
			if disable {
				word = "disabled"
			}
			return nil, refuse("%s is already %s", label, word)
		}
		undo, summary := toolEnableSync, fmt.Sprintf("Disable %s so its schedule starts no runs", label)
		var warnings []string
		if !disable {
			undo, summary = toolDisableSync, fmt.Sprintf("Enable %s so its schedule starts runs again", label)
			warnings = []string{"a run may start soon after if the schedule is due"}
		}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: syncTarget(s.ID), TargetKind: kindSync,
				Summary:      summary,
				Before:       raw(map[string]any{"disabled": s.Disabled}),
				After:        raw(map[string]any{"disabled": disable}),
				Diff:         fmt.Sprintf("- disabled: %t\n+ disabled: %t\n", s.Disabled, disable),
				Precondition: precondition(map[string]any{"disabled": s.Disabled}),
				Warnings:     warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				updated, err := c.setDisabled(ctx, s.ID, disable)
				if err != nil {
					return nil, fmt.Errorf("changing %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: syncTarget(s.ID), TargetKind: kindSync,
					Summary: summary,
					Before:  raw(map[string]any{"disabled": s.Disabled}),
					After:   raw(map[string]any{"disabled": updated.Disabled}),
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
		return readRuns(ctx, c, req)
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
	// Hightouch attributes API changes to the key's creator, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Hightouch tool")
	return p.apply(ctx)
}

// runView is a run as the read tools return it.
type runView struct {
	ID              int64     `json:"id"`
	Status          string    `json:"status"`
	CreatedAt       string    `json:"created_at,omitempty"`
	StartedAt       string    `json:"started_at,omitempty"`
	FinishedAt      string    `json:"finished_at,omitempty"`
	QuerySize       float64   `json:"query_size"`
	CompletionRatio float64   `json:"completion_ratio"`
	PlannedRows     rowCounts `json:"planned_rows"`
	SuccessfulRows  rowCounts `json:"successful_rows"`
	FailedRows      rowCounts `json:"failed_rows"`
	Error           string    `json:"error,omitempty"`
}

func viewOf(r syncRun) runView {
	v := runView{ID: r.ID, Status: r.Status, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, QuerySize: r.QuerySize, CompletionRatio: r.CompletionRatio, PlannedRows: r.PlannedRows, SuccessfulRows: r.SuccessfulRows, FailedRows: r.FailedRows}
	if r.Error != nil {
		v.Error = clean(*r.Error)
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
		return nil, fmt.Errorf("reading Hightouch sync %d: %w", sid, err)
	}
	kind, detail := scheduleOf(s.Schedule)
	out := map[string]any{
		"sync_id":        id(s.ID),
		"slug":           s.Slug,
		"status":         s.Status,
		"disabled":       s.Disabled,
		"last_run_at":    s.lastRun(),
		"schedule_type":  kind,
		"schedule":       detail,
		"model_id":       id(s.ModelID),
		"destination_id": id(s.DestinationID),
	}
	summary := fmt.Sprintf("Hightouch sync %s is %s", s.Slug, s.Status)
	if runID, ok := req.IntParam("run_id"); ok {
		run, err := c.getRun(ctx, sid, runID)
		if err != nil {
			return nil, fmt.Errorf("reading run %d of Hightouch sync %d: %w", runID, sid, err)
		}
		if run == nil {
			return nil, status.Errorf(codes.NotFound, "Hightouch sync %d has no run %d", sid, runID)
		}
		out["run"] = viewOf(*run)
		summary = fmt.Sprintf("Run %d of Hightouch sync %s is %s", run.ID, s.Slug, run.Status)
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

func readRuns(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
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
	runs, truncated, err := c.recentRuns(ctx, sid, time.Duration(hours)*time.Hour, maxRunsRead)
	if err != nil {
		return nil, fmt.Errorf("reading the runs of Hightouch sync %d: %w", sid, err)
	}
	if len(runs) > int(limit) {
		runs = runs[:limit]
	}
	views := make([]runView, 0, len(runs))
	for _, r := range runs {
		views = append(views, viewOf(r))
	}
	data, err := jsonOutput(map[string]any{"sync_id": id(sid), "runs": views})
	if err != nil {
		return nil, err
	}
	res := &pluginsdk.ToolResult{
		Target: syncTarget(sid), TargetKind: kindSync,
		Summary:   fmt.Sprintf("Last %d runs of Hightouch sync %d", len(views), sid),
		Output:    data,
		Untrusted: true,
	}
	if truncated {
		res.Warnings = []string{fmt.Sprintf("the sync ran more than %d times in the window, so older runs were not read; shorten within_hours", maxRunsRead)}
	}
	return res, nil
}

func sortRunsNewestFirst(runs []syncRun) {
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
}
