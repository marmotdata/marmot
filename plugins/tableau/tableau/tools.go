package tableau

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the signed-in user may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Projects []string `json:"projects,omitempty" description:"Projects, by name or id, whose workbooks and data sources tools may change. Empty allows none; reads need no entry here"`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, p := range c.Projects {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("tools.projects: an entry is empty")
		}
	}
	return nil
}

func (c *ToolsConfig) writable(p reference) bool {
	return slices.Contains(c.Projects, p.ID) || (p.Name != "" && slices.Contains(c.Projects, p.Name))
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindWorkbook   pluginsdk.TargetKind = "tableau/workbook"
	kindDatasource pluginsdk.TargetKind = "tableau/datasource"
	kindJob        pluginsdk.TargetKind = "tableau/job"
)

// Tool names.
const (
	toolRefreshExtract      = "refresh_extract"
	toolCancelJob           = "cancel_job"
	toolAddWorkbookTag      = "add_workbook_tag"
	toolRemoveWorkbookTag   = "remove_workbook_tag"
	toolListRefreshJobs     = "list_extract_refresh_jobs"
	toolGetJob              = "get_job"
	toolGetRefreshSchedules = "get_extract_refresh_tasks"
)

// luidPattern is the shape of a Tableau REST id.
const luidPattern = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

var (
	contentTypeParam = pluginsdk.ToolParam{
		Name: "content_type", Description: "Whether content_id is a workbook or a published data source", Type: pluginsdk.ParamEnum,
		Required: true, Enum: []string{"workbook", "datasource"},
	}
	contentIDParam = pluginsdk.ToolParam{
		Name: "content_id", Description: "REST API id (LUID) of the workbook or data source, the luid metadata of its asset", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 36, Pattern: luidPattern,
	}
	jobIDParam = pluginsdk.ToolParam{
		Name: "job_id", Description: "REST API id of the job", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: luidPattern,
	}
	workbookIDParam = pluginsdk.ToolParam{
		Name: "workbook_id", Description: "REST API id (LUID) of the workbook, the luid metadata of its asset", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 36, Pattern: luidPattern,
	}
	tagParam = pluginsdk.ToolParam{
		Name: "tag", Description: "Tag label: letters, digits, spaces, dots, colons, underscores and hyphens", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 100, Pattern: `[A-Za-z0-9][A-Za-z0-9 ._:-]*`,
	}
)

// jobStatuses are the statuses the job list can be filtered by.
var jobStatuses = []string{"Failed", "Success", "Cancelled", "InProgress", "Pending"}

