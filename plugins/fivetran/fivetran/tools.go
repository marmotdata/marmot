package fivetran

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Target kinds, for policy to scope tools by what they change.
const (
	kindConnection pluginsdk.TargetKind = "fivetran/connection"
	kindTable      pluginsdk.TargetKind = "fivetran/table"
)

// Tool names.
const (
	toolConnectionStatus = "get_connection_status"
	toolSyncHistory      = "list_sync_history"
	toolTriggerSync      = "trigger_sync"
	toolPause            = "pause_connection"
	toolResume           = "resume_connection"
	toolResyncTable      = "resync_table"
)

const (
	defaultHistoryLimit = 10
	maxHistoryLimit     = 50
)

var (
	// connectionIDParam takes Fivetran's own ID shape, so a value can only ever name a connection, never a path.
	connectionIDParam = pluginsdk.ToolParam{
		Name: "connection_id", Description: "Fivetran connection ID, as the connection's connection_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9_]+`,
	}
	schemaParam = pluginsdk.ToolParam{
		Name: "schema", Description: "Source schema of the table, as the destination table's source_schema metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256,
	}
	tableParam = pluginsdk.ToolParam{
		Name: "table", Description: "Source table of the table, as the destination table's source_table metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return a connection's status and recent syncs. Each write changes one existing connection through one fixed Fivetran call: none creates, deletes or reconfigures a connection, changes a schema config or forces a running sync to restart.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolConnectionStatus, Version: 1,
			Title:         "Read a connection's status",
			Description:   "Returns a Fivetran connection's setup and sync state, when it last succeeded and failed, and its open tasks and warnings.",
			Targets:       []pluginsdk.TargetKind{kindConnection},
			Params:        []pluginsdk.ToolParam{connectionIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSyncHistory, Version: 1,
			Title:         "Read a connection's sync history",
			Description:   "Returns a Fivetran connection's most recent syncs, newest first, with how each ended and why.",
			Targets:       []pluginsdk.TargetKind{kindConnection},
			Params:        []pluginsdk.ToolParam{connectionIDParam, {Name: "limit", Description: "How many syncs to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHistoryLimit}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolTriggerSync, Version: 1,
			Title:       "Start a sync",
			Description: "Starts a sync of a Fivetran connection now, as its schedule would. Refused while the connection is paused or already syncing.",
			Targets:     []pluginsdk.TargetKind{kindConnection},
			Params:      []pluginsdk.ToolParam{connectionIDParam},
			// The sync moves data the schedule would move anyway, and the connection returns to its schedule afterwards.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolPause, Version: 1,
			Title:         "Pause a connection",
			Description:   "Pauses a Fivetran connection so it starts no syncs until resumed. Undone by resuming it.",
			Targets:       []pluginsdk.TargetKind{kindConnection},
			Params:        []pluginsdk.ToolParam{connectionIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolResume,
		},
		{
			Name: toolResume, Version: 1,
			Title:         "Resume a connection",
			Description:   "Resumes a paused Fivetran connection so it syncs on its schedule again. Undone by pausing it.",
			Targets:       []pluginsdk.TargetKind{kindConnection},
			Params:        []pluginsdk.ToolParam{connectionIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolPause,
		},
		{
			Name: toolResyncTable, Version: 1,
			Title:       "Re-sync a table",
			Description: "Re-imports all of one table's data from the source on the connection's next sync. Refused for tables in history mode, whose history a re-sync would replace.",
			Targets:     []pluginsdk.TargetKind{kindTable},
			Params:      []pluginsdk.ToolParam{connectionIDParam, schemaParam, tableParam},
			// A historical re-sync cannot be taken back, reloads the whole table and counts towards Fivetran usage.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// errRefused is a tool that cannot run against the connection as it is, such as pausing one already paused.
var errRefused = errors.New("refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, c, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, c, req)
	return result, wireError(err)
}

func (s *Source) toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig) (*client, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	return s.client(ctx, config), nil
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var ae *apiError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

func connectionTarget(id string) string { return "connection/" + id }

// precondition binds an execution to the state a plan saw: Fivetran has no version on a connection, so it is a digest of the fields the tool depends on.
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

// syncState is what trigger_sync looks at: a connection paused or already syncing does not start one, and a sync that ended since the plan means it is stale.
func syncState(conn *connection) map[string]any {
	return map[string]any{"paused": conn.Paused, "sync_state": conn.Status.SyncState, "succeeded_at": conn.SucceededAt, "failed_at": conn.FailedAt}
}

func plan(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*toolPlan, error) {
	id := req.StringParam("connection_id")
	conn, err := c.getConnection(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Fivetran connection %s: %w", id, err)
	}
	label := fmt.Sprintf("Fivetran connection %s (%s)", conn.Schema, conn.ID)

	switch req.Tool {
	case toolTriggerSync:
		if conn.Paused {
			return nil, refuse("%s is paused; resume it first", label)
		}
		if conn.Status.SyncState == "syncing" {
			return nil, refuse("%s is already syncing", label)
		}
		state := syncState(conn)
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: connectionTarget(conn.ID), TargetKind: kindConnection,
				Summary:      fmt.Sprintf("Start a sync of %s now", label),
				Before:       raw(map[string]any{"sync_state": conn.Status.SyncState}),
				After:        raw(map[string]any{"sync_state": "syncing"}),
				Precondition: precondition(state),
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				result, err := c.triggerSync(ctx, conn.ID)
				if err != nil {
					return nil, fmt.Errorf("starting a sync of %s: %w", label, err)
				}
				out := &pluginsdk.ToolResult{
					Target: connectionTarget(conn.ID), TargetKind: kindConnection,
					Summary: fmt.Sprintf("Fivetran answered %s to a sync of %s", result, label),
					Before:  raw(map[string]any{"sync_state": conn.Status.SyncState}),
					After:   raw(map[string]any{"result": result}),
				}
				if result != "STARTED" {
					out.Warnings = append(out.Warnings, fmt.Sprintf("Fivetran did not start the sync: %s", result))
				}
				return out, nil
			},
		}, nil

	case toolPause, toolResume:
		pause := req.Tool == toolPause
		if conn.Paused == pause {
			word := "running"
			if pause {
				word = "paused"
			}
			return nil, refuse("%s is already %s", label, word)
		}
		undo := toolResume
		summary := fmt.Sprintf("Pause %s so it starts no syncs", label)
		var warnings []string
		if !pause {
			undo = toolPause
			summary = fmt.Sprintf("Resume %s", label)
			warnings = []string{"a sync may start straight away if one was due while the connection was paused"}
		}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: connectionTarget(conn.ID), TargetKind: kindConnection,
				Summary:      summary,
				Before:       raw(map[string]any{"paused": conn.Paused}),
				After:        raw(map[string]any{"paused": pause}),
				Diff:         fmt.Sprintf("- paused: %t\n+ paused: %t\n", conn.Paused, pause),
				Precondition: precondition(map[string]any{"paused": conn.Paused}),
				Warnings:     warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				updated, err := c.setPaused(ctx, conn.ID, pause)
				if err != nil {
					return nil, fmt.Errorf("changing %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: connectionTarget(conn.ID), TargetKind: kindConnection,
					Summary: summary,
					Before:  raw(map[string]any{"paused": conn.Paused}),
					After:   raw(map[string]any{"paused": updated.Paused}),
					Undo:    &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"connection_id": conn.ID}},
				}, nil
			},
		}, nil

	case toolResyncTable:
		schemaName, tableName := req.StringParam("schema"), req.StringParam("table")
		schemas, err := c.getSchemas(ctx, conn.ID)
		if err != nil {
			return nil, fmt.Errorf("reading the schema config of %s: %w", label, err)
		}
		sc, ok := schemas.Schemas[schemaName]
		if !ok {
			return nil, refuse("%s has no schema %q", label, schemaName)
		}
		tc, ok := sc.Tables[tableName]
		if !ok {
			return nil, refuse("%s has no table %q in schema %q", label, tableName, schemaName)
		}
		if !sc.Enabled || !tc.Enabled {
			return nil, refuse("%s does not sync %s.%s", label, schemaName, tableName)
		}
		if tc.SyncMode == "HISTORY" {
			return nil, refuse("%s.%s is in history mode, and a re-sync would replace the history Fivetran has kept", schemaName, tableName)
		}
		target := fmt.Sprintf("table/%s/%s.%s", conn.ID, schemaName, tableName)
		dest := fmt.Sprintf("%s.%s", orDefault(sc.NameInDestination, schemaName), orDefault(tc.NameInDestination, tableName))
		state := map[string]any{"paused": conn.Paused, "sync_state": conn.Status.SyncState, "enabled": tc.Enabled, "sync_mode": tc.SyncMode, "destination": dest}
		var warnings []string
		if conn.Paused {
			warnings = append(warnings, "the connection is paused, so the re-sync waits until it is resumed")
		}
		summary := fmt.Sprintf("Re-import all of %s.%s into %s on the next sync of %s", schemaName, tableName, dest, label)
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindTable,
				Summary:      summary,
				Before:       raw(map[string]any{"sync_mode": tc.SyncMode}),
				After:        raw(map[string]any{"resync": "scheduled"}),
				Precondition: precondition(state),
				Warnings:     warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				if err := c.resyncTable(ctx, conn.ID, schemaName, tableName); err != nil {
					return nil, fmt.Errorf("re-syncing %s.%s of %s: %w", schemaName, tableName, label, err)
				}
				return &pluginsdk.ToolResult{Target: target, TargetKind: kindTable, Summary: summary, Warnings: warnings}, nil
			},
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func execute(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolConnectionStatus:
		return readStatus(ctx, c, req.StringParam("connection_id"))
	case toolSyncHistory:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultHistoryLimit
		}
		return readHistory(ctx, c, req.StringParam("connection_id"), int(limit))
	}

	// A write: plan again against the connection as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Fivetran has nowhere to record who made a change, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Fivetran tool")
	return p.apply(ctx)
}

func readStatus(ctx context.Context, c *client, id string) (*pluginsdk.ToolResult, error) {
	conn, err := c.getConnection(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Fivetran connection %s: %w", id, err)
	}
	out, err := jsonOutput(map[string]any{
		"connection_id":      conn.ID,
		"service":            conn.Service,
		"schema":             conn.Schema,
		"destination_id":     conn.GroupID,
		"paused":             conn.Paused,
		"setup_state":        conn.Status.SetupState,
		"sync_state":         conn.Status.SyncState,
		"update_state":       conn.Status.UpdateState,
		"is_historical_sync": conn.Status.IsHistoricalSync,
		"succeeded_at":       conn.SucceededAt,
		"failed_at":          conn.FailedAt,
		"rescheduled_for":    conn.Status.RescheduledFor,
		"tasks":              nonNil(conn.Status.Tasks),
		"warnings":           nonNil(conn.Status.Warnings),
	})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: connectionTarget(conn.ID), TargetKind: kindConnection,
		Summary: fmt.Sprintf("Status of Fivetran connection %s", conn.Schema),
		Output:  out,
		// Task and warning messages carry text from the source system.
		Untrusted: true,
	}, nil
}

func readHistory(ctx context.Context, c *client, id string, limit int) (*pluginsdk.ToolResult, error) {
	runs, err := c.syncHistory(ctx, id, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the sync history of Fivetran connection %s: %w", id, err)
	}
	if len(runs) > limit {
		runs = runs[:limit]
	}
	out, err := jsonOutput(map[string]any{"connection_id": id, "syncs": nonNil(runs)})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: connectionTarget(id), TargetKind: kindConnection,
		Summary:   fmt.Sprintf("Last %d syncs of Fivetran connection %s", len(runs), id),
		Output:    out,
		Untrusted: true,
	}, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
