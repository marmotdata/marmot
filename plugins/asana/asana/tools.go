package asana

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Projects []string `json:"projects,omitempty" label:"Projects tools may change" description:"IDs of the projects whose tasks tools may create, comment on, complete and move. Empty allows no changes; reading tasks needs no entry here."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range c.Projects {
		if !gidPattern.MatchString(id) {
			return fmt.Errorf("tools.projects: %q is not an Asana project ID", id)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(projectID string) bool {
	return slices.Contains(c.Projects, projectID)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindTask    pluginsdk.TargetKind = "asana/task"
	kindSection pluginsdk.TargetKind = "asana/section"
	kindProject pluginsdk.TargetKind = "asana/project"
)

// Tool names.
const (
	toolGetTask         = "get_task"
	toolListSection     = "list_section_tasks"
	toolCreateTask      = "create_task"
	toolDeleteTask      = "delete_task"
	toolAddComment      = "add_comment"
	toolCompleteTask    = "complete_task"
	toolUncompleteTask  = "uncomplete_task"
	toolMoveTask        = "move_task"
	gidChars            = `[0-9]{1,32}`
	maxTaskNameLength   = 1024
	maxTaskNotesLength  = 8192
	maxCommentLength    = 4096
	defaultListLimit    = 25
	maxListLimit        = 100
	maxNotesOutputBytes = 8192
)

var (
	taskIDParam = pluginsdk.ToolParam{
		Name: "task_id", Description: "Asana task ID, the number in the task's URL", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: gidChars,
	}
	sectionIDParam = pluginsdk.ToolParam{
		Name: "section_id", Description: "Asana section ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: gidChars,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes create and delete the plugin's own tasks, comment on tasks, complete and reopen tasks and move tasks between sections, each only in a project the runner allows. None changes a project, a portfolio, a goal, a custom field or a user. The reads, at the end, return tasks and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolCreateTask,
			Version:     1,
			Title:       "Create a task",
			Description: "Creates a task in an allowed project, optionally in one of its sections, with notes ending in a line naming the task run. Undone by deleting the task.",
			Targets:     []pluginsdk.TargetKind{kindProject},
			Params: []pluginsdk.ToolParam{
				{Name: "project_id", Description: "ID of the project to create the task in", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: gidChars},
				{Name: "section_id", Description: "ID of a section of that project. Leave empty to let Asana place the task", Type: pluginsdk.ParamString, MaxLength: 32, Pattern: gidChars},
				{Name: "name", Description: "Name of the task", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTaskNameLength},
				{Name: "notes", Description: "Notes: what needs doing and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, MaxLength: maxTaskNotesLength, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteTask,
		},
		{
			// Here as create_task's inverse. It deletes nothing but a task the plugin created.
			Name:          toolDeleteTask,
			Version:       1,
			Title:         "Delete a task",
			Description:   "Deletes a task the plugin created in an allowed project, recognised by the line it adds to the notes of each. Undone by creating a task with the same name and notes in the same project and section.",
			Targets:       []pluginsdk.TargetKind{kindTask},
			Params:        []pluginsdk.ToolParam{taskIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateTask,
		},
		{
			Name:        toolAddComment,
			Version:     1,
			Title:       "Comment on a task",
			Description: "Adds a comment to a task in an allowed project, with a line naming the task run. Asana notifies the task's followers, which cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindTask},
			Params: []pluginsdk.ToolParam{
				taskIDParam,
				{Name: "text", Description: "Text of the comment. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentLength, Multiline: true},
			},
			// Irreversible, so at least costly: the notifications it sends cannot be recalled.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolCompleteTask,
			Version:       1,
			Title:         "Complete a task",
			Description:   "Marks an open task in an allowed project complete. Undone by reopening it.",
			Targets:       []pluginsdk.TargetKind{kindTask},
			Params:        []pluginsdk.ToolParam{taskIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUncompleteTask,
		},
		{
			Name:          toolUncompleteTask,
			Version:       1,
			Title:         "Reopen a task",
			Description:   "Marks a completed task in an allowed project incomplete again. Undone by completing it.",
			Targets:       []pluginsdk.TargetKind{kindTask},
			Params:        []pluginsdk.ToolParam{taskIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCompleteTask,
		},
		{
			Name:          toolMoveTask,
			Version:       1,
			Title:         "Move a task to another section",
			Description:   "Moves a task to the top of another section of the same allowed project. Undone by moving it back to the section it was in.",
			Targets:       []pluginsdk.TargetKind{kindTask},
			Params:        []pluginsdk.ToolParam{taskIDParam, sectionIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolMoveTask,
		},
		{
			Name:          toolGetTask,
			Version:       1,
			Title:         "Read a task",
			Description:   "Returns one task: name, notes, whether it is complete, assignee display name, due date, tags, the projects and sections it is in and when it last changed. Names and notes are text people wrote.",
			Targets:       []pluginsdk.TargetKind{kindTask},
			Params:        []pluginsdk.ToolParam{taskIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListSection,
			Version:     1,
			Title:       "List the tasks in a section",
			Description: "Returns the tasks of a section in the section's order, open tasks only unless asked otherwise: name, whether each is complete, assignee display name, due date and when it last changed. Names are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindSection},
			Params: []pluginsdk.ToolParam{
				sectionIDParam,
				{Name: "include_completed", Description: "Return completed tasks as well", Type: pluginsdk.ParamBool},
				{Name: "limit", Description: "Most tasks to return. Defaults to 25", Type: pluginsdk.ParamInt, Min: 1, Max: maxListLimit},
			},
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
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a project the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a task the plugin did not create.
	ErrNotOurs = errors.New("not created by this plugin")
	// ErrState refuses a change the target's state does not allow, such as completing a completed task.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a task or section Asana does not have and, in the same words, for one in no project that may be read.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Asana, the connection may lack a permission: it needs tasks:read, projects:read and teams:read, and full permissions for a private project shared with its team. Marmot also leaves out what only some people may see")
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
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusPaymentRequired:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
