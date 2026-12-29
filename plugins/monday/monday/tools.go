package monday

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
	Boards []string `json:"boards,omitempty" label:"Boards tools may change" description:"IDs of the boards whose items tools may create, archive, comment on and change the status of. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	if len(c.Boards) > maxConfigListSize {
		return fmt.Errorf("tools.boards takes at most %d IDs", maxConfigListSize)
	}
	for _, id := range c.Boards {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("tools.boards: %q is not a monday.com board ID", id)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(boardID string) bool {
	return slices.Contains(c.Boards, boardID)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindBoard pluginsdk.TargetKind = "monday/board"
	kindItem  pluginsdk.TargetKind = "monday/item"
)

// Tool names and bounds.
const (
	toolCreateItem   = "create_item"
	toolArchiveItem  = "archive_item"
	toolChangeStatus = "change_item_status"
	toolAddUpdate    = "add_update"
	idChars          = `[0-9]{1,20}`
	columnIDChars    = `[A-Za-z0-9_]{1,64}`
	maxItemName      = 255
	maxLabelLength   = 255
	maxUpdateLength  = 4096
)

var itemIDParam = pluginsdk.ToolParam{
	Name: "item_id", Description: "monday.com item ID, the number after /pulses/ in the item's URL", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars,
}

// ToolSpecs is the plugin's tool manifest. The writes create and archive the plugin's own items, change an item's status and comment on an item, each only on a board the runner allows. None changes a board, a column, a group or a user.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolCreateItem,
			Version:     1,
			Title:       "Create an item",
			Description: "Creates an item with the given name on an allowed board, in one of its groups or in the board's top group. Undone by archiving the item.",
			Targets:     []pluginsdk.TargetKind{kindBoard},
			Params: []pluginsdk.ToolParam{
				{Name: "board_id", Description: "ID of the board to create the item on, the number in the board's URL", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars},
				{Name: "group_id", Description: "ID of a group of that board. Leave empty for the board's top group", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: columnIDChars},
				{Name: "name", Description: "Name of the item", Type: pluginsdk.ParamString, Required: true, MaxLength: maxItemName},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolArchiveItem,
		},
		{
			// Here as create_item's inverse. It archives only items the token's own user created.
			Name:          toolArchiveItem,
			Version:       1,
			Title:         "Archive an item",
			Description:   "Archives an active item on an allowed board that the token's own user created. Undone by creating an item with the same name in the same group; monday.com also keeps the archived item restorable from the board's archive.",
			Targets:       []pluginsdk.TargetKind{kindItem},
			Params:        []pluginsdk.ToolParam{itemIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateItem,
		},
		{
			Name:        toolChangeStatus,
			Version:     1,
			Title:       "Change an item's status",
			Description: "Sets a status column of an item on an allowed board to one of the column's existing labels, or clears it. Undone by setting the label it had before.",
			Targets:     []pluginsdk.TargetKind{kindItem},
			Params: []pluginsdk.ToolParam{
				itemIDParam,
				{Name: "column_id", Description: "ID of the status column, such as status", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: columnIDChars},
				{Name: "label", Description: "Label to set, exactly as the column names it. Leave empty to clear the status", Type: pluginsdk.ParamString, MaxLength: maxLabelLength},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolChangeStatus,
		},
		{
			Name:        toolAddUpdate,
			Version:     1,
			Title:       "Comment on an item",
			Description: "Posts an update, monday.com's comment, on an item on an allowed board, ending in a line naming the task run. monday.com notifies the item's subscribers, which cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindItem},
			Params: []pluginsdk.ToolParam{
				itemIDParam,
				{Name: "body", Description: "Text of the update. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxUpdateLength, Multiline: true},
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
	// ErrOutOfScope is returned for a board the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for an item the token's own user did not create.
	ErrNotOurs = errors.New("not created by the token's own user")
	// ErrState refuses a change the target's state does not allow, such as archiving an archived item.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for an item, board or column the token cannot see and, in the same words, for one on a board that discovery leaves out.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in monday.com, the connection may lack a permission: it needs boards:read and workspaces:read, and an account that may see the board. Marmot also leaves out what only some people may see")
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
	if e := (*apiError)(nil); errors.As(err, &e) && e.Code == missingPermissions {
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusTooManyRequests:
		return status.Error(codes.ResourceExhausted, err.Error())
	}
	return err
}
