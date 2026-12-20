package lightdash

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
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Target kinds, for policy to scope tools by what they touch.
const (
	kindChart     pluginsdk.TargetKind = "lightdash/chart"
	kindDashboard pluginsdk.TargetKind = "lightdash/dashboard"
	kindProject   pluginsdk.TargetKind = "lightdash/project"
	kindScheduler pluginsdk.TargetKind = "lightdash/scheduler"
)

// Tool names.
const (
	toolRunChart        = "run_chart"
	toolValidation      = "get_validation_results"
	toolSendDelivery    = "send_scheduled_delivery"
	toolMoveChart       = "move_chart"
	toolMoveDashboard   = "move_dashboard"
	toolRefreshProject  = "refresh_dbt_project"
	defaultRunChartRows = 50
	maxRunChartRows     = 500
	maxValidationErrors = 200
	// outputBudget keeps a read's answer under the SDK's cap with room for the envelope.
	outputBudget = pluginsdk.MaxReadOutputBytes - 16<<10
	// queryWait bounds how long run_chart waits for Lightdash to finish a query.
	queryWait = 90 * time.Second
	uuidRegex = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
)

// writeTools are the tools that change Lightdash, each allowed only when named in tools.allowed_writes.
var writeTools = []string{toolSendDelivery, toolMoveChart, toolMoveDashboard, toolRefreshProject}

// dbtRefreshable are the dbt connection types Lightdash can compile again from their source: a Git repository, dbt Cloud or a local project directory. Projects deployed from the CLI or a manifest have nothing to pull.
var dbtRefreshable = []string{"github", "gitlab", "bitbucket", "azure_devops", "dbt", "dbt_cloud_ide"}

func uuidParam(name, description string) pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: name, Description: description, Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidRegex}
}

var (
	projectParam   = uuidParam("project_uuid", "Lightdash project UUID, as the asset's project_uuid metadata shows")
	chartParam     = uuidParam("chart_uuid", "Saved chart UUID, as the chart's chart_uuid metadata shows")
	dashboardParam = uuidParam("dashboard_uuid", "Dashboard UUID, as the dashboard's dashboard_uuid metadata shows")
	spaceParam     = uuidParam("space_uuid", "UUID of the space to move it to, as the space's space_uuid metadata shows")
)

