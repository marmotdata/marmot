package linear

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
	Teams []string `json:"teams,omitempty" label:"Teams tools may change" description:"Keys of the teams, such as ENG, whose issues tools may create, comment on, move, assign, label and link. Empty allows no changes; reading issues needs no entry here."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, k := range c.Teams {
		if !teamKeyPattern.MatchString(k) {
			return fmt.Errorf("tools.teams: %q is not a Linear team key", k)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(teamKey string) bool {
	return teamKey != "" && slices.ContainsFunc(c.Teams, func(k string) bool { return strings.EqualFold(k, teamKey) })
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindIssue pluginsdk.TargetKind = "linear/issue"
	kindTeam  pluginsdk.TargetKind = "linear/team"
)

// Tool names. They match the Jira tools of the Atlassian plugin where the two do the same thing.
const (
	toolGetIssue        = "get_issue"
	toolSearchIssues    = "search_issues"
	toolCreateIssue     = "create_issue"
	toolDeleteIssue     = "delete_issue"
	toolAddComment      = "add_comment"
	toolTransitionIssue = "transition_issue"
	toolAssignIssue     = "assign_issue"
	toolSetPriority     = "set_priority"
	toolAddLabel        = "add_label"
	toolRemoveLabel     = "remove_label"
	toolLinkIssues      = "link_issues"
	toolUnlinkIssues    = "unlink_issues"
)

const (
	uuidChars = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	// issueChars is an issue identifier such as ENG-123, or an issue's UUID.
	issueChars    = `[A-Za-z0-9_]{1,10}-[0-9]{1,9}|` + uuidChars
	teamKeyChars  = `[A-Za-z0-9_]{1,10}`
	unassigned    = "none"
	maxTitle      = 512
	maxBody       = 16384
	maxComment    = 8192
	maxLabelName  = 80
	maxStateName  = 256
	maxLabelsList = 1024
	maxLabels     = 10

	defaultSearchLimit = 25
	maxSearchLimit     = 50
	defaultComments    = 5
	maxComments        = 20
	// maxDescriptionOutput and maxCommentOutput cap the text a read returns, so a long issue cannot crowd out the rest.
	maxDescriptionOutput = 8192
	maxCommentOutput     = 2048
)

// priorities maps the priority names tools take to Linear's numbers.
var priorities = map[string]int{"none": 0, "urgent": 1, "high": 2, "medium": 3, "low": 4}

var priorityNames = []string{"none", "urgent", "high", "medium", "low"}

var relationTypes = []string{"related", "blocks", "duplicate"}

var stateTypes = []string{"triage", "backlog", "unstarted", "started", "completed", "canceled"}

func priorityName(n float64) string {
	for name, v := range priorities {
		if float64(v) == n {
			return name
		}
	}
	return "none"
}

var (
	issueParam = pluginsdk.ToolParam{
		Name: "issue", Description: "The issue, by identifier such as ENG-123 or by its ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: issueChars,
	}
	relatedIssueParam = pluginsdk.ToolParam{
		Name: "related_issue", Description: "The other issue of the relation, by identifier such as ENG-124 or by its ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: issueChars,
	}
	relationTypeParam = pluginsdk.ToolParam{
		Name: "type", Description: "Kind of relation: related, blocks (the issue blocks the related issue) or duplicate (the issue duplicates the related issue)", Type: pluginsdk.ParamEnum, Required: true, Enum: relationTypes,
	}
	labelParam = pluginsdk.ToolParam{
		Name: "label", Description: "Name of the label, a label of the issue's team or of the whole workspace", Type: pluginsdk.ParamString, Required: true, MaxLength: maxLabelName,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes create and delete the plugin's own issues, comment on issues, move them between their team's workflow states, assign them, set their priority, add and remove labels and link issues, each only in a team the runner allows. None changes a team, a project, a cycle, a workflow or a user. The reads, at the end, return issues and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolCreateIssue,
			Version:     1,
			Title:       "Create an issue",
			Description: "Creates an issue in an allowed team, with a description ending in a line naming the task run. Undone by deleting the issue.",
			Targets:     []pluginsdk.TargetKind{kindTeam},
			Params: []pluginsdk.ToolParam{
				{Name: "team", Description: "Key of the team to create the issue in, such as ENG", Type: pluginsdk.ParamString, Required: true, MaxLength: 10, Pattern: teamKeyChars},
				{Name: "title", Description: "Title of the issue", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitle},
				{Name: "description", Description: "Description in Markdown: what needs doing and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, MaxLength: maxBody, Multiline: true},
				{Name: "priority", Description: "Priority of the issue. Defaults to none", Type: pluginsdk.ParamEnum, Enum: priorityNames},
				{Name: "labels", Description: "Names of up to 10 labels of the team or the workspace, separated by commas", Type: pluginsdk.ParamString, MaxLength: maxLabelsList},
				{Name: "project_id", Description: "ID of a project of the team to put the issue in", Type: pluginsdk.ParamString, MaxLength: 36, Pattern: uuidChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteIssue,
		},
		{
			// Here as create_issue's inverse. It deletes nothing but an issue the plugin created.
			Name:          toolDeleteIssue,
			Version:       1,
			Title:         "Delete an issue",
			Description:   "Moves an issue the plugin created in an allowed team to Linear's trash, recognised by the line the plugin adds to the description of each. Undone by creating an issue with the same title, description, priority, labels and project.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateIssue,
		},
		{
			Name:        toolAddComment,
			Version:     1,
			Title:       "Comment on an issue",
			Description: "Adds a comment to an issue in an allowed team, ending in a line naming the task run. Linear notifies the issue's subscribers, which cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				issueParam,
				{Name: "body", Description: "Text of the comment in Markdown. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxComment, Multiline: true},
			},
			// Irreversible, so at least costly: deleting the comment would not recall the notifications it sent.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolTransitionIssue,
			Version:     1,
			Title:       "Move an issue to another workflow state",
			Description: "Moves an issue in an allowed team to another workflow state of its team, such as In Progress or Done. Undone by moving it back to the state it was in.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				issueParam,
				{Name: "state", Description: "Name of a workflow state of the issue's team, such as In Progress", Type: pluginsdk.ParamString, Required: true, MaxLength: maxStateName},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolTransitionIssue,
		},
		{
			Name:        toolAssignIssue,
			Version:     1,
			Title:       "Assign an issue",
			Description: "Assigns an issue in an allowed team to an active member of the workspace, or leaves it unassigned. Undone by assigning it back to whoever had it.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				issueParam,
				{Name: "assignee", Description: "The new assignee, by display name or user ID, or none to leave the issue unassigned", Type: pluginsdk.ParamString, Required: true, MaxLength: 255},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAssignIssue,
		},
		{
			Name:        toolSetPriority,
			Version:     1,
			Title:       "Set an issue's priority",
			Description: "Sets the priority of an issue in an allowed team. Undone by setting the priority it had.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				issueParam,
				{Name: "priority", Description: "The new priority", Type: pluginsdk.ParamEnum, Required: true, Enum: priorityNames},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetPriority,
		},
		{
			Name:          toolAddLabel,
			Version:       1,
			Title:         "Add a label to an issue",
			Description:   "Adds a label of the issue's team or of the workspace to an issue in an allowed team. Undone by removing the label.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueParam, labelParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveLabel,
		},
		{
			Name:          toolRemoveLabel,
			Version:       1,
			Title:         "Remove a label from an issue",
			Description:   "Removes a label from an issue in an allowed team. Undone by adding the label back.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueParam, labelParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddLabel,
		},
		{
			Name:          toolLinkIssues,
			Version:       1,
			Title:         "Link two issues",
			Description:   "Adds a relation between two issues, both in allowed teams: related, blocks or duplicate. Undone by removing the relation.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueParam, relatedIssueParam, relationTypeParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnlinkIssues,
		},
		{
			Name:          toolUnlinkIssues,
			Version:       1,
			Title:         "Unlink two issues",
			Description:   "Removes a relation of the given kind from an issue to another, both in allowed teams. Undone by adding the relation again.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{issueParam, relatedIssueParam, relationTypeParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolLinkIssues,
		},
		{
			Name:        toolGetIssue,
			Version:     1,
			Title:       "Read an issue",
			Description: "Returns one issue: title, description, team, workflow state, priority, assignee display name, project, labels, relations, when it last changed and its most recent comments with their authors' display names. Titles, descriptions and comments are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				issueParam,
				{Name: "comments", Description: "How many of the most recent comments to return. Defaults to 5", Type: pluginsdk.ParamInt, Min: 0, Max: maxComments},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolSearchIssues,
			Version:     1,
			Title:       "Search issues",
			Description: "Returns the issues that match every filter given, most recently updated first: identifier, title, team, workflow state, priority, assignee display name, labels and when each last changed. Titles are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				{Name: "team", Description: "Only issues of the team with this key, such as ENG", Type: pluginsdk.ParamString, MaxLength: 10, Pattern: teamKeyChars},
				{Name: "state", Description: "Only issues in the workflow state with this name, such as In Progress", Type: pluginsdk.ParamString, MaxLength: maxStateName},
				{Name: "state_type", Description: "Only issues whose workflow state is of this kind", Type: pluginsdk.ParamEnum, Enum: stateTypes},
				{Name: "label", Description: "Only issues with the label of this name", Type: pluginsdk.ParamString, MaxLength: maxLabelName},
				{Name: "priority", Description: "Only issues of this priority", Type: pluginsdk.ParamEnum, Enum: priorityNames},
				{Name: "text", Description: "Only issues whose title or description contains this text, ignoring case", Type: pluginsdk.ParamString, MaxLength: 256},
				{Name: "limit", Description: "Most issues to return. Defaults to 25", Type: pluginsdk.ParamInt, Min: 1, Max: maxSearchLimit},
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
	e, err := s.newEngine(rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a team the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for an issue the plugin did not create.
	ErrNotOurs = errors.New("not created by this plugin")
	// ErrState refuses a change the target's state does not allow, such as moving an issue to the state it is in.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a state, label, user, project or issue Linear does not have, and in the same words for an issue or project of a private team the pipeline does not name.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Linear, the connection may lack a permission: it needs an API key or token that can read the team. Marmot also leaves out what only some people may see")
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
	var ae *apiError
	if errors.As(err, &ae) {
		switch {
		case ae.Code == "AUTHENTICATION_ERROR" || ae.Code == "FORBIDDEN" || ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden:
			return status.Error(codes.PermissionDenied, err.Error())
		case absent(err):
			return status.Error(codes.NotFound, err.Error())
		case ae.Code == "INVALID_INPUT" || ae.Status == http.StatusBadRequest:
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

// absent reports whether an error says that Linear has nothing by the ID asked for.
func absent(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && (strings.HasPrefix(ae.Message, "Entity not found") || ae.Status == http.StatusNotFound)
}

// deniedAccess reports whether an error says the token may not do what was asked, which ends a watch rather than being retried.
func deniedAccess(err error) bool {
	var ae *apiError
	if !errors.As(err, &ae) {
		return false
	}
	return ae.Code == "AUTHENTICATION_ERROR" || ae.Code == "FORBIDDEN" || ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden
}