// ToolSpecs is the plugin's tool manifest. The writes start an extract refresh, cancel a refresh job and add or remove a workbook tag, only on content in the runner's tools.projects. None deletes, moves or republishes content or changes permissions. The reads list refresh jobs and tasks and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolRefreshExtract,
			Version:     1,
			Title:       "Refresh an extract now",
			Description: "Starts a full extract refresh of a workbook or published data source now and returns the job it queued. The extract's previous data is replaced when the job finishes and cannot be restored; the job uses the site's backgrounder capacity.",
			Targets:     []pluginsdk.TargetKind{kindWorkbook, kindDatasource},
			Params:      []pluginsdk.ToolParam{contentTypeParam, contentIDParam},
			// The refresh replaces the extract's data, which no tool can put back, and spends backgrounder time.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolCancelJob,
			Version:     1,
			Title:       "Cancel an extract refresh job",
			Description: "Cancels an extract refresh job that has not finished. The extract keeps the data it had before the job started.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params:      []pluginsdk.ToolParam{jobIDParam},
			// A cancelled job cannot be resumed, only started again from the beginning.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolAddWorkbookTag,
			Version:       1,
			Title:         "Tag a workbook",
			Description:   "Adds a tag to a workbook. Undone by removing the tag.",
			Targets:       []pluginsdk.TargetKind{kindWorkbook},
			Params:        []pluginsdk.ToolParam{workbookIDParam, tagParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveWorkbookTag,
		},
		{
			Name:          toolRemoveWorkbookTag,
			Version:       1,
			Title:         "Remove a workbook tag",
			Description:   "Removes a tag from a workbook. Undone by adding the tag again.",
			Targets:       []pluginsdk.TargetKind{kindWorkbook},
			Params:        []pluginsdk.ToolParam{workbookIDParam, tagParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddWorkbookTag,
		},
		{
			Name:        toolListRefreshJobs,
			Version:     1,
			Title:       "List extract refresh jobs",
			Description: "Lists the site's most recent extract refresh jobs, newest first, with their status, times and the content they refreshed.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				{Name: "status", Description: "Only jobs in this status", Type: pluginsdk.ParamEnum, Enum: jobStatuses},
				{Name: "limit", Description: "Most jobs to return, 20 by default", Type: pluginsdk.ParamInt, Min: 1, Max: 100},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolGetJob,
			Version:       1,
			Title:         "Get a job",
			Description:   "Returns one job's type, progress, times, finish code and notes, such as the error of a failed extract refresh.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{jobIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolGetRefreshSchedules,
			Version:       1,
			Title:         "Get extract refresh tasks",
			Description:   "Returns the scheduled extract refreshes of a workbook or data source, with their schedule, next run and how many runs in a row have failed.",
			Targets:       []pluginsdk.TargetKind{kindWorkbook, kindDatasource},
			Params:        []pluginsdk.ToolParam{contentTypeParam, contentIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	e, err := newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	defer e.client.signOut(ctx)
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// ExecuteTool runs a read, or a write only while its target is in the state its plan saw. Tableau has no conditional writes, so the check is a fresh read just before the write.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	e, err := newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	defer e.client.signOut(ctx)
	if spec.ReadOnly() {
		result, err := e.read(ctx, req)
		return result, wireError(err)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	if p.precondition != req.Precondition {
		return nil, wireError(fmt.Errorf("%s %w", p.target, ErrStale))
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, wireError(err)
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for content in a project the runner's tools.projects does not list.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNothingToDo refuses a write that would change nothing, such as a tag the workbook already has.
	ErrNothingToDo = errors.New("nothing to change")
	// ErrNotRefresh refuses to cancel a job that is not an extract refresh, or one that has finished.
	ErrNotRefresh = errors.New("not a running extract refresh job")
)

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNothingToDo), errors.Is(err, ErrNotRefresh):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	var ae *apiError
	if errors.As(err, &ae) {
		switch ae.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return status.Error(codes.PermissionDenied, err.Error())
		case http.StatusNotFound:
			return status.Error(codes.NotFound, err.Error())
		case http.StatusConflict:
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

// engine runs tools against one signed-in session.
type engine struct {
	client *client
	config *Config
}

func newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newClient(config, 60*time.Second)
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c.withOrigin(origin)
	if err := c.signIn(ctx, config); err != nil {
		return nil, err
	}
	return &engine{client: c, config: config}, nil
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
	// run makes the change; only ExecuteTool calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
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

// precondition hashes the state a plan looked at into a token.
func precondition(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func collection(contentType string) (string, pluginsdk.TargetKind) {
	if contentType == "workbook" {
		return "workbooks", kindWorkbook
	}
	return "datasources", kindDatasource
}

// writableContent reads a workbook or data source and refuses it unless its project is in tools.projects.
func (e *engine) writableContent(ctx context.Context, coll, id string) (*content, error) {
	item, err := e.client.getContent(ctx, coll, id)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.writable(item.Project) {
		return nil, fmt.Errorf("%s %q is in project %q, %w", strings.TrimSuffix(coll, "s"), item.Name, item.Project.Name, ErrOutOfScope)
	}
	return item, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolRefreshExtract:
		return e.prepareRefresh(ctx, req)
	case toolCancelJob:
		return e.prepareCancel(ctx, req)
	case toolAddWorkbookTag, toolRemoveWorkbookTag:
		return e.prepareTag(ctx, req)
	}
	return nil, fmt.Errorf("tool %q is not a write", req.Tool)
}

type contentState struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Project   string `json:"project"`
	UpdatedAt string `json:"updated_at"`
}

func (e *engine) prepareRefresh(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	coll, kind := collection(req.StringParam("content_type"))
	id := req.StringParam("content_id")
	item, err := e.writableContent(ctx, coll, id)
	if err != nil {
		return nil, err
	}
	state := contentState{ID: item.ID, Name: item.Name, Project: item.Project.Name, UpdatedAt: item.UpdatedAt}
	p := &prepared{
		target:       strings.TrimSuffix(coll, "s") + "/" + item.ID,
		kind:         kind,
		summary:      fmt.Sprintf("Refresh the extract of %q in project %q now", item.Name, item.Project.Name),
		before:       state,
		after:        map[string]any{"refresh": "queued"},
		precondition: precondition(req.Tool, item.ID, item.UpdatedAt, item.Project.ID),
	}
	if running, err := e.client.refreshJobs(ctx, "InProgress", 100); err == nil {
		for _, j := range running {
			if j.Title == item.Name {
				p.warnings = append(p.warnings, fmt.Sprintf("an extract refresh of %q is already running (job %s)", item.Name, j.ID))
				break
			}
		}
	} else {
		return nil, fmt.Errorf("listing running refresh jobs: %w", err)
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		j, err := e.client.refresh(ctx, coll, item.ID)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"job_id": j.ID, "job_type": j.Type, "created_at": j.CreatedAt}, nil, nil
	}
	return p, nil
}

type jobState struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Progress  string `json:"progress,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	Content   string `json:"content,omitempty"`
}

func (e *engine) prepareCancel(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	j, err := e.client.getJob(ctx, req.StringParam("job_id"))
	if err != nil {
		return nil, err
	}
	if j.CompletedAt != "" || j.ExtractRefreshJob == nil || !strings.Contains(strings.ToLower(j.Type), "extract") {
		return nil, fmt.Errorf("job %s (%s) is %w", j.ID, j.Type, ErrNotRefresh)
	}
	coll, ref := "datasources", j.ExtractRefreshJob.Datasource
	if ref == nil || ref.ID == "" {
		coll, ref = "workbooks", j.ExtractRefreshJob.Workbook
	}
	if ref == nil || ref.ID == "" {
		return nil, fmt.Errorf("job %s names no workbook or data source, so its project cannot be checked: %w", j.ID, ErrOutOfScope)
	}
	item, err := e.writableContent(ctx, coll, ref.ID)
	if err != nil {
		return nil, err
	}
	state := jobState{ID: j.ID, Type: j.Type, Progress: j.Progress, CreatedAt: j.CreatedAt, StartedAt: j.StartedAt, Content: item.Name}
	return &prepared{
		target:  "job/" + j.ID,
		kind:    kindJob,
		summary: fmt.Sprintf("Cancel the extract refresh of %q (job %s)", item.Name, j.ID),
		before:  state,
		after:   map[string]any{"status": "Cancelled"},
		// Progress moves while the job runs, so it is left out: the job must only still be the same unfinished job.
		precondition: precondition(req.Tool, j.ID, j.CreatedAt, "unfinished"),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			if err := e.client.cancelJob(ctx, j.ID); err != nil {
				return nil, nil, err
			}
			return map[string]any{"status": "Cancelled"}, nil, nil
		},
	}, nil
}

func (e *engine) prepareTag(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	add := req.Tool == toolAddWorkbookTag
	tag := req.StringParam("tag")
	item, err := e.writableContent(ctx, "workbooks", req.StringParam("workbook_id"))
	if err != nil {
		return nil, err
	}
	tags := item.tagLabels()
	sort.Strings(tags)
	has := slices.ContainsFunc(tags, func(t string) bool { return strings.EqualFold(t, tag) })
	switch {
	case add && has:
		return nil, fmt.Errorf("workbook %q already has tag %q: %w", item.Name, tag, ErrNothingToDo)
	case !add && !has:
		return nil, fmt.Errorf("workbook %q has no tag %q: %w", item.Name, tag, ErrNothingToDo)
	}
	after := slices.Clone(tags)
	verb, inverse := "Add", toolRemoveWorkbookTag
	if add {
		after = append(after, tag)
		sort.Strings(after)
	} else {
		after = slices.DeleteFunc(after, func(t string) bool { return strings.EqualFold(t, tag) })
		verb, inverse = "Remove", toolAddWorkbookTag
	}
	return &prepared{
		target:       "workbook/" + item.ID,
		kind:         kindWorkbook,
		summary:      fmt.Sprintf("%s tag %q on workbook %q", verb, tag, item.Name),
		before:       map[string]any{"tags": tags},
		after:        map[string]any{"tags": after},
		precondition: precondition(append([]string{req.Tool, item.ID}, tags...)...),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var err error
			if add {
				err = e.client.addWorkbookTag(ctx, item.ID, tag)
			} else {
				err = e.client.removeWorkbookTag(ctx, item.ID, tag)
			}
			if err != nil {
				return nil, nil, err
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"workbook_id": item.ID, "tag": tag}}
			return map[string]any{"tags": after}, undo, nil
		},
	}, nil
}

// read runs a read tool. Job titles, notes and schedule names are text people on the site can write, so the result is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		output any
		target string
		kind   pluginsdk.TargetKind
	)
	switch req.Tool {
	case toolListRefreshJobs:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = 20
		}
		jobs, err := e.client.refreshJobs(ctx, req.StringParam("status"), int(limit))
		if err != nil {
			return nil, err
		}
		if jobs == nil {
			jobs = []backgroundJob{}
		}
		output, target, kind = map[string]any{"jobs": jobs}, "site/"+e.client.siteID, kindJob
	case toolGetJob:
		j, err := e.client.getJob(ctx, req.StringParam("job_id"))
		if err != nil {
			return nil, err
		}
		output, target, kind = j, "job/"+j.ID, kindJob
	case toolGetRefreshSchedules:
		coll, k := collection(req.StringParam("content_type"))
		id := req.StringParam("content_id")
		tasks, err := e.client.extractRefreshTasks(ctx)
		if err != nil {
			return nil, err
		}
		matched := []extractRefreshTask{}
		for _, t := range tasks {
			ref := t.Datasource
			if coll == "workbooks" {
				ref = t.Workbook
			}
			if ref != nil && strings.EqualFold(ref.ID, id) {
				matched = append(matched, t)
			}
		}
		output, target, kind = map[string]any{"tasks": matched}, strings.TrimSuffix(coll, "s")+"/"+id, k
	default:
		return nil, fmt.Errorf("tool %q is not a read", req.Tool)
	}
	data, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: data, Untrusted: true}, nil
}
