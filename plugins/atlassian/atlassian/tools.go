package atlassian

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

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the Atlassian account itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	JiraProjects     []string `json:"jira_projects,omitempty" label:"Jira projects tools may use" description:"Keys of the Jira projects, such as ENG, whose issues tools may read, search, create and change. Empty allows none."`
	ConfluenceSpaces []string `json:"confluence_spaces,omitempty" label:"Confluence spaces tools may use" description:"Keys of the Confluence spaces, such as ENG, that tools may search and write draft pages in. Empty allows none. No tool publishes a page or edits a published one."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, k := range c.JiraProjects {
		if !projectKeyPattern.MatchString(k) {
			return fmt.Errorf("tools.jira_projects: %q is not a Jira project key", k)
		}
	}
	for _, k := range c.ConfluenceSpaces {
		if !spaceKeyPattern.MatchString(k) {
			return fmt.Errorf("tools.confluence_spaces: %q is not a Confluence space key", k)
		}
	}
	return nil
}

func (c *ToolsConfig) projectAllowed(key string) bool { return slices.Contains(c.JiraProjects, key) }

func (c *ToolsConfig) spaceAllowed(key string) bool { return slices.Contains(c.ConfluenceSpaces, key) }

// Target kinds, for policy to scope tools by what they touch.
const (
	kindIssue   pluginsdk.TargetKind = "jira/issue"
	kindProject pluginsdk.TargetKind = "jira/project"
	kindPage    pluginsdk.TargetKind = "confluence/page"
	kindSpace   pluginsdk.TargetKind = "confluence/space"
)

// Tool names, parallel to the other issue trackers' tools.
const (
	toolGetIssue        = "get_issue"
	toolSearchIssues    = "search_issues"
	toolCreateIssue     = "create_issue"
	toolDeleteIssue     = "delete_issue"
	toolAddComment      = "add_comment"
	toolTransitionIssue = "transition_issue"
	toolAssignIssue     = "assign_issue"
	toolAddLabel        = "add_label"
	toolRemoveLabel     = "remove_label"
	toolLinkIssues      = "link_issues"
	toolUnlinkIssues    = "unlink_issues"
	toolSearchPages     = "search_pages"
	toolCreateDraft     = "create_draft_page"
	toolUpdateDraft     = "update_draft_page"
	toolDeleteDraft     = "delete_draft_page"
)

const (
	issueKeyChars  = `[A-Z][A-Z0-9_]{0,254}-[0-9]{1,18}`
	idChars        = `[0-9]{1,20}`
	accountIDChars = `[A-Za-z0-9:_-]{1,128}`
	// unassigned is the assign_issue value that leaves an issue with no assignee.
	unassigned       = "none"
	maxSummary       = 255
	maxIssueText     = 16 << 10
	maxCommentText   = 8 << 10
	maxQueryLength   = 2000
	maxPageTitle     = 255
	defaultComments  = 5
	maxCommentsRead  = 20
	defaultIssueHits = 20
	maxIssueHits     = 50
	defaultPageHits  = 10
	maxPageHits      = 25
)

var (
	issueKeyParam = pluginsdk.ToolParam{Name: "issue_key", Description: "Key of the Jira issue, such as ENG-123", Type: pluginsdk.ParamString, Required: true, MaxLength: 280, Pattern: issueKeyChars}
	labelParam    = pluginsdk.ToolParam{Name: "label", Description: "The label, without spaces, such as needs-triage", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: `[^\s]{1,255}`}
	pageIDParam   = pluginsdk.ToolParam{Name: "page_id", Description: "ID of the Confluence page, the number in its URL", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}
	pageTitle     = pluginsdk.ToolParam{Name: "title", Description: "Title of the page", Type: pluginsdk.ParamString, Required: true, MaxLength: maxPageTitle}
	pageBody      = pluginsdk.ToolParam{Name: "body", Description: "Text of the page. Blank lines separate paragraphs, lines starting with # are headings, lines starting with - are bullets and ``` fences a code block. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxLongStringParamLength, Multiline: true}
)

