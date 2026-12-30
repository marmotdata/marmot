package zendesk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the Zendesk user itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	ReadTickets       bool     `json:"read_tickets,omitempty" label:"Read tickets" description:"Let get_ticket read tickets in the allowed groups and brands. Off by default, since tickets hold customer conversations."`
	Groups            []string `json:"groups,omitempty" label:"Groups tools may use" description:"IDs of the groups whose tickets tools may read and change, and that tools may assign tickets to. Empty allows none."`
	Brands            []string `json:"brands,omitempty" label:"Brands tools may use" description:"IDs of the brands whose tickets tools may read and change."`
	Sections          []string `json:"sections,omitempty" label:"Sections tools may write to" description:"IDs of the help center sections where tools may create, edit and archive draft articles. Empty allows none."`
	HelpCenterBrand   string   `json:"help_center_brand,omitempty" label:"Help center brand" description:"Subdomain of the brand whose help center article tools use. Defaults to the account's subdomain."`
	PermissionGroupID string   `json:"permission_group_id,omitempty" label:"Article permission group" description:"ID of the Guide permission group new draft articles get, which decides who may edit and publish them. Needed to create drafts."`
}

var digits = regexp.MustCompile(`^[0-9]{1,20}$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for name, list := range map[string][]string{"tools.groups": c.Groups, "tools.brands": c.Brands, "tools.sections": c.Sections} {
		for _, v := range list {
			if !digits.MatchString(v) {
				return fmt.Errorf("%s: %q is not a Zendesk ID", name, v)
			}
		}
	}
	if c.PermissionGroupID != "" && !digits.MatchString(c.PermissionGroupID) {
		return fmt.Errorf("tools.permission_group_id: %q is not a Zendesk ID", c.PermissionGroupID)
	}
	if c.HelpCenterBrand != "" && !subdomainPattern.MatchString(strings.ToLower(c.HelpCenterBrand)) {
		return fmt.Errorf("tools.help_center_brand: %q is not a Zendesk subdomain", c.HelpCenterBrand)
	}
	return nil
}

func (c *ToolsConfig) allowedGroup(gid int64) bool {
	return gid != 0 && slices.Contains(c.Groups, id(gid))
}

// ticketInScope reports whether a ticket's group or brand is one tools may use.
func (c *ToolsConfig) ticketInScope(t ticket) bool {
	return c.allowedGroup(derefID(t.GroupID)) || (t.BrandID != 0 && slices.Contains(c.Brands, id(t.BrandID)))
}

func (c *ToolsConfig) allowedSection(sid int64) bool {
	return sid != 0 && slices.Contains(c.Sections, id(sid))
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindTicket  pluginsdk.TargetKind = "zendesk/ticket"
	kindArticle pluginsdk.TargetKind = "zendesk/article"
)

// Tool names.
const (
	toolSearchArticles = "search_articles"
	toolGetTicket      = "get_ticket"
	toolAddNote        = "add_internal_note"
	toolUpdateTicket   = "update_ticket"
	toolCreateDraft    = "create_draft_article"
	toolUpdateDraft    = "update_draft_article"
	toolArchiveDraft   = "archive_draft_article"
)

const (
	idChars = `[0-9]{1,20}`
	// none is the group_id or priority value that clears the field, which mostly an undo needs.
	none = "none"
	// maxNoteLength bounds a note a tool writes, well inside Zendesk's limits with the footer added.
	maxNoteLength = 4000
	maxTitle      = 255
)

var (
	statusEnum   = []string{"open", "pending", "hold"}
	priorityEnum = []string{"low", "normal", "high", "urgent", none}

	ticketParam  = pluginsdk.ToolParam{Name: "ticket_id", Description: "Ticket number, such as 35436", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
	articleParam = pluginsdk.ToolParam{Name: "article_id", Description: "ID of the help center article, as the catalog shows it", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
	localeParam  = pluginsdk.ToolParam{Name: "locale", Description: "Locale of the article text, such as en-us. Defaults to the section's or article's own", Type: pluginsdk.ParamString, MaxLength: 16, Pattern: `[a-z]{2,3}(-[a-z0-9]{2,8})?`}
	titleParam   = pluginsdk.ToolParam{Name: "title", Description: "Title of the article", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitle}
	bodyParam    = pluginsdk.ToolParam{Name: "body", Description: "Body of the article as HTML", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxLongStringParamLength, Multiline: true}
)

// ToolSpecs is the plugin's tool manifest. The writes add an internal note to a ticket, change a ticket's status, priority or group, and create, edit and archive draft articles, each only where the runner allows. None publishes an article, writes to a customer, or changes a user, group or rule. The reads, at the end, search articles and read one ticket, and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddNote,
			Version:     1,
			Title:       "Add an internal note to a ticket",
			Description: "Adds a private comment, visible to agents and not to the requester, to a ticket in an allowed group or brand, with a line naming the task run. Zendesk offers no way to remove a comment.",
			Targets:     []pluginsdk.TargetKind{kindTicket},
			Params: []pluginsdk.ToolParam{ticketParam, {
				Name: "note", Description: "Text of the note: what was found or done and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNoteLength, Multiline: true,
			}},
			// Irreversible, which the SDK ranks costly at least: the comment stays on the ticket.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolUpdateTicket,
			Version:     1,
			Title:       "Change a ticket's status, priority or group",
			Description: "Sets the status (open, pending or on hold), the priority or the group of a ticket in an allowed group or brand. A new group must be allowed too. Undone by setting back what the result names, except a status of new, which Zendesk never returns to.",
			Targets:     []pluginsdk.TargetKind{kindTicket},
			Params: []pluginsdk.ToolParam{
				ticketParam,
				{Name: "status", Description: "New status", Type: pluginsdk.ParamEnum, Enum: statusEnum},
				{Name: "priority", Description: "New priority, or none to clear it", Type: pluginsdk.ParamEnum, Enum: priorityEnum},
				{Name: "group_id", Description: "ID of an allowed group to give the ticket to, or none to leave it with no group", Type: pluginsdk.ParamString, MaxLength: 20, Pattern: idChars + "|" + none},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateTicket,
		},
		{
			Name:          toolCreateDraft,
			Version:       1,
			Title:         "Create a draft article",
			Description:   "Creates an unpublished draft article in an allowed help center section, without notifying the section's subscribers. Refused when the section already holds an article with that title. Undone by archiving the draft.",
			Targets:       []pluginsdk.TargetKind{kindArticle},
			Params:        []pluginsdk.ToolParam{{Name: "section_id", Description: "ID of the help center section", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}, titleParam, bodyParam, localeParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolArchiveDraft,
		},
		{
			Name:          toolUpdateDraft,
			Version:       1,
			Title:         "Edit a draft article",
			Description:   "Replaces the title and body of a draft translation of an article in an allowed section. A published translation is refused. Undone by restoring the title and body it replaced, which the result carries.",
			Targets:       []pluginsdk.TargetKind{kindArticle},
			Params:        []pluginsdk.ToolParam{articleParam, titleParam, bodyParam, localeParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateDraft,
		},
		{
			Name:          toolArchiveDraft,
			Version:       1,
			Title:         "Archive a draft article",
			Description:   "Archives a draft article in an allowed section. A published article is refused. Undone by creating the draft again with the same title and body, under a new ID.",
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
			Description: "Returns the help center articles matching a query, best match first: title, link, section, labels and the matching snippet. Something may be missing: articles limited to some readers, or for which Zendesk does not say who may read them, are left out without a word. Article text is written by people.",
			Targets:     []pluginsdk.TargetKind{kindArticle},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 200},
				{Name: "limit", Description: "Most articles to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: 25},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolGetTicket,
			Version:       1,
			Title:         "Read a ticket",
			Description:   "Returns one ticket in an allowed group or brand, when tools.read_tickets is on: subject, status, priority, type, group, tags, requester and assignee by display name only, and its 20 most recent comments, each cut at 2 KiB. Subjects and comments are text customers and agents wrote.",
			Targets:       []pluginsdk.TargetKind{kindTicket},
			Params:        []pluginsdk.ToolParam{ticketParam},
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
	// ErrOutOfScope is returned for a ticket, group or section the runner's config does not let tools use.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as editing a published article.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a ticket, article or section Zendesk does not return and, in the same words, for an article that discovery leaves out because only some people may read it.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Zendesk, the connection may lack a permission: it needs an agent who may see the ticket or article. Marmot also leaves out what only some people may see")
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
