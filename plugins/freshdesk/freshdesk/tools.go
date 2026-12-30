package freshdesk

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

// ToolsConfig bounds what the plugin's tools may change, on top of what the Freshdesk agent itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Groups  []string `json:"groups,omitempty" label:"Groups tools may use" description:"IDs of the groups whose tickets tools may add notes to and move, and that tools may move tickets to. Empty allows none."`
	Folders []string `json:"folders,omitempty" label:"Folders tools may write to" description:"IDs of the solution folders whose articles tools may edit. Empty allows none."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for name, list := range map[string][]string{"tools.groups": c.Groups, "tools.folders": c.Folders} {
		for _, v := range list {
			if !digits.MatchString(v) {
				return fmt.Errorf("%s: %q is not a Freshdesk ID", name, v)
			}
		}
	}
	return nil
}

func (c *ToolsConfig) allowedGroup(gid int64) bool {
	return gid != 0 && slices.Contains(c.Groups, id(gid))
}

func (c *ToolsConfig) allowedFolder(fid int64) bool {
	return fid != 0 && slices.Contains(c.Folders, id(fid))
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindTicket  pluginsdk.TargetKind = "freshdesk/ticket"
	kindArticle pluginsdk.TargetKind = "freshdesk/article"
)

// Tool names, matching the Zendesk plugin's where the two do the same thing.
const (
	toolSearchArticles = "search_articles"
	toolUpdateArticle  = "update_article"
	toolAddNote        = "add_ticket_note"
	toolAssignGroup    = "assign_ticket_group"
)

const (
	idChars = `[0-9]{1,20}`
	// maxNoteLength bounds a note a tool writes, well inside Freshdesk's limits with the footer added.
	maxNoteLength = 4000
	maxTitle      = 255
)

var (
	ticketParam  = pluginsdk.ToolParam{Name: "ticket_id", Description: "Ticket number, such as 4521", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
	articleParam = pluginsdk.ToolParam{Name: "article_id", Description: "ID of the solution article, as the catalog shows it", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
)

// ToolSpecs is the plugin's tool manifest. The writes add a private note to a ticket, move a ticket between groups, and replace an article's text, each only where the runner allows. None writes to a customer, publishes or unpublishes an article, or changes a group, rule or agent. The read, at the end, searches articles and changes nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddNote,
			Version:     1,
			Title:       "Add a private note to a ticket",
			Description: "Adds a private note, visible to agents and not to the requester, to a ticket in an allowed group, with a line naming the task run. No one is notified by email. The note stays on the ticket.",
			Targets:     []pluginsdk.TargetKind{kindTicket},
			Params: []pluginsdk.ToolParam{ticketParam, {
				Name: "note", Description: "Text of the note: what was found or done and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNoteLength, Multiline: true,
			}},
			// Irreversible, which the SDK ranks costly at least: the plugin never deletes conversations, so the note stays.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolAssignGroup,
			Version:       1,
			Title:         "Move a ticket to another group",
			Description:   "Gives a ticket in an allowed group to another allowed group. Undone by moving it back to the group the result names.",
			Targets:       []pluginsdk.TargetKind{kindTicket},
			Params:        []pluginsdk.ToolParam{ticketParam, {Name: "group_id", Description: "ID of the allowed group to give the ticket to", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAssignGroup,
		},
		{
			Name:        toolUpdateArticle,
			Version:     1,
			Title:       "Edit a solution article",
			Description: "Replaces the body, and the title when one is given, of an article in an allowed folder, leaving its status as it is, so a published article changes at once. Undone by restoring the title and body it replaced, which the result carries.",
			Targets:     []pluginsdk.TargetKind{kindArticle},
			Params: []pluginsdk.ToolParam{
				articleParam,
				{Name: "body", Description: "New body of the article as HTML", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxLongStringParamLength, Multiline: true},
				{Name: "title", Description: "New title of the article. Defaults to the current title", Type: pluginsdk.ParamString, MaxLength: maxTitle},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateArticle,
		},
		{
			Name:        toolSearchArticles,
			Version:     1,
			Title:       "Search solution articles",
			Description: "Returns the published solution articles matching a query: title, link, folder, category, tags and the start of the text. Something may be missing: articles in a folder that is not for everyone, or that the connection may not read, are left out without a word. Article text is written by people.",
			Targets:     []pluginsdk.TargetKind{kindArticle},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 200},
				{Name: "limit", Description: "Most articles to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: 25},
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
	// ErrOutOfScope is returned for a ticket, group or folder the runner's config does not let tools use.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as moving a closed ticket.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a ticket or article Freshdesk does not return and, in the same words, for an article that discovery leaves out.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Freshdesk, the connection may lack a permission: it needs the API key of an agent who may see the ticket, or the article and its folder. Marmot also leaves out what only some people may see")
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
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusBadRequest, http.StatusConflict:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