// ToolSpecs is the plugin's tool manifest. The reads run a saved chart and return a project's content validation results. The writes send one existing scheduled delivery now, move one chart or dashboard between spaces and refresh a project's dbt project; none creates, edits or deletes content or schedules.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolRunChart, Version: 1,
			Title:       "Run a saved chart",
			Description: "Runs a saved chart's query as it is saved and returns its rows as JSON, at most the row limit given.",
			Targets:     []pluginsdk.TargetKind{kindChart},
			Params: []pluginsdk.ToolParam{projectParam, chartParam, {
				Name: "limit", Description: "Most rows to return. Defaults to 50", Type: pluginsdk.ParamInt, Min: 1, Max: maxRunChartRows,
			}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolValidation, Version: 1,
			Title:         "Read content validation results",
			Description:   "Returns the latest content validation results of a project: charts, dashboards and tables that refer to fields or models that no longer exist.",
			Targets:       []pluginsdk.TargetKind{kindProject},
			Params:        []pluginsdk.ToolParam{projectParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSendDelivery, Version: 1,
			Title:       "Send a scheduled delivery now",
			Description: "Runs an enabled scheduled delivery once now and sends it to every destination it lists, as its own schedule would. Refused for a disabled delivery.",
			Targets:     []pluginsdk.TargetKind{kindScheduler},
			Params:      []pluginsdk.ToolParam{uuidParam("scheduler_uuid", "Scheduled delivery UUID")},
			// A delivery sent to people or a channel cannot be called back, and running it queries the warehouse.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolMoveChart, Version: 1,
			Title:         "Move a chart to another space",
			Description:   "Moves a saved chart to another space in its project. Charts saved inside a dashboard are refused. Undone by moving it back.",
			Targets:       []pluginsdk.TargetKind{kindChart},
			Params:        []pluginsdk.ToolParam{projectParam, chartParam, spaceParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolMoveChart,
		},
		{
			Name: toolMoveDashboard, Version: 1,
			Title:         "Move a dashboard to another space",
			Description:   "Moves a dashboard to another space in its project. Undone by moving it back.",
			Targets:       []pluginsdk.TargetKind{kindDashboard},
			Params:        []pluginsdk.ToolParam{projectParam, dashboardParam, spaceParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolMoveDashboard,
		},
		{
			Name: toolRefreshProject, Version: 1,
			Title:       "Refresh a dbt project",
			Description: "Pulls a project's dbt project from its source and compiles it again, as the Refresh dbt button does. Refused for projects deployed from the CLI.",
			Targets:     []pluginsdk.TargetKind{kindProject},
			Params:      []pluginsdk.ToolParam{projectParam},
			// The explores take whatever the dbt project now holds; the previous compile cannot be restored.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// errRefused is a tool that cannot run against the object as it is, such as moving a chart to the space it is in.
var errRefused = errors.New("refused")

// errStale is returned when the target has moved on since its tool was planned.
var errStale = errors.New("the target has changed since the tool was planned; plan it again")

// errNotAllowed is a write the runner's tools.allowed_writes does not list.
var errNotAllowed = errors.New("this write tool is not in tools.allowed_writes")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(config.Tools.AllowedWrites, req.Tool) {
		return nil, wireError(errNotAllowed)
	}
	p, err := plan(ctx, c, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, config, c, req)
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
	var ae *apiError
	switch {
	case errors.Is(err, errNotAllowed):
		return status.Error(codes.PermissionDenied, err.Error())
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

// precondition binds an execution to the state a plan saw: Lightdash has no version on content or schedules, so it is a digest of the fields the tool depends on.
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
	projectUUID := strings.ToLower(req.StringParam("project_uuid"))
	switch req.Tool {
	case toolSendDelivery:
		return planSendDelivery(ctx, c, strings.ToLower(req.StringParam("scheduler_uuid")))
	case toolRefreshProject:
		return planRefresh(ctx, c, projectUUID)
	case toolMoveChart:
		id := strings.ToLower(req.StringParam("chart_uuid"))
		ch, err := c.getChart(ctx, projectUUID, id)
		if err != nil {
			return nil, fmt.Errorf("reading Lightdash chart %s: %w", id, err)
		}
		if ch.DashboardUUID != "" {
			return nil, refuse("chart %q is saved inside a dashboard and moves with it", ch.Name)
		}
		return planMove(ctx, c, moveTarget{
			tool: toolMoveChart, kind: kindChart, idParam: "chart_uuid", projectUUID: projectUUID, id: ch.UUID,
			label: fmt.Sprintf("chart %q (%s)", ch.Name, ch.UUID), spaceUUID: ch.SpaceUUID, updatedAt: ch.UpdatedAt,
			item: map[string]string{"contentType": "chart", "source": "dbt_explore", "uuid": ch.UUID},
		}, strings.ToLower(req.StringParam("space_uuid")))
	case toolMoveDashboard:
		id := strings.ToLower(req.StringParam("dashboard_uuid"))
		db, err := c.getDashboard(ctx, projectUUID, id)
		if err != nil {
			return nil, fmt.Errorf("reading Lightdash dashboard %s: %w", id, err)
		}
		return planMove(ctx, c, moveTarget{
			tool: toolMoveDashboard, kind: kindDashboard, idParam: "dashboard_uuid", projectUUID: projectUUID, id: db.UUID,
			label: fmt.Sprintf("dashboard %q (%s)", db.Name, db.UUID), spaceUUID: db.SpaceUUID, updatedAt: db.UpdatedAt,
			item: map[string]string{"contentType": "dashboard", "uuid": db.UUID},
		}, strings.ToLower(req.StringParam("space_uuid")))
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func planSendDelivery(ctx context.Context, c *client, id string) (*toolPlan, error) {
	sc, err := c.getScheduler(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Lightdash scheduled delivery %s: %w", id, err)
	}
	label := fmt.Sprintf("scheduled delivery %q (%s)", sc.Name, sc.SchedulerUUID)
	if !sc.Enabled {
		return nil, refuse("%s is disabled; enable it in Lightdash first", label)
	}
	if len(sc.Targets) == 0 {
		return nil, refuse("%s has no destinations", label)
	}
	// Email addresses and Slack channels are shown so an approver sees who receives the content; webhook URLs carry secrets and are left out.
	var recipients []map[string]string
	for _, t := range sc.Targets {
		r := map[string]string{"type": t.kind()}
		switch t.kind() {
		case "email":
			r["address"] = t.Recipient
		case "slack":
			r["channel"] = t.Channel
		}
		recipients = append(recipients, r)
	}
	content := map[string]string{"chart_uuid": sc.SavedChartUUID, "dashboard_uuid": sc.DashboardUUID}
	state := map[string]any{
		"enabled": sc.Enabled, "updated_at": sc.UpdatedAt, "content": content, "format": sc.Format, "targets": sc.Targets,
	}
	target := "scheduler/" + sc.SchedulerUUID
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindScheduler,
			Summary:      fmt.Sprintf("Send %s now to %d destinations", label, len(sc.Targets)),
			Before:       raw(map[string]any{"enabled": sc.Enabled, "cron": sc.Cron}),
			After:        raw(map[string]any{"run": "now", "format": sc.Format, "content": content, "destinations": recipients}),
			Precondition: precondition(state),
			Warnings:     []string{"the delivery cannot be called back once sent"},
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			jobID, err := c.sendScheduler(ctx, sc.SchedulerUUID)
			if err != nil {
				return nil, fmt.Errorf("sending %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindScheduler,
				Summary: fmt.Sprintf("Lightdash queued a run of %s", label),
				After:   raw(map[string]any{"job_id": jobID, "destinations": recipients}),
			}, nil
		},
	}, nil
}

func planRefresh(ctx context.Context, c *client, projectUUID string) (*toolPlan, error) {
	p, err := c.getProject(ctx, projectUUID)
	if err != nil {
		return nil, fmt.Errorf("reading Lightdash project %s: %w", projectUUID, err)
	}
	label := fmt.Sprintf("project %q (%s)", p.Name, p.ProjectUUID)
	dc := p.DBTConnection
	if !slices.Contains(dbtRefreshable, dc.Type) {
		return nil, refuse("%s gets its dbt project from %q, which has nothing to pull; deploy it with the Lightdash CLI", label, orDefault(dc.Type, "none"))
	}
	source := map[string]string{"type": dc.Type}
	setStr := func(k, v string) {
		if v != "" {
			source[k] = v
		}
	}
	setStr("repository", stripCredentials(dc.Repository))
	setStr("branch", dc.Branch)
	setStr("project_sub_path", dc.ProjectSubPath)
	setStr("environment_id", dc.EnvironmentID)
	target := "project/" + p.ProjectUUID
	summary := fmt.Sprintf("Refresh the dbt project of %s from %s", label, dc.Type)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindProject,
			Summary:      summary,
			After:        raw(map[string]any{"refresh": "now", "dbt_source": source}),
			Precondition: precondition(map[string]any{"dbt": source, "dbt_version": p.DBTVersion}),
			Warnings:     []string{"explores change to match the dbt project as it is now, and charts on removed fields stop working"},
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			jobUUID, err := c.refreshProject(ctx, p.ProjectUUID)
			if err != nil {
				return nil, fmt.Errorf("refreshing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindProject,
				Summary: fmt.Sprintf("Lightdash started refreshing %s", label),
				After:   raw(map[string]any{"job_uuid": jobUUID}),
			}, nil
		},
	}, nil
}

type moveTarget struct {
	tool, idParam, projectUUID, id, label, spaceUUID, updatedAt string
	kind                                                        pluginsdk.TargetKind
	item                                                        map[string]string
}

// projectSpace reads a space of the project, refusing one that does not exist there.
func projectSpace(ctx context.Context, c *client, projectUUID, id, side string) (*space, error) {
	if id == "" {
		return nil, refuse("the %s space is unknown", side)
	}
	s, err := c.getSpace(ctx, projectUUID, id)
	if err != nil {
		if isNotFound(err) {
			return nil, refuse("the %s space %s is not in project %s, or the token cannot see it", side, id, projectUUID)
		}
		return nil, fmt.Errorf("reading Lightdash space %s: %w", id, err)
	}
	return s, nil
}

func planMove(ctx context.Context, c *client, t moveTarget, to string) (*toolPlan, error) {
	if strings.EqualFold(t.spaceUUID, to) {
		return nil, refuse("%s is already in space %s", t.label, to)
	}
	from, err := projectSpace(ctx, c, t.projectUUID, t.spaceUUID, "current")
	if err != nil {
		return nil, err
	}
	dest, err := projectSpace(ctx, c, t.projectUUID, to, "target")
	if err != nil {
		return nil, err
	}
	target := strings.TrimPrefix(string(t.kind), "lightdash/") + "/" + t.id
	summary := fmt.Sprintf("Move %s from space %q to space %q", t.label, from.Name, dest.Name)
	state := map[string]any{"space_uuid": t.spaceUUID, "updated_at": t.updatedAt, "to": dest.UUID, "to_parent": dest.ParentSpaceUUID}
	before := raw(map[string]any{"space_uuid": from.UUID, "space": from.Name})
	after := raw(map[string]any{"space_uuid": dest.UUID, "space": dest.Name})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: t.kind,
			Summary:      summary,
			Before:       before,
			After:        after,
			Diff:         fmt.Sprintf("- space: %s (%s)\n+ space: %s (%s)\n", from.Name, from.UUID, dest.Name, dest.UUID),
			Precondition: precondition(state),
			Warnings:     []string{"people who can see one space but not the other gain or lose access to it"},
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := c.moveContent(ctx, t.projectUUID, t.item, dest.UUID); err != nil {
				return nil, fmt.Errorf("moving %s: %w", t.label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: t.kind,
				Summary: summary,
				Before:  before,
				After:   after,
				Undo:    &pluginsdk.ToolRequest{Tool: t.tool, Params: map[string]any{"project_uuid": t.projectUUID, t.idParam: t.id, "space_uuid": from.UUID}},
			}, nil
		},
	}, nil
}

func execute(ctx context.Context, config *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	projectUUID := strings.ToLower(req.StringParam("project_uuid"))
	switch req.Tool {
	case toolRunChart:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultRunChartRows
		}
		return runChart(ctx, c, projectUUID, strings.ToLower(req.StringParam("chart_uuid")), int(limit))
	case toolValidation:
		return validationResults(ctx, c, projectUUID)
	}

	if !slices.Contains(config.Tools.AllowedWrites, req.Tool) {
		return nil, errNotAllowed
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
	// Lightdash records changes against the token's user, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Lightdash tool")
	return p.apply(ctx)
}

func runChart(ctx context.Context, c *client, projectUUID, chartUUID string, limit int) (*pluginsdk.ToolResult, error) {
	queryUUID, err := c.executeChart(ctx, projectUUID, chartUUID, limit)
	if err != nil {
		return nil, fmt.Errorf("running Lightdash chart %s: %w", chartUUID, err)
	}
	deadline := time.Now().Add(queryWait)
	var page *queryPage
	for wait := 250 * time.Millisecond; ; wait = min(wait*2, 5*time.Second) {
		page, err = c.queryResults(ctx, projectUUID, queryUUID, limit)
		if err != nil {
			return nil, fmt.Errorf("reading results of Lightdash chart %s: %w", chartUUID, err)
		}
		switch page.Status {
		case "ready":
		case "error", "expired", "cancelled":
			return nil, fmt.Errorf("Lightdash query for chart %s ended %s: %s", chartUUID, page.Status, page.Error)
		default:
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("Lightdash query for chart %s did not finish within %s", chartUUID, queryWait)
			}
			if err := c.sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}
		break
	}

	rows := make([]map[string]json.RawMessage, 0, len(page.Rows))
	for _, r := range page.Rows {
		row := make(map[string]json.RawMessage, len(r))
		for k, cell := range r {
			row[k] = orNull(cell.Value.Raw)
		}
		rows = append(rows, row)
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	truncated := false
	size := 0
	for i, r := range rows {
		data, _ := json.Marshal(r)
		size += len(data) + 1
		if size > outputBudget {
			rows, truncated = rows[:i], true
			break
		}
	}
	out, err := jsonOutput(map[string]any{"chart_uuid": chartUUID, "row_count": len(rows), "truncated": truncated, "rows": rows})
	if err != nil {
		return nil, err
	}
	var warnings []string
	if truncated {
		warnings = append(warnings, "the rows were cut short to fit the size a read may return; ask for a lower limit")
	}
	return &pluginsdk.ToolResult{
		Target: "chart/" + chartUUID, TargetKind: kindChart,
		Summary: fmt.Sprintf("%d rows of Lightdash chart %s", len(rows), chartUUID), Output: out, Warnings: warnings,
		// Rows are warehouse data that anyone with write access to it can shape.
		Untrusted: true,
	}, nil
}

func orNull(v json.RawMessage) json.RawMessage {
	if len(v) == 0 {
		return json.RawMessage("null")
	}
	return v
}

func validationResults(ctx context.Context, c *client, projectUUID string) (*pluginsdk.ToolResult, error) {
	errs, err := c.validationResults(ctx, projectUUID)
	if err != nil {
		return nil, fmt.Errorf("reading validation results of Lightdash project %s: %w", projectUUID, err)
	}
	errs = nonNil(errs)
	counts := map[string]int{}
	for _, e := range errs {
		counts[orDefault(e.Source, "unknown")]++
	}
	total := len(errs)
	truncated := total > maxValidationErrors
	if truncated {
		errs = errs[:maxValidationErrors]
	}
	data, err := jsonOutput(map[string]any{"project_uuid": projectUUID, "counts": counts, "truncated": truncated, "errors": errs})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "project/" + projectUUID, TargetKind: kindProject,
		Summary: fmt.Sprintf("Content validation of Lightdash project %s lists %d problems", projectUUID, total),
		Output:  data,
		// Names and messages quote content and dbt code that users write.
		Untrusted: true,
	}, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