// ToolSpecs is the plugin's tool manifest. The writes create Jira issues and delete the ones the plugin created while nothing else has happened to them, comment on, transition, assign, label and link issues, and create, edit and delete draft Confluence pages, each only in a project or space the runner allows. None publishes a page, edits a published page, or changes a project, space, workflow or user. The reads, at the end, read and search issues and search pages, and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolCreateIssue,
			Version:     1,
			Title:       "Create a Jira issue",
			Description: "Creates an issue in an allowed project, with the issue type, summary, description, priority and parent checked against what the project's create screen offers, and a line naming the task run at the end of the description. Undone by deleting the issue, which is allowed only while nothing but its creation has happened to it.",
			Targets:     []pluginsdk.TargetKind{kindProject},
			Params: []pluginsdk.ToolParam{
				{Name: "project_key", Description: "Key of the project to create the issue in, such as ENG", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: `[A-Z][A-Z0-9_]{0,254}`},
				{Name: "issue_type", Description: "Name of an issue type the project offers, such as Bug, Task or Story", Type: pluginsdk.ParamString, Required: true, MaxLength: 255},
				{Name: "summary", Description: "One-line summary of the issue", Type: pluginsdk.ParamString, Required: true, MaxLength: maxSummary},
				{Name: "description", Description: "Description: what is wrong or needed and links to the evidence. Blank lines separate paragraphs and lines starting with - are bullets. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, MaxLength: maxIssueText, Multiline: true},
				{Name: "priority", Description: "Name of a priority the project offers, such as High. Leave empty for the project's default", Type: pluginsdk.ParamString, MaxLength: 255},
				{Name: "parent_key", Description: "Key of the parent issue, such as an epic, or the issue a subtask belongs to. Needed for a subtask type", Type: pluginsdk.ParamString, MaxLength: 280, Pattern: issueKeyChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteIssue,
		},
		{
			// Here as create_issue's inverse. It deletes nothing but an issue the plugin created that nobody has touched since.
			Name:          toolDeleteIssue,
			Version:       1,
			Title:         "Delete an issue the plugin created",
			Description:   "Deletes an issue in an allowed project that the plugin created, recognised by the property it sets on each, and only while the issue has no comments, no subtasks and no change in its history. Any other issue is refused, so the undo of a create is unavailable once someone has worked on the issue. Undone by creating the issue again with the same fields, under a new key.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueKeyParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateIssue,
		},
		{
			Name:        toolAddComment,
			Version:     1,
			Title:       "Comment on a Jira issue",
			Description: "Adds a comment to an issue in an allowed project, with a line naming the task run. Jira notifies the issue's watchers, which cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{issueKeyParam, {
				Name: "text", Description: "Text of the comment: what was found or done and links to the evidence. Blank lines separate paragraphs. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentText, Multiline: true,
			}},
			// Irreversible, so at least costly: the notifications it sends cannot be recalled.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolTransitionIssue,
			Version:     1,
			Title:       "Move a Jira issue to another status",
			Description: "Moves an issue in an allowed project to a status one of its workflow transitions reaches from where it is now. A transition whose screen requires fields is refused. Undone by moving it back, when the workflow offers a transition back from the new status; when it does not, the result carries no undo.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{issueKeyParam, {
				Name: "to_status", Description: "Name of the status to move the issue to, such as In Progress, or the name of the transition that reaches it", Type: pluginsdk.ParamString, Required: true, MaxLength: 255,
			}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolTransitionIssue,
		},
		{
			Name:        toolAssignIssue,
			Version:     1,
			Title:       "Assign a Jira issue",
			Description: "Assigns an issue in an allowed project to a person Jira lets it be assigned to, or leaves it unassigned. Undone by assigning it back to whoever had it before, which the result carries.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{issueKeyParam, {
				Name: "account_id", Description: "Atlassian account ID of the person to assign, as get_issue returns it, or none to leave the issue unassigned", Type: pluginsdk.ParamString, Required: true, MaxLength: 128, Pattern: accountIDChars,
			}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAssignIssue,
		},
		{
			Name:          toolAddLabel,
			Version:       1,
			Title:         "Add a label to a Jira issue",
			Description:   "Adds one label to an issue in an allowed project. Refused when the issue already has it. Undone by removing the label.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueKeyParam, labelParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveLabel,
		},
		{
			Name:          toolRemoveLabel,
			Version:       1,
			Title:         "Remove a label from a Jira issue",
			Description:   "Removes one label from an issue in an allowed project. Refused when the issue does not have it. Undone by adding the label back.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueKeyParam, labelParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddLabel,
		},
		{
			Name:        toolLinkIssues,
			Version:     1,
			Title:       "Link two Jira issues",
			Description: "Links two issues, both in allowed projects, with a link type the site offers, such as Blocks or Relates. Refused when the two are already linked with that type. Undone by deleting the link.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				{Name: "from_issue", Description: "Key of the issue on the outward side of the link: the one that blocks, in a Blocks link", Type: pluginsdk.ParamString, Required: true, MaxLength: 280, Pattern: issueKeyChars},
				{Name: "to_issue", Description: "Key of the issue on the inward side of the link: the one that is blocked, in a Blocks link", Type: pluginsdk.ParamString, Required: true, MaxLength: 280, Pattern: issueKeyChars},
				{Name: "link_type", Description: "Name of the link type, such as Blocks, Relates or Duplicate", Type: pluginsdk.ParamString, Required: true, MaxLength: 255},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnlinkIssues,
		},
		{
			Name:          toolUnlinkIssues,
			Version:       1,
			Title:         "Delete a link between two Jira issues",
			Description:   "Deletes one link between two issues, both in allowed projects. Undone by linking them again with the same type and direction.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{{Name: "link_id", Description: "ID of the issue link, as link_issues returns it", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: idChars}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolLinkIssues,
		},
		{
			Name:          toolCreateDraft,
			Version:       1,
			Title:         "Create a draft Confluence page",
			Description:   "Creates an unpublished draft page in an allowed space, optionally under a parent page in that space, with a line naming the task run at the end. Refused when the space already has a published page with that title. Undone by deleting the draft.",
			Targets:       []pluginsdk.TargetKind{kindSpace},
			Params:        []pluginsdk.ToolParam{{Name: "space_key", Description: "Key of the space to draft the page in, such as ENG", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: `~?[A-Za-z0-9_-]{1,255}`}, pageTitle, pageBody, {Name: "parent_id", Description: "ID of a page in the same space to put the draft under. Leave empty for the space's homepage", Type: pluginsdk.ParamString, MaxLength: 20, Pattern: idChars}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteDraft,
		},
		{
			Name:          toolUpdateDraft,
			Version:       1,
			Title:         "Edit a draft Confluence page",
			Description:   "Replaces the title and text of a draft page that Marmot wrote and that has never been published, in an allowed space. A published page is refused. Undone by restoring the title and text it replaced, which the result carries; formatting the plain text form cannot hold, such as tables and macros, comes back as text.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{pageIDParam, pageTitle, pageBody},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateDraft,
		},
		{
			// Here as create_draft_page's inverse. It deletes nothing but a draft the plugin wrote.
			Name:          toolDeleteDraft,
			Version:       1,
			Title:         "Delete a draft Confluence page",
			Description:   "Discards a draft page that Marmot wrote and that has never been published, in an allowed space, when it carries the line the plugin adds naming a task run. A published page, or a draft the plugin did not write, is refused. Undone by drafting the page again with the same title and text, under a new ID.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{pageIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateDraft,
		},
		{
			Name:          toolGetIssue,
			Version:       1,
			Title:         "Read a Jira issue",
			Description:   "Returns one issue in an allowed project: summary, status, issue type, priority, assignee and reporter by display name, the assignee's account ID, labels, parent, dates, link, its description cut at 8 KiB and its most recent comments, each cut at 2 KiB. Summaries, descriptions and comments are text people wrote.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueKeyParam, {Name: "comments", Description: "How many of the most recent comments to return, newest first. Defaults to 5", Type: pluginsdk.ParamInt, Min: 0, Max: maxCommentsRead}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolSearchIssues,
			Version:     1,
			Title:       "Search Jira issues",
			Description: "Returns the issues matching a JQL query, confined to the allowed projects: key, summary, status, issue type, priority, assignee by display name, when each last changed and its link. A query whose quotes or parentheses do not balance is refused. Summaries are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				{Name: "jql", Description: "JQL condition and optional ORDER BY, such as status = \"In Progress\" AND labels = data ORDER BY priority DESC. Leave empty for the most recently updated issues", Type: pluginsdk.ParamString, MaxLength: maxQueryLength},
				{Name: "limit", Description: "Most issues to return. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: maxIssueHits},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolSearchPages,
			Version:     1,
			Title:       "Search Confluence pages",
			Description: "Returns the Confluence content matching a CQL query, confined to the allowed spaces: ID, type, title, space, link, when it last changed and the matching excerpt. Something may be missing: content only some may view, or whose readers could not be told, is left out without a word. A query whose quotes or parentheses do not balance is refused. Titles and excerpts are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				{Name: "cql", Description: "CQL condition and optional ORDER BY, such as type = page AND text ~ \"runbook\"", Type: pluginsdk.ParamString, Required: true, MaxLength: maxQueryLength},
				{Name: "limit", Description: "Most results to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxPageHits},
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
		return nil, wireError(err)
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a project or space the runner's config does not let tools use.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for an issue or draft the plugin did not create.
	ErrNotOurs = errors.New("not created by this plugin")
	// ErrState refuses a change the target's state does not allow, such as editing a published page.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for an issue, page or link that Atlassian does not return or that only some people may see. Each kind of thing has one wording for both, so that neither gives the other away.
	ErrNotFound      = errors.New("not there to be read through Marmot")
	errIssueNotFound = notFound("Jira", "read:jira-work")
	errPageNotFound  = notFound("Confluence", "read:page:confluence")
	errSpaceNotFound = notFound("Confluence", "read:space:confluence")
	// errAccessUnread refuses a read when who may view what it found could not be told.
	errAccessUnread = errors.New("could not tell who may view this content; try again later. If it goes on, the connection may lack a permission: it needs read:space:confluence and read:page:confluence")
)

func notFound(product, scope string) error {
	return fmt.Errorf("%w. If you can open it in %s, the connection may lack a permission: it needs %s. Marmot also leaves out what only some people may see", ErrNotFound, product, scope)
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState), errors.Is(err, errUnbounded):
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
	case http.StatusBadRequest, http.StatusConflict:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
