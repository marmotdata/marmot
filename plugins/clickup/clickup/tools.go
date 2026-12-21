package clickup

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
	Lists []string `json:"lists,omitempty" label:"Lists tools may change" description:"IDs of the lists whose tasks tools may create, delete, comment on and change the status of. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	if len(c.Lists) > maxConfigListSize {
		return fmt.Errorf("tools.lists takes at most %d IDs", maxConfigListSize)
	}
	for _, id := range c.Lists {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("tools.lists: %q is not a ClickUp list ID", id)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(listID string) bool {
	return slices.Contains(c.Lists, listID)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindList pluginsdk.TargetKind = "clickup/list"
	kindTask pluginsdk.TargetKind = "clickup/task"
)

// Tool names and bounds.
const (
	toolCreateTask   = "create_task"
	toolDeleteTask   = "delete_task"
	toolChangeStatus = "change_task_status"
	toolAddComment   = "add_comment"
	idChars          = `[0-9]{1,20}`
	taskIDChars      = `[0-9a-z]{1,32}`
	maxTaskName      = 255
	maxStatusLength  = 255
	maxCommentLength = 4096
	receiptHexLen    = 32
)

var taskIDParam = pluginsdk.ToolParam{
	Name: "task_id", Description: "ClickUp task ID, the code after /t/ in the task's URL", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: taskIDChars,
}

// ToolSpecs is the plugin's tool manifest. The writes create and delete the plugin's own tasks, change a task's status and comment on a task, each only in a list the runner allows. None changes a space, a folder, a list, a custom field or a member.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolCreateTask,
			Version:     1,
			Title:       "Create a task",
			Description: "Creates a task with the given name in an allowed list, with one of the list's statuses or its first. Undone by deleting the task, which only a task this tool created allows.",
			Targets:     []pluginsdk.TargetKind{kindList},
			Params: []pluginsdk.ToolParam{
				{Name: "list_id", Description: "ID of the list to create the task in, the number after /li/ in the list's URL", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars},
				{Name: "name", Description: "Name of the task", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTaskName},
				{Name: "status", Description: "Status to create the task with, exactly as the list names it. Leave empty for the list's first status", Type: pluginsdk.ParamString, MaxLength: maxStatusLength},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteTask,
		},
		{
			// Here as create_task's inverse. It deletes only a task create_task made, proven by the receipt it returned, which nothing else can make.
			Name:        toolDeleteTask,
			Version:     1,
			Title:       "Delete a created task",
			Description: "Deletes a task create_task made in an allowed list, named by the task and the receipt create_task returned, so it cannot delete anyone else's task. A task made before the token changed must be deleted in ClickUp. Undone by creating a task with the same name and status in the same list.",
			Targets:     []pluginsdk.TargetKind{kindTask},
			Params: []pluginsdk.ToolParam{
				taskIDParam,
				{Name: "receipt", Description: "The receipt create_task returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateTask,
		},
		{
			Name:        toolChangeStatus,
			Version:     1,
			Title:       "Change a task's status",
			Description: "Sets the status of a task in an allowed list to another of the list's statuses. Undone by setting the status it had before.",
			Targets:     []pluginsdk.TargetKind{kindTask},
			Params: []pluginsdk.ToolParam{
				taskIDParam,
				{Name: "status", Description: "Status to set, exactly as the list names it", Type: pluginsdk.ParamString, Required: true, MaxLength: maxStatusLength},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolChangeStatus,
		},
		{
			Name:        toolAddComment,
			Version:     1,
			Title:       "Comment on a task",
			Description: "Posts a plain-text comment on a task in an allowed list, ending in a line naming the task run. ClickUp notifies the task's assignees and watchers, which cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindTask},
			Params: []pluginsdk.ToolParam{
				taskIDParam,
				{Name: "body", Description: "Text of the comment. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentLength, Multiline: true},
			},
			// Irreversible, so at least costly: the SDK refuses a lower tier for a change that cannot be taken back, and the notifications it sends cannot be recalled.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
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

// ExecuteTool runs a write against the state its plan saw.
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
	// ErrOutOfScope is returned for a list the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a task create_task did not make with this token.
	ErrNotOurs = errors.New("not created by create_task with this token")
	// ErrState refuses a change the target's state does not allow, such as setting the status a task already has.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a task or list the token cannot see.
	ErrNotFound = errors.New("not found")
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
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusTooManyRequests:
		return status.Error(codes.ResourceExhausted, err.Error())
	}
	return err
}
