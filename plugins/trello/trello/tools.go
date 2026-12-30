package trello

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Boards []string `json:"boards,omitempty" label:"Boards tools may change" description:"IDs of the boards whose cards tools may create, archive, move and comment on. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	if len(c.Boards) > maxConfigListSize {
		return fmt.Errorf("tools.boards takes at most %d IDs", maxConfigListSize)
	}
	for _, id := range c.Boards {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("tools.boards: %q is not a Trello board ID", id)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(boardID string) bool {
	return slices.ContainsFunc(c.Boards, func(id string) bool { return strings.EqualFold(id, boardID) })
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindBoard pluginsdk.TargetKind = "trello/board"
	kindCard  pluginsdk.TargetKind = "trello/card"
)

// Tool names and bounds.
const (
	toolCreateCard    = "create_card"
	toolArchiveCard   = "archive_card"
	toolUnarchiveCard = "unarchive_card"
	toolMoveCard      = "move_card"
	toolAddComment    = "add_comment"
	idChars           = `[0-9a-fA-F]{24}`
	maxCardName       = 512
	maxCommentLength  = 4096
	receiptHexLen     = 32
)

var (
	cardIDParam = pluginsdk.ToolParam{
		Name: "card_id", Description: "ID of the Trello card, the 24-character ID from the card's JSON export or from a trigger event", Type: pluginsdk.ParamString, Required: true, MaxLength: 24, Pattern: idChars,
	}
	receiptParam = pluginsdk.ToolParam{
		Name: "receipt", Description: "The receipt create_card returned with the card", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes create cards and archive or restore only the cards the tools created, move a card between the lists of its board and comment on a card, each only on a board the runner allows. None changes a board, a list, a label, a custom field or a member.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolCreateCard,
			Version:     1,
			Title:       "Create a card",
			Description: "Creates a card with the given name at the bottom of an open list of an allowed board, and returns a receipt that lets the archive tool close it later. Undone by archiving the card.",
			Targets:     []pluginsdk.TargetKind{kindBoard},
			Params: []pluginsdk.ToolParam{
				{Name: "board_id", Description: "ID of the board to create the card on", Type: pluginsdk.ParamString, Required: true, MaxLength: 24, Pattern: idChars},
				{Name: "list_id", Description: "ID of an open list of that board to put the card in", Type: pluginsdk.ParamString, Required: true, MaxLength: 24, Pattern: idChars},
				{Name: "name", Description: "Name of the card", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCardName},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolArchiveCard,
		},
		{
			// Here as create_card's inverse. The receipt proves create_card made the card, so it closes no one else's.
			Name:          toolArchiveCard,
			Version:       1,
			Title:         "Archive a card",
			Description:   "Archives (closes) an open card on an allowed board that create_card made, named by the card and the receipt create_card returned. Undone by restoring the card.",
			Targets:       []pluginsdk.TargetKind{kindCard},
			Params:        []pluginsdk.ToolParam{cardIDParam, receiptParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnarchiveCard,
		},
		{
			Name:          toolUnarchiveCard,
			Version:       1,
			Title:         "Restore an archived card",
			Description:   "Restores (reopens) an archived card on an allowed board that create_card made, named by the card and the receipt create_card returned. Undone by archiving the card again.",
			Targets:       []pluginsdk.TargetKind{kindCard},
			Params:        []pluginsdk.ToolParam{cardIDParam, receiptParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolArchiveCard,
		},
		{
			Name:        toolMoveCard,
			Version:     1,
			Title:       "Move a card to another list",
			Description: "Moves an open card on an allowed board to the bottom of another open list of the same board. Undone by moving it back to the list it was in.",
			Targets:     []pluginsdk.TargetKind{kindCard},
			Params: []pluginsdk.ToolParam{
				cardIDParam,
				{Name: "list_id", Description: "ID of the open list of the card's board to move the card to", Type: pluginsdk.ParamString, Required: true, MaxLength: 24, Pattern: idChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolMoveCard,
		},
		{
			Name:        toolAddComment,
			Version:     1,
			Title:       "Comment on a card",
			Description: "Posts a comment on an open card on an allowed board, ending in a line naming the task run. Trello notifies the card's watchers and anyone mentioned, which cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindCard},
			Params: []pluginsdk.ToolParam{
				cardIDParam,
				{Name: "text", Description: "Text of the comment. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentLength, Multiline: true},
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
	// ErrNotOurs is returned for a card create_card did not make, or a receipt that does not match the card.
	ErrNotOurs = errors.New("not created by create_card")
	// ErrState refuses a change the target's state does not allow, such as archiving an archived card.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a card, list or board the token cannot see and, in the same words, for one on a private board, which discovery leaves out.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Trello, the connection may lack a permission: it needs a token with the read scope whose user is on the board. Marmot also leaves out what only some people may see")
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
