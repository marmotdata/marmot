package sentry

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

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Projects []string `json:"projects,omitempty" label:"Projects tools may change" description:"Projects whose issues tools may change, as organization/project slugs such as acme/checkout. Empty allows no changes; reading issues needs no entry here."`
}

var scopePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,49}/[a-z0-9][a-z0-9_-]{0,49}$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, p := range c.Projects {
		if !scopePattern.MatchString(p) {
			return fmt.Errorf("tools.projects: %q is not an organization/project pair of Sentry slugs", p)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(org, project string) bool {
	return slices.Contains(c.Projects, org+"/"+project)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindIssue   pluginsdk.TargetKind = "sentry/issue"
	kindComment pluginsdk.TargetKind = "sentry/comment"
	kindProject pluginsdk.TargetKind = "sentry/project"
)

// Tool names.
const (
	toolListIssues    = "list_unresolved_issues"
	toolGetIssue      = "get_issue"
	toolListReleases  = "list_recent_releases"
	toolResolve       = "resolve_issue"
	toolUnresolve     = "unresolve_issue"
	toolAssign        = "assign_issue"
	toolIgnore        = "ignore_issue"
	toolUnignore      = "unignore_issue"
	toolComment       = "comment_on_issue"
	toolDeleteComment = "delete_issue_comment"
)

const (
	slugChars = `[a-z0-9][a-z0-9_-]{0,49}`
	// maxCommentLength bounds a comment a tool writes, well inside Sentry's own limit with the footer added.
	maxCommentLength = 4096
	// minIgnoreMinutes and maxIgnoreMinutes bound one ignore: long enough to quiet a known problem through a fix, short enough that a forgotten one comes back within a week, which is also Sentry's own longest window.
	minIgnoreMinutes = 30
	maxIgnoreMinutes = 10080
)

var (
	orgParam = pluginsdk.ToolParam{
		Name: "organization", Description: "Slug of the Sentry organization, such as acme", Type: pluginsdk.ParamString, Required: true, MaxLength: 50, Pattern: slugChars,
	}
	projectParam = pluginsdk.ToolParam{
		Name: "project", Description: "Slug of the Sentry project, such as checkout", Type: pluginsdk.ParamString, Required: true, MaxLength: 50, Pattern: slugChars,
	}
	issueIDParam = pluginsdk.ToolParam{
		Name: "issue_id", Description: "Numeric ID of the issue, as in its URL, such as 4512345678", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: `[0-9]{1,20}`,
	}
	assigneeParam = pluginsdk.ToolParam{
		Name: "assignee", Description: "Who to assign: team:<team slug>, user:<email or user ID> of a member of the organization, or none to unassign",
		Type: pluginsdk.ParamString, Required: true, MaxLength: 260,
		Pattern: `none|team:` + slugChars + `|user:([0-9]{1,20}|[A-Za-z0-9._%+'-]{1,64}@[A-Za-z0-9.-]{1,180}\.[A-Za-z]{2,24})`,
	}
	minutesParam = pluginsdk.ToolParam{
		Name: "minutes", Description: "How long to ignore the issue, from when this runs; it comes back on its own afterwards", Type: pluginsdk.ParamInt, Required: true, Min: minIgnoreMinutes, Max: maxIgnoreMinutes,
	}
	commentParam = pluginsdk.ToolParam{
		Name: "text", Description: "Text of the comment: what was found or done and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentLength, Multiline: true,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes resolve, assign, ignore and comment on issues, each with its inverse, and only in a project the runner allows. None deletes an issue or changes a project, team, alert or member. The reads, at the end, return issues and releases and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:          toolResolve,
			Version:       1,
			Title:         "Resolve an issue",
			Description:   "Marks an unresolved issue in an allowed project as resolved. A new event reopens it as a regression. Undone by unresolving it.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{orgParam, issueIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnresolve,
		},
		{
			Name:          toolUnresolve,
			Version:       1,
			Title:         "Unresolve an issue",
			Description:   "Marks a resolved issue in an allowed project as unresolved again. Undone by resolving it.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{orgParam, issueIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolResolve,
		},
		{
			Name:        toolAssign,
			Version:     1,
			Title:       "Assign an issue",
			Description: "Assigns an issue in an allowed project to a team or a member of the organization, or unassigns it. Sentry notifies the new assignee. Undone by assigning it back to whoever had it before.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params:      []pluginsdk.ToolParam{orgParam, issueIDParam, assigneeParam},
			// Its own inverse: the undo assigns the previous assignee, or none.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAssign,
		},
		{
			Name:          toolIgnore,
			Version:       1,
			Title:         "Ignore an issue for a while",
			Description:   "Ignores (archives) an unresolved issue in an allowed project for 30 minutes to 7 days, during which it stops alerting; it comes back unresolved afterwards. Undone by unignoring it.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{orgParam, issueIDParam, minutesParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnignore,
		},
		{
			Name:          toolUnignore,
			Version:       1,
			Title:         "Stop ignoring an issue",
			Description:   "Makes an issue in an allowed project that is ignored until a set time unresolved again now. Issues ignored forever or until a count are left alone, because the undo could not restore them. Undone by ignoring it for the time that was left.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{orgParam, issueIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolIgnore,
		},
		{
			Name:          toolComment,
			Version:       1,
			Title:         "Comment on an issue",
			Description:   "Adds a comment to an issue in an allowed project, with a line naming the task run. Sentry notifies the issue's subscribers. Undone by deleting the comment, though anyone notified has read it.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{orgParam, issueIDParam, commentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteComment,
		},
		{
			// Here as comment_on_issue's inverse. It deletes nothing but a comment the plugin added.
			Name:        toolDeleteComment,
			Version:     1,
			Title:       "Delete an issue comment",
			Description: "Deletes a comment the plugin added to an issue in an allowed project, recognised by the line it adds to each. Undone by adding the same text again, as a new comment.",
			Targets:     []pluginsdk.TargetKind{kindComment},
			Params: []pluginsdk.ToolParam{
				orgParam, issueIDParam,
				{Name: "comment_id", Description: "ID of the comment", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: `[0-9]{1,20}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolComment,
		},
		{
			Name:        toolListIssues,
			Version:     1,
			Title:       "List unresolved issues",
			Description: "Returns the unresolved issues of a project, most recently seen first: short ID, title, culprit, level, substatus, priority, event and user counts, when each was first and last seen and who it is assigned to. Titles and culprits come from the application's errors.",
			Targets:     []pluginsdk.TargetKind{kindProject},
			Params: []pluginsdk.ToolParam{
				orgParam, projectParam,
				{Name: "limit", Description: "Most issues to return. Defaults to 25", Type: pluginsdk.ParamInt, Min: 1, Max: 100},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolGetIssue,
			Version:       1,
			Title:         "Read an issue",
			Description:   "Returns one issue with a summary of its latest event: exception types and messages, the in-app stack frames and a few tags such as environment and release. User, request, context and breadcrumb data are left out. Messages come from the application's errors.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{orgParam, issueIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListReleases,
			Version:     1,
			Title:       "List recent releases",
			Description: "Returns a project's most recent releases, newest first: version, when it was created and released, commit and deploy counts, the last deploy's environment and how many new issues it brought.",
			Targets:     []pluginsdk.TargetKind{kindProject},
			Params: []pluginsdk.ToolParam{
				orgParam, projectParam,
				{Name: "limit", Description: "Most releases to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: 50},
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
	// ErrOutOfScope is returned for a project the runner's config does not let tools change, or an organization or project the config does not read.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a comment the plugin did not add.
	ErrNotOurs = errors.New("not added by this plugin")
	// ErrState refuses a change the target's state does not allow, such as resolving a resolved issue.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotMember refuses an assignee who is not a team or member of the organization.
	ErrNotMember = errors.New("not a team or member of the organization")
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
	case errors.Is(err, ErrStale), errors.Is(err, ErrState), errors.Is(err, ErrNotMember):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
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

// assigneeTarget is a parsed assignee parameter.
type assigneeTarget struct {
	kind  string // "team", "user" or "" for none
	value string
}

func parseAssignee(s string) assigneeTarget {
	if s == "none" {
		return assigneeTarget{}
	}
	kind, value, _ := strings.Cut(s, ":")
	return assigneeTarget{kind: kind, value: value}
}
