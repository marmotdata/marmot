package looker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Target kinds, for policy to scope tools by what they touch.
const (
	kindLook          pluginsdk.TargetKind = "looker/look"
	kindDashboard     pluginsdk.TargetKind = "looker/dashboard"
	kindProject       pluginsdk.TargetKind = "looker/project"
	kindScheduledPlan pluginsdk.TargetKind = "looker/schedule"
)

// Tool names.
const (
	toolRunLook         = "run_look"
	toolContentUsage    = "get_content_usage"
	toolValidateProject = "validate_lookml_project"
	toolSendScheduleNow = "send_schedule_now"
	toolMoveLook        = "move_look"
	toolMoveDashboard   = "move_dashboard"
	contentLook         = "look"
	contentDashboard    = "dashboard"
	defaultRunLookLimit = 50
	maxRunLookLimit     = 500
	maxValidationErrors = 200
	// outputBudget keeps a read's answer under the SDK's cap with room for the envelope.
	outputBudget = pluginsdk.MaxReadOutputBytes - 16<<10
)

var (
	// Looker numbers Looks, user-defined dashboards and schedules, so an ID can only ever name one, never a path.
	lookIDParam = pluginsdk.ToolParam{
		Name: "look_id", Description: "Looker Look ID, as the Look's look_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 32, Pattern: `[0-9]+`,
	}
	dashboardIDParam = pluginsdk.ToolParam{
		Name: "dashboard_id", Description: "Looker dashboard ID, as the dashboard's dashboard_id metadata shows. LookML dashboards are not accepted", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 32, Pattern: `[0-9]+`,
	}
	folderIDParam = pluginsdk.ToolParam{
		Name: "folder_id", Description: "ID of the folder to move it to, as the folder's folder_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9_]+`,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads run a saved Look, return content usage and validate a project's LookML. The writes send one existing schedule now and move one Look or dashboard between shared folders; none creates, edits or deletes content, LookML or schedules.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolRunLook, Version: 1,
			Title:       "Run a saved Look",
			Description: "Runs a saved Look's query as it is saved and returns its rows as JSON, at most the row limit given.",
			Targets:     []pluginsdk.TargetKind{kindLook},
			Params: []pluginsdk.ToolParam{lookIDParam, {
				Name: "limit", Description: "Most rows to return. Defaults to 50", Type: pluginsdk.ParamInt, Min: 1, Max: maxRunLookLimit,
			}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolContentUsage, Version: 1,
			Title:       "Read content usage",
			Description: "Returns how often a Look or dashboard is viewed and favourited and when it was last viewed and changed.",
			Targets:     []pluginsdk.TargetKind{kindLook, kindDashboard},
			Params: []pluginsdk.ToolParam{
				{Name: "content_type", Description: "look or dashboard", Type: pluginsdk.ParamEnum, Required: true, Enum: []string{contentLook, contentDashboard}},
				{Name: "content_id", Description: "The Look's look_id or the dashboard's dashboard_id", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: `[0-9]+`},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolValidateProject, Version: 1,
			Title:       "Validate a LookML project",
			Description: "Runs the LookML validator on a project's production code and returns its errors and warnings. It changes no LookML or content.",
			Targets:     []pluginsdk.TargetKind{kindProject},
			Params: []pluginsdk.ToolParam{{
				Name: "project_id", Description: "LookML project ID, as the project's project_id metadata shows", Type: pluginsdk.ParamString,
				Required: true, MaxLength: 255, Pattern: `[A-Za-z0-9_.-]+`,
			}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSendScheduleNow, Version: 1,
			Title:       "Send a schedule now",
			Description: "Runs an enabled schedule once now and sends its content to every destination it lists, as its own timing would. Refused for a disabled schedule.",
			Targets:     []pluginsdk.TargetKind{kindScheduledPlan},
			Params: []pluginsdk.ToolParam{{
				Name: "scheduled_plan_id", Description: "Looker schedule ID", Type: pluginsdk.ParamString,
				Required: true, MaxLength: 32, Pattern: `[0-9]+`,
			}},
			// A delivery sent to people or a webhook cannot be called back, and running it queries the warehouse.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolMoveLook, Version: 1,
			Title:         "Move a Look to another folder",
			Description:   "Moves a Look from one shared folder to another. Personal and embed folders are refused, either side. Undone by moving it back.",
			Targets:       []pluginsdk.TargetKind{kindLook},
			Params:        []pluginsdk.ToolParam{lookIDParam, folderIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolMoveLook,
		},
		{
			Name: toolMoveDashboard, Version: 1,
			Title:         "Move a dashboard to another folder",
			Description:   "Moves a dashboard from one shared folder to another. Personal and embed folders are refused, either side. Undone by moving it back.",
			Targets:       []pluginsdk.TargetKind{kindDashboard},
			Params:        []pluginsdk.ToolParam{dashboardIDParam, folderIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolMoveDashboard,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// errRefused is a tool that cannot run against the object as it is, such as moving a Look to the folder it is in.
var errRefused = errors.New("refused")

// errStale is returned when the target has moved on since its tool was planned.
var errStale = errors.New("the target has changed since the tool was planned; plan it again")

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

// precondition binds an execution to the state a plan saw: Looker has no version on content or schedules, so it is a digest of the fields the tool depends on.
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

func plan(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolSendScheduleNow:
		return planSendSchedule(ctx, c, req.StringParam("scheduled_plan_id"))
	case toolMoveLook:
		id := req.StringParam("look_id")
		lk, err := c.getLook(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("reading Looker Look %s: %w", id, err)
		}
		if lk.Deleted {
			return nil, refuse("Look %s is in the trash", id)
		}
		return planMove(ctx, c, moveTarget{
			tool: toolMoveLook, kind: kindLook, idParam: "look_id", id: lk.ID,
			label: fmt.Sprintf("Look %q (%s)", lk.Title, lk.ID), folderID: lk.FolderID, updatedAt: lk.UpdatedAt,
			move: func(ctx context.Context, folderID string) (string, error) {
				out, err := c.moveLook(ctx, lk.ID, folderID)
				if err != nil {
					return "", err
				}
				return out.FolderID, nil
			},
		}, req.StringParam("folder_id"))
	case toolMoveDashboard:
		id := req.StringParam("dashboard_id")
		db, err := c.getDashboard(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("reading Looker dashboard %s: %w", id, err)
		}
		if db.Deleted {
			return nil, refuse("dashboard %s is in the trash", id)
		}
		return planMove(ctx, c, moveTarget{
			tool: toolMoveDashboard, kind: kindDashboard, idParam: "dashboard_id", id: db.ID,
			label: fmt.Sprintf("dashboard %q (%s)", db.Title, db.ID), folderID: db.folderID(), updatedAt: db.UpdatedAt,
			move: func(ctx context.Context, folderID string) (string, error) {
				out, err := c.moveDashboard(ctx, db.ID, folderID)
				if err != nil {
					return "", err
				}
				return out.folderID(), nil
			},
		}, req.StringParam("folder_id"))
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func planSendSchedule(ctx context.Context, c *client, id string) (*toolPlan, error) {
	sp, err := c.getScheduledPlan(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Looker schedule %s: %w", id, err)
	}
	label := fmt.Sprintf("Looker schedule %q (%s)", sp.Name, sp.ID)
	if !sp.Enabled {
		return nil, refuse("%s is disabled; enable it in Looker first", label)
	}
	if len(sp.Destinations) == 0 {
		return nil, refuse("%s has no destinations", label)
	}
	// Email addresses are shown so an approver sees who receives the content; other addresses, such as webhook URLs, may carry secrets and are left out.
	var recipients []map[string]string
	for _, dst := range sp.Destinations {
		r := map[string]string{"type": dst.Type, "format": dst.Format}
		if dst.Type == "email" {
			r["address"] = dst.Address
		}
		recipients = append(recipients, r)
	}
	content := map[string]string{"look_id": sp.LookID, "dashboard_id": sp.DashboardID, "lookml_dashboard_id": sp.LookMLDashboardID}
	state := map[string]any{
		"enabled": sp.Enabled, "user_id": sp.UserID, "content": content, "updated_at": sp.UpdatedAt,
		"destinations": sp.Destinations,
	}
	target := "schedule/" + sp.ID
	summary := fmt.Sprintf("Send %s now to %d destinations", label, len(sp.Destinations))
	warnings := []string{"the delivery cannot be called back once sent"}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindScheduledPlan,
			Summary:      summary,
			Before:       raw(map[string]any{"last_run_at": sp.LastRunAt}),
			After:        raw(map[string]any{"run": "now", "content": content, "destinations": recipients}),
			Precondition: precondition(state),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if _, err := c.runScheduledPlanOnce(ctx, sp.ID); err != nil {
				return nil, fmt.Errorf("sending %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindScheduledPlan,
				Summary: fmt.Sprintf("Looker accepted a run of %s", label),
				After:   raw(map[string]any{"destinations": recipients}),
			}, nil
		},
	}, nil
}

type moveTarget struct {
	tool, idParam, id, label, folderID, updatedAt string
	kind                                          pluginsdk.TargetKind
	move                                          func(ctx context.Context, folderID string) (string, error)
}

// sharedFolder refuses personal, embed and root folders: moving content into or out of one would change who can see it in a way a shared folder's own access settings do not show.
func sharedFolder(ctx context.Context, c *client, id, side string) (*folder, error) {
	if id == "" {
		return nil, refuse("the %s folder is unknown", side)
	}
	f, err := c.getFolder(ctx, id)
	if err != nil {
		if isNotFound(err) {
			return nil, refuse("the %s folder %s does not exist, or the API key cannot see it", side, id)
		}
		return nil, fmt.Errorf("reading Looker folder %s: %w", id, err)
	}
	switch {
	case f.IsPersonal || f.IsPersonalDescendant || f.IsUsersRoot:
		return nil, refuse("the %s folder %q is personal", side, f.Name)
	case f.IsEmbed || f.IsEmbedSharedRoot || f.IsEmbedUsersRoot:
		return nil, refuse("the %s folder %q is an embed folder", side, f.Name)
	}
	return f, nil
}

func planMove(ctx context.Context, c *client, t moveTarget, to string) (*toolPlan, error) {
	if t.folderID == to {
		return nil, refuse("%s is already in folder %s", t.label, to)
	}
	from, err := sharedFolder(ctx, c, t.folderID, "current")
	if err != nil {
		return nil, err
	}
	dest, err := sharedFolder(ctx, c, to, "target")
	if err != nil {
		return nil, err
	}
	target := strings.TrimPrefix(string(t.kind), "looker/") + "/" + t.id
	summary := fmt.Sprintf("Move %s from folder %q to folder %q", t.label, from.Name, dest.Name)
	state := map[string]any{"folder_id": t.folderID, "updated_at": t.updatedAt, "to": dest.ID, "to_parent": dest.ParentID}
	before := raw(map[string]any{"folder_id": from.ID, "folder": from.Name})
	after := raw(map[string]any{"folder_id": dest.ID, "folder": dest.Name})
	warnings := []string{"people who can see one folder but not the other gain or lose access to it"}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: t.kind,
			Summary:      summary,
			Before:       before,
			After:        after,
			Diff:         fmt.Sprintf("- folder: %s (%s)\n+ folder: %s (%s)\n", from.Name, from.ID, dest.Name, dest.ID),
			Precondition: precondition(state),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			now, err := t.move(ctx, dest.ID)
			if err != nil {
				return nil, fmt.Errorf("moving %s: %w", t.label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: t.kind,
				Summary: summary,
				Before:  before,
				After:   raw(map[string]any{"folder_id": now, "folder": dest.Name}),
				Undo:    &pluginsdk.ToolRequest{Tool: t.tool, Params: map[string]any{t.idParam: t.id, "folder_id": from.ID}},
			}, nil
		},
	}, nil
}

func execute(ctx context.Context, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolRunLook:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultRunLookLimit
		}
		return runLook(ctx, c, req.StringParam("look_id"), int(limit))
	case toolContentUsage:
		return contentUsage(ctx, c, req.StringParam("content_type"), req.StringParam("content_id"))
	case toolValidateProject:
		return validateProject(ctx, c, req.StringParam("project_id"))
	}

	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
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
	// Looker records changes against the API key's user, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Looker tool")
	return p.apply(ctx)
}

func runLook(ctx context.Context, c *client, id string, limit int) (*pluginsdk.ToolResult, error) {
	body, err := c.runLook(ctx, id, limit)
	if err != nil {
		return nil, fmt.Errorf("running Looker Look %s: %w", id, err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, fmt.Errorf("Looker returned rows for Look %s that are not a JSON array", id)
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	truncated := false
	size := 0
	for i, r := range rows {
		size += len(r) + 1
		if size > outputBudget {
			rows, truncated = rows[:i], true
			break
		}
	}
	out, err := jsonOutput(map[string]any{"look_id": id, "row_count": len(rows), "truncated": truncated, "rows": nonNil(rows)})
	if err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("%d rows of Looker Look %s", len(rows), id)
	var warnings []string
	if truncated {
		warnings = append(warnings, "the rows were cut short to fit the size a read may return; ask for a lower limit")
	}
	return &pluginsdk.ToolResult{
		Target: "look/" + id, TargetKind: kindLook, Summary: summary, Output: out, Warnings: warnings,
		// Rows are warehouse data that anyone with write access to it can shape.
		Untrusted: true,
	}, nil
}

func contentUsage(ctx context.Context, c *client, kind, id string) (*pluginsdk.ToolResult, error) {
	var out map[string]any
	var target string
	var tk pluginsdk.TargetKind
	switch kind {
	case contentLook:
		lk, err := c.getLook(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("reading Looker Look %s: %w", id, err)
		}
		target, tk = "look/"+id, kindLook
		out = map[string]any{
			"content_type": kind, "id": lk.ID, "title": lk.Title, "view_count": lk.ViewCount, "favorite_count": lk.FavoriteCount,
			"last_viewed_at": lk.LastViewedAt, "last_accessed_at": lk.LastAccessedAt, "created_at": lk.CreatedAt, "updated_at": lk.UpdatedAt,
		}
	case contentDashboard:
		db, err := c.getDashboard(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("reading Looker dashboard %s: %w", id, err)
		}
		target, tk = "dashboard/"+id, kindDashboard
		out = map[string]any{
			"content_type": kind, "id": db.ID, "title": db.Title, "view_count": db.ViewCount, "favorite_count": db.FavoriteCount,
			"last_viewed_at": db.LastViewedAt, "last_accessed_at": db.LastAccessedAt, "created_at": db.CreatedAt, "updated_at": db.UpdatedAt,
		}
	default:
		return nil, fmt.Errorf("unknown content type %q", kind)
	}
	data, err := jsonOutput(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: target, TargetKind: tk, Summary: fmt.Sprintf("Usage of Looker %s %s", kind, id), Output: data,
		// Titles are written by Looker users.
		Untrusted: true,
	}, nil
}

func validateProject(ctx context.Context, c *client, id string) (*pluginsdk.ToolResult, error) {
	v, err := c.validateProject(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("validating LookML project %s: %w", id, err)
	}
	errs := nonNil(v.Errors)
	counts := map[string]int{}
	for _, e := range errs {
		counts[orDefault(e.Severity, "unknown")]++
	}
	truncated := len(errs) > maxValidationErrors
	if truncated {
		errs = errs[:maxValidationErrors]
	}
	data, err := jsonOutput(map[string]any{"project_id": id, "counts": counts, "truncated": truncated, "errors": errs})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "project/" + id, TargetKind: kindProject,
		Summary: fmt.Sprintf("LookML validation of project %s found %d problems", id, len(v.Errors)),
		Output:  data,
		// Messages quote LookML that developers write.
		Untrusted: true,
	}, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
