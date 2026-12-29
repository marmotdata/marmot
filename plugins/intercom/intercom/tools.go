package intercom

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

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the access token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	ReadConversations bool     `json:"read_conversations,omitempty" label:"Read conversations" description:"Let get_conversation read conversations assigned to the allowed teams. Off by default, since conversations hold what customers wrote."`
	Teams             []string `json:"teams,omitempty" label:"Teams tools may use" description:"IDs of the teams whose conversations tools may read and change, and that tools may assign conversations to. Empty allows none."`
	Collections       []string `json:"collections,omitempty" label:"Collections tools may write to" description:"IDs of the help center collections or sections where tools may create, edit and delete draft articles. Empty allows none."`
	AdminID           string   `json:"admin_id,omitempty" label:"Acting teammate ID" description:"ID of the Intercom teammate that notes, assignments and draft articles are made as. Defaults to the teammate the access token belongs to."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for name, list := range map[string][]string{"tools.teams": c.Teams, "tools.collections": c.Collections} {
		for _, v := range list {
			if !idPattern.MatchString(v) {
				return fmt.Errorf("%s: %q is not an Intercom ID", name, v)
			}
		}
	}
	if c.AdminID != "" && !idPattern.MatchString(c.AdminID) {
		return fmt.Errorf("tools.admin_id: %q is not an Intercom teammate ID", c.AdminID)
	}
	return nil
}

func (c *ToolsConfig) allowedTeam(id flexID) bool {
	return id != "" && slices.Contains(c.Teams, string(id))
}

func (c *ToolsConfig) allowedCollection(id flexID) bool {
	return id != "" && slices.Contains(c.Collections, string(id))
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindConversation pluginsdk.TargetKind = "intercom/conversation"
	kindArticle      pluginsdk.TargetKind = "intercom/article"
)

// Tool names.
const (
	toolSearchArticles = "search_articles"
	toolGetConv        = "get_conversation"
	toolAddNote        = "add_internal_note"
	toolAssign         = "assign_conversation"
	toolCreateDraft    = "create_draft_article"
	toolUpdateDraft    = "update_draft_article"
	toolDeleteDraft    = "delete_draft_article"
)

const (
	idChars = `[0-9]{1,20}`
	// maxNoteLength bounds a note a tool writes, well inside Intercom's limits with the footer added.
	maxNoteLength = 4000
	maxTitle      = 255
)

var (
	conversationParam = pluginsdk.ToolParam{Name: "conversation_id", Description: "ID of the Intercom conversation, the number at the end of its address in the inbox", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
	articleParam      = pluginsdk.ToolParam{Name: "article_id", Description: "ID of the help center article, as the catalog shows it", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
	collectionParam   = pluginsdk.ToolParam{Name: "collection_id", Description: "ID of the help center collection or section to put the draft in", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
	titleParam        = pluginsdk.ToolParam{Name: "title", Description: "Title of the article", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitle}
	bodyParam         = pluginsdk.ToolParam{Name: "body", Description: "Body of the article as HTML", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxLongStringParamLength, Multiline: true}
)

// ToolSpecs is the plugin's tool manifest. The writes add an internal note to a conversation, assign a conversation to a team and create, edit and delete draft articles, each only where the runner allows. None publishes an article, replies to a customer, or changes a contact, teammate, team or setting. The reads, at the end, search articles and read one conversation, and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddNote,
			Version:     1,
			Title:       "Add an internal note to a conversation",
			Description: "Adds a note, visible to teammates and not to the customer, to a conversation assigned to an allowed team, with a line naming the task run. Intercom offers no way to remove a note.",
			Targets:     []pluginsdk.TargetKind{kindConversation},
			Params: []pluginsdk.ToolParam{conversationParam, {
				Name: "note", Description: "Text of the note: what was found or done and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNoteLength, Multiline: true,
			}},
			// Irreversible, which the SDK ranks costly at least: the note stays on the conversation.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolAssign,
			Version:     1,
			Title:       "Assign a conversation to a team",
			Description: "Moves a conversation assigned to an allowed team to another allowed team. Refused when the conversation changed since the plan. Undone by assigning it back to the team the result names.",
			Targets:     []pluginsdk.TargetKind{kindConversation},
			Params: []pluginsdk.ToolParam{
				conversationParam,
				{Name: "team_id", Description: "ID of the allowed team to assign the conversation to", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAssign,
		},
		{
			Name:          toolCreateDraft,
			Version:       1,
			Title:         "Create a draft article",
			Description:   "Creates an unpublished draft article in an allowed help center collection or section. Refused when that collection already holds an article with the same title. Undone by deleting the draft.",
			Targets:       []pluginsdk.TargetKind{kindArticle},
			Params:        []pluginsdk.ToolParam{collectionParam, titleParam, bodyParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteDraft,
		},
		{
			Name:          toolUpdateDraft,
			Version:       1,
			Title:         "Edit a draft article",
			Description:   "Replaces the title and body of a draft article in an allowed collection or section. A published article is refused. Undone by restoring the title and body it replaced, which the result carries.",
			Targets:       []pluginsdk.TargetKind{kindArticle},
			Params:        []pluginsdk.ToolParam{articleParam, titleParam, bodyParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateDraft,
		},
		{
			// Here as create_draft_article's inverse. It deletes nothing but a draft in an allowed collection.
			Name:          toolDeleteDraft,
			Version:       1,
			Title:         "Delete a draft article",
			Description:   "Deletes a draft article in an allowed collection or section. A published article is refused. Undone by creating the draft again with the same title and body, under a new ID.",
			Targets:       []pluginsdk.TargetKind{kindArticle},
			Params:        []pluginsdk.ToolParam{articleParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateDraft,
		},
		{
			Name:        toolSearchArticles,
			Version:     1,
			Title:       "Search help center articles",
			Description: "Returns the published help center articles matching a query, best match first: title, link, collection and the start of the text. Something may be missing: articles for a chosen audience are left out without a word. Article text is written by people.",
			Targets:     []pluginsdk.TargetKind{kindArticle},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 200},
				{Name: "limit", Description: "Most articles to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: 25},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolGetConv,
			Version:       1,
			Title:         "Read a conversation",
			Description:   "Returns one conversation assigned to an allowed team, when tools.read_conversations is on: title, state, priority, team, tags, the customer and teammates by display name only, and its 20 most recent parts, each cut at 2 KiB. Titles and parts are text customers and teammates wrote.",
			Targets:       []pluginsdk.TargetKind{kindConversation},
			Params:        []pluginsdk.ToolParam{conversationParam},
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
	// ErrOutOfScope is returned for a conversation, team or collection the runner's config does not let tools use.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as editing a published article.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a conversation, article or collection Intercom does not return and, in the same words, for an article only a chosen audience may see.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Intercom, the connection may lack a permission: it needs an access token that may read it. Marmot also leaves out what only some people may see")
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
	case http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
