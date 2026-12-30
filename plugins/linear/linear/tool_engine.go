package linear

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// footerPrefix and commentFooterPrefix start the line the plugin appends to the description of every issue it creates and to every comment it posts, naming what asked for it. They hold no Markdown, so Linear stores them as written; delete_issue refuses an issue whose description does not end in the first.
const (
	footerPrefix        = "Created by Marmot, "
	commentFooterPrefix = "Posted by Marmot, "
)

// callers words each kind of origin in a footer, without characters that Markdown escapes.
var callers = map[pluginsdk.OriginKind]string{
	pluginsdk.OriginTaskRun: "task run ", pluginsdk.OriginChatTurn: "chat turn ", pluginsdk.OriginMCPCall: "MCP call ",
}

// footerLine matches the plugin's creation footer as the last line of a description. Linear may escape Markdown characters in the id when it stores the text, so backslashes are allowed.
var footerLine = regexp.MustCompile(`^` + footerPrefix + `(task run|chat turn|MCP call) [!-~]+$`)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
}

func (s *Source) newEngine(rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(s.endpoint, token)
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c.userAgent = fmt.Sprintf("marmot-plugin-linear/tools (origin %s)", origin)
	return &engine{c: c, config: config, origin: origin}, nil
}

func (e *engine) footer(prefix string) string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // the SDK has already refused an origin it can't read
	return "\n\n" + prefix + callers[origin.Kind] + origin.ID
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target:       p.target,
		TargetKind:   p.kind,
		Summary:      p.summary,
		Before:       before,
		After:        after,
		Precondition: p.precondition,
		Warnings:     p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. Linear has no conditional writes, so the check is a fresh read of the issue's updatedAt just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return e.read(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target:     p.target,
		TargetKind: p.kind,
		Summary:    p.summary,
		Before:     before,
		After:      after,
		Undo:       undo,
		Warnings:   p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	// With no team allowed, every write is refused before Linear is asked anything.
	if len(e.config.Tools.Teams) == 0 {
		return nil, fmt.Errorf("%s changes issues, and no team is allowed, so every change is %w: allow teams in tools.teams", req.Tool, ErrOutOfScope)
	}
	switch req.Tool {
	case toolCreateIssue:
		return e.createIssue(ctx, req)
	case toolDeleteIssue:
		return e.deleteIssue(ctx, req)
	case toolAddComment:
		return e.addComment(ctx, req)
	case toolTransitionIssue:
		return e.transitionIssue(ctx, req)
	case toolAssignIssue:
		return e.assignIssue(ctx, req)
	case toolSetPriority:
		return e.setPriority(ctx, req)
	case toolAddLabel:
		return e.changeLabel(ctx, req, true)
	case toolRemoveLabel:
		return e.changeLabel(ctx, req, false)
	case toolLinkIssues:
		return e.link(ctx, req, true)
	case toolUnlinkIssues:
		return e.link(ctx, req, false)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// GraphQL shapes the tools read.

type idName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type toolUser struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Active      bool   `json:"active"`
}

type toolState struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type toolTeam struct {
	ID         string `json:"id"`
	Key        string `json:"key"`
	Visibility string `json:"visibility"`
}

type relation struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	RelatedIssue *struct {
		ID         string   `json:"id"`
		Identifier string   `json:"identifier"`
		Team       toolTeam `json:"team"`
	} `json:"relatedIssue"`
}

type toolComment struct {
	ID        string    `json:"id"`
	Body      string    `json:"body"`
	CreatedAt string    `json:"createdAt"`
	User      *toolUser `json:"user"`
}

type toolIssue struct {
	ID          string    `json:"id"`
	Identifier  string    `json:"identifier"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	URL         string    `json:"url"`
	Priority    float64   `json:"priority"`
	CreatedAt   string    `json:"createdAt"`
	UpdatedAt   string    `json:"updatedAt"`
	Team        toolTeam  `json:"team"`
	State       toolState `json:"state"`
	Assignee    *toolUser `json:"assignee"`
	Project     *idName   `json:"project"`
	Labels      struct {
		Nodes []idName `json:"nodes"`
	} `json:"labels"`
	Relations struct {
		Nodes []relation `json:"nodes"`
	} `json:"relations"`
	Comments struct {
		Nodes []toolComment `json:"nodes"`
	} `json:"comments"`
}

const toolIssueFields = `
    id identifier title description url priority createdAt updatedAt
    team { id key visibility }
    state { id name type }
    assignee { id name displayName }
    project { id name }
    labels(first: 50) { nodes { id name } }
    relations(first: 50) { nodes { id type relatedIssue { id identifier team { id key visibility } } } }`

const toolIssueQuery = `query ToolIssue($id: String!) {
  issue(id: $id) {` + toolIssueFields + `
  }
}`

const getIssueQuery = `query GetIssue($id: String!, $comments: Int!) {
  issue(id: $id) {` + toolIssueFields + `
    comments(first: $comments, orderBy: createdAt) { nodes { id body createdAt user { id name displayName } } }
  }
}`

// mayRead reports whether a team's issues may be read: what discovery may read, and the teams the tools' own settings name.
func (e *engine) mayRead(t toolTeam) bool {
	return e.config.openTeam(t.Key, t.Visibility) || e.config.Tools.writable(t.Key)
}

func (e *engine) issue(ctx context.Context, id string) (*toolIssue, error) {
	return e.queryIssue(ctx, toolIssueQuery, id, map[string]any{"id": id})
}

// queryIssue reads one issue. One of a private team the pipeline does not name is not found, and neither it nor its relations to such issues are told of.
func (e *engine) queryIssue(ctx context.Context, query, id string, vars map[string]any) (*toolIssue, error) {
	var out struct {
		Issue *toolIssue `json:"issue"`
	}
	if err := e.c.query(ctx, query, vars, &out); err != nil && !absent(err) {
		return nil, err
	}
	if out.Issue == nil || out.Issue.ID == "" || !e.mayRead(out.Issue.Team) {
		return nil, fmt.Errorf("issue %s: %w", id, ErrNotFound)
	}
	out.Issue.Relations.Nodes = slices.DeleteFunc(out.Issue.Relations.Nodes, func(r relation) bool {
		return r.RelatedIssue != nil && !e.mayRead(r.RelatedIssue.Team)
	})
	return out.Issue, nil
}

// scopedIssue reads an issue and refuses it unless its team is one tools may change.
func (e *engine) scopedIssue(ctx context.Context, id string) (*toolIssue, error) {
	is, err := e.issue(ctx, id)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.writable(is.Team.Key) {
		return nil, fmt.Errorf("issue %s is in team %s, which is %w: allow it in tools.teams", is.Identifier, is.Team.Key, ErrOutOfScope)
	}
	return is, nil
}

func issueState(is *toolIssue) string {
	return "updated:" + is.UpdatedAt
}

func displayName(u *toolUser) string {
	if u == nil {
		return ""
	}
	if n := oneLine(u.DisplayName); n != "" {
		return n
	}
	return oneLine(u.Name)
}

func (e *engine) teamByKey(ctx context.Context, key string) (*idName, error) {
	var out struct {
		Teams struct {
			Nodes []struct {
				ID   string `json:"id"`
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	if err := e.c.query(ctx, `query ToolTeam($key: String!) {
  teams(first: 2, filter: {key: {eqIgnoreCase: $key}}) { nodes { id key name } }
}`, map[string]any{"key": key}, &out); err != nil {
		return nil, err
	}
	for _, t := range out.Teams.Nodes {
		if strings.EqualFold(t.Key, key) {
			return &idName{ID: t.ID, Name: oneLine(t.Name)}, nil
		}
	}
	return nil, fmt.Errorf("team %s: %w", key, ErrNotFound)
}

// label finds a label by name, ignoring case, among the team's own labels and the workspace's. A team label wins over a workspace label of the same name.
func (e *engine) label(ctx context.Context, teamID, name string) (*idName, error) {
	var out struct {
		IssueLabels struct {
			Nodes []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Team *struct {
					ID string `json:"id"`
				} `json:"team"`
			} `json:"nodes"`
		} `json:"issueLabels"`
	}
	if err := e.c.query(ctx, `query ToolLabel($name: String!) {
  issueLabels(first: 50, filter: {name: {eqIgnoreCase: $name}}) { nodes { id name team { id } } }
}`, map[string]any{"name": name}, &out); err != nil {
		return nil, err
	}
	var workspace *idName
	for _, l := range out.IssueLabels.Nodes {
		if !strings.EqualFold(l.Name, name) {
			continue
		}
		if l.Team != nil && l.Team.ID == teamID {
			return &idName{ID: l.ID, Name: oneLine(l.Name)}, nil
		}
		if l.Team == nil && workspace == nil {
			workspace = &idName{ID: l.ID, Name: oneLine(l.Name)}
		}
	}
	if workspace == nil {
		return nil, fmt.Errorf("label %q of the team or the workspace: %w", name, ErrNotFound)
	}
	return workspace, nil
}

// splitLabels turns the comma-separated labels parameter into distinct names.
func splitLabels(s string) ([]string, error) {
	var names []string
	for _, n := range strings.Split(s, ",") {
		n = oneLine(n)
		if n == "" || slices.ContainsFunc(names, func(m string) bool { return strings.EqualFold(m, n) }) {
			continue
		}
		if len(n) > maxLabelName {
			return nil, fmt.Errorf("labels: %q is longer than %d bytes", n, maxLabelName)
		}
		names = append(names, n)
	}
	if len(names) > maxLabels {
		return nil, fmt.Errorf("labels: name at most %d", maxLabels)
	}
	return names, nil
}

func (e *engine) createIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	key := req.StringParam("team")
	if !e.config.Tools.writable(key) {
		return nil, fmt.Errorf("team %s is %w: allow it in tools.teams", key, ErrOutOfScope)
	}
	team, err := e.teamByKey(ctx, key)
	if err != nil {
		return nil, err
	}
	key = strings.ToUpper(key)
	precondition := "team:" + team.ID
	input := map[string]any{"teamId": team.ID}
	after := map[string]any{"team": key}

	title := oneLine(req.StringParam("title"))
	if title == "" {
		return nil, fmt.Errorf("title: give the issue a title: %w", ErrState)
	}
	description := strings.TrimSpace(strings.TrimSpace(req.StringParam("description")) + e.footer(footerPrefix))
	input["title"], input["description"] = title, description
	after["title"], after["description"] = title, description

	if p := req.StringParam("priority"); p != "" {
		input["priority"] = priorities[p]
		after["priority"] = p
	}
	names, err := splitLabels(req.StringParam("labels"))
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		var ids, kept []string
		for _, n := range names {
			l, err := e.label(ctx, team.ID, n)
			if err != nil {
				return nil, err
			}
			ids = append(ids, l.ID)
			kept = append(kept, l.Name)
		}
		input["labelIds"] = ids
		after["labels"] = kept
		precondition += "/labels:" + strings.Join(ids, ",")
	}
	if pid := req.StringParam("project_id"); pid != "" {
		proj, err := e.project(ctx, pid, team.ID)
		if err != nil {
			return nil, err
		}
		input["projectId"] = proj.ID
		after["project"] = proj.Name
		precondition += "/project:" + proj.ID
	}

	p := &prepared{
		target:       "team/" + key,
		kind:         kindTeam,
		summary:      fmt.Sprintf("Create issue %q in team %s", title, key),
		after:        after,
		precondition: precondition,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			IssueCreate struct {
				Success bool `json:"success"`
				Issue   *struct {
					ID         string `json:"id"`
					Identifier string `json:"identifier"`
					URL        string `json:"url"`
				} `json:"issue"`
			} `json:"issueCreate"`
		}
		if err := e.c.mutate(ctx, `mutation IssueCreate($input: IssueCreateInput!) {
  issueCreate(input: $input) { success issue { id identifier url } }
}`, map[string]any{"input": input}, &out); err != nil {
			return nil, nil, err
		}
		if !out.IssueCreate.Success || out.IssueCreate.Issue == nil {
			return nil, nil, fmt.Errorf("Linear did not create the issue")
		}
		is := out.IssueCreate.Issue
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteIssue, Params: map[string]any{"issue": is.Identifier}}
		return map[string]string{"issue_id": is.ID, "identifier": is.Identifier, "url": is.URL}, undo, nil
	}
	return p, nil
}

func (e *engine) project(ctx context.Context, id, teamID string) (*idName, error) {
	var out struct {
		Project *struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Teams struct {
				Nodes []toolTeam `json:"nodes"`
			} `json:"teams"`
		} `json:"project"`
	}
	if err := e.c.query(ctx, `query ToolProject($id: String!) {
  project(id: $id) { id name teams(first: 50) { nodes { id key visibility } } }
}`, map[string]any{"id": id}, &out); err != nil && !absent(err) {
		return nil, err
	}
	// As in discovery, a project is there to be read when one of its teams is.
	if out.Project == nil || out.Project.ID == "" || !slices.ContainsFunc(out.Project.Teams.Nodes, e.mayRead) {
		return nil, fmt.Errorf("project %s: %w", id, ErrNotFound)
	}
	for _, t := range out.Project.Teams.Nodes {
		if t.ID == teamID {
			return &idName{ID: out.Project.ID, Name: oneLine(out.Project.Name)}, nil
		}
	}
	return nil, fmt.Errorf("project %s is not a project of the team: %w", id, ErrState)
}

// ownDescription returns an issue's description without the plugin's footer, and whether it carries the footer at all.
func ownDescription(description string) (string, bool) {
	text := strings.TrimRight(description, " \n")
	i := strings.LastIndex(text, "\n")
	last := strings.ReplaceAll(text[i+1:], `\`, "")
	if !footerLine.MatchString(last) {
		return "", false
	}
	if i < 0 {
		return "", true
	}
	return strings.TrimSpace(text[:i]), true
}

func (e *engine) deleteIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue"))
	if err != nil {
		return nil, err
	}
	text, ours := ownDescription(is.Description)
	if !ours {
		return nil, fmt.Errorf("issue %s is %w", is.Identifier, ErrNotOurs)
	}
	p := &prepared{
		target:       "issue/" + is.Identifier,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Delete issue %s %q from team %s", is.Identifier, oneLine(is.Title), is.Team.Key),
		before:       map[string]any{"title": oneLine(is.Title), "description": is.Description, "state": is.State.Name},
		precondition: issueState(is),
		warnings:     []string{"Comments and attachments on the issue go to the trash with it; undoing creates a new issue with the same title, description, priority, labels and project."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			IssueDelete struct {
				Success bool `json:"success"`
			} `json:"issueDelete"`
		}
		if err := e.c.mutate(ctx, `mutation IssueDelete($id: String!) {
  issueDelete(id: $id) { success }
}`, map[string]any{"id": is.ID}, &out); err != nil {
			return nil, nil, err
		}
		if !out.IssueDelete.Success {
			return nil, nil, fmt.Errorf("Linear did not delete issue %s", is.Identifier)
		}
		params := map[string]any{"team": is.Team.Key, "title": capText(oneLine(is.Title), maxTitle)}
		if text != "" {
			params["description"] = capText(text, maxBody)
		}
		if is.Priority != 0 {
			params["priority"] = priorityName(is.Priority)
		}
		var labels []string
		for _, l := range is.Labels.Nodes {
			if n := oneLine(l.Name); n != "" && !strings.Contains(n, ",") && len(labels) < maxLabels {
				labels = append(labels, n)
			}
		}
		if s := strings.Join(labels, ","); s != "" && len(s) <= maxLabelsList {
			params["labels"] = s
		}
		if is.Project != nil && is.Project.ID != "" {
			params["project_id"] = is.Project.ID
		}
		return map[string]string{"deleted": is.Identifier}, &pluginsdk.ToolRequest{Tool: toolCreateIssue, Params: params}, nil
	}
	return p, nil
}

func (e *engine) addComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue"))
	if err != nil {
		return nil, err
	}
	body := strings.TrimSpace(req.StringParam("body")) + e.footer(commentFooterPrefix)
	p := &prepared{
		target:       "issue/" + is.Identifier,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Comment on issue %s %q", is.Identifier, oneLine(is.Title)),
		after:        map[string]string{"comment": body},
		precondition: issueState(is),
		warnings:     []string{"Linear notifies the issue's subscribers of the comment."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			CommentCreate struct {
				Success bool `json:"success"`
				Comment *struct {
					ID  string `json:"id"`
					URL string `json:"url"`
				} `json:"comment"`
			} `json:"commentCreate"`
		}
		if err := e.c.mutate(ctx, `mutation CommentCreate($input: CommentCreateInput!) {
  commentCreate(input: $input) { success comment { id url } }
}`, map[string]any{"input": map[string]any{"issueId": is.ID, "body": body}}, &out); err != nil {
			return nil, nil, err
		}
		if !out.CommentCreate.Success || out.CommentCreate.Comment == nil {
			return nil, nil, fmt.Errorf("Linear did not add the comment to issue %s", is.Identifier)
		}
		return map[string]string{"comment_id": out.CommentCreate.Comment.ID, "url": out.CommentCreate.Comment.URL}, nil, nil
	}
	return p, nil
}

// updateIssue runs issueUpdate with input and reports whether Linear said it succeeded.
func (e *engine) updateIssue(ctx context.Context, is *toolIssue, input map[string]any) error {
	var out struct {
		IssueUpdate struct {
			Success bool `json:"success"`
		} `json:"issueUpdate"`
	}
	if err := e.c.mutate(ctx, `mutation IssueUpdate($id: String!, $input: IssueUpdateInput!) {
  issueUpdate(id: $id, input: $input) { success }
}`, map[string]any{"id": is.ID, "input": input}, &out); err != nil {
		return err
	}
	if !out.IssueUpdate.Success {
		return fmt.Errorf("Linear did not update issue %s", is.Identifier)
	}
	return nil
}

func (e *engine) transitionIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue"))
	if err != nil {
		return nil, err
	}
	want := oneLine(req.StringParam("state"))
	var out struct {
		Team *struct {
			States struct {
				Nodes []toolState `json:"nodes"`
			} `json:"states"`
		} `json:"team"`
	}
	if err := e.c.query(ctx, `query ToolStates($team: String!) {
  team(id: $team) { states(first: 100) { nodes { id name type } } }
}`, map[string]any{"team": is.Team.ID}, &out); err != nil {
		return nil, err
	}
	if out.Team == nil {
		return nil, fmt.Errorf("team %s: %w", is.Team.Key, ErrNotFound)
	}
	i := slices.IndexFunc(out.Team.States.Nodes, func(s toolState) bool { return strings.EqualFold(oneLine(s.Name), want) })
	if i < 0 {
		return nil, fmt.Errorf("workflow state %q of team %s: %w", want, is.Team.Key, ErrNotFound)
	}
	to := out.Team.States.Nodes[i]
	if to.ID == is.State.ID {
		return nil, fmt.Errorf("issue %s is already in state %q: %w", is.Identifier, oneLine(to.Name), ErrState)
	}
	from := is.State
	p := &prepared{
		target:       "issue/" + is.Identifier,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Move issue %s %q from %q to %q", is.Identifier, oneLine(is.Title), oneLine(from.Name), oneLine(to.Name)),
		before:       map[string]string{"state": oneLine(from.Name), "state_type": from.Type},
		after:        map[string]string{"state": oneLine(to.Name), "state_type": to.Type},
		precondition: issueState(is) + "/state:" + from.ID,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.updateIssue(ctx, is, map[string]any{"stateId": to.ID}); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolTransitionIssue, Params: map[string]any{"issue": is.Identifier, "state": capText(oneLine(from.Name), maxStateName)}}
		return map[string]string{"state": oneLine(to.Name), "state_type": to.Type}, undo, nil
	}
	return p, nil
}

var uuidPattern = regexp.MustCompile(`^` + uuidChars + `$`)

// user finds an active user by ID or display name.
func (e *engine) user(ctx context.Context, who string) (*toolUser, error) {
	if uuidPattern.MatchString(who) {
		var out struct {
			User *toolUser `json:"user"`
		}
		if err := e.c.query(ctx, `query ToolUser($id: String!) {
  user(id: $id) { id name displayName active }
}`, map[string]any{"id": who}, &out); err != nil {
			return nil, err
		}
		if out.User == nil || out.User.ID == "" {
			return nil, fmt.Errorf("user %s: %w", who, ErrNotFound)
		}
		if !out.User.Active {
			return nil, fmt.Errorf("user %s is deactivated: %w", who, ErrState)
		}
		return out.User, nil
	}
	var out struct {
		Users struct {
			Nodes []toolUser `json:"nodes"`
		} `json:"users"`
	}
	if err := e.c.query(ctx, `query ToolUsers($name: String!) {
  users(first: 5, filter: {displayName: {eqIgnoreCase: $name}, active: {eq: true}}) { nodes { id name displayName active } }
}`, map[string]any{"name": who}, &out); err != nil {
		return nil, err
	}
	var found []toolUser
	for _, u := range out.Users.Nodes {
		if u.Active && strings.EqualFold(u.DisplayName, who) {
			found = append(found, u)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("active user with display name %q: %w", who, ErrNotFound)
	case 1:
		return &found[0], nil
	}
	return nil, fmt.Errorf("display name %q names %d users; give the user's ID: %w", who, len(found), ErrState)
}

func (e *engine) assignIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue"))
	if err != nil {
		return nil, err
	}
	who := strings.TrimSpace(req.StringParam("assignee"))
	var to *toolUser
	if !strings.EqualFold(who, unassigned) {
		if to, err = e.user(ctx, who); err != nil {
			return nil, err
		}
	}
	fromID, toID := "", ""
	if is.Assignee != nil {
		fromID = is.Assignee.ID
	}
	if to != nil {
		toID = to.ID
	}
	if fromID == toID {
		return nil, fmt.Errorf("issue %s already has that assignee: %w", is.Identifier, ErrState)
	}
	name := func(u *toolUser) string {
		if u == nil {
			return "nobody"
		}
		return displayName(u)
	}
	p := &prepared{
		target:       "issue/" + is.Identifier,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Assign issue %s %q to %s instead of %s", is.Identifier, oneLine(is.Title), name(to), name(is.Assignee)),
		before:       map[string]string{"assignee": name(is.Assignee)},
		after:        map[string]string{"assignee": name(to)},
		precondition: issueState(is) + "/assignee:" + fromID,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var value any
		if toID != "" {
			value = toID
		}
		if err := e.updateIssue(ctx, is, map[string]any{"assigneeId": value}); err != nil {
			return nil, nil, err
		}
		back := unassigned
		if fromID != "" {
			back = fromID
		}
		undo := &pluginsdk.ToolRequest{Tool: toolAssignIssue, Params: map[string]any{"issue": is.Identifier, "assignee": back}}
		return map[string]string{"assignee": name(to)}, undo, nil
	}
	return p, nil
}

func (e *engine) setPriority(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue"))
	if err != nil {
		return nil, err
	}
	to := req.StringParam("priority")
	from := priorityName(is.Priority)
	if from == to {
		return nil, fmt.Errorf("issue %s is already at priority %s: %w", is.Identifier, to, ErrState)
	}
	p := &prepared{
		target:       "issue/" + is.Identifier,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Set the priority of issue %s %q to %s instead of %s", is.Identifier, oneLine(is.Title), to, from),
		before:       map[string]string{"priority": from},
		after:        map[string]string{"priority": to},
		precondition: issueState(is),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.updateIssue(ctx, is, map[string]any{"priority": priorities[to]}); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolSetPriority, Params: map[string]any{"issue": is.Identifier, "priority": from}}
		return map[string]string{"priority": to}, undo, nil
	}
	return p, nil
}

func (e *engine) changeLabel(ctx context.Context, req pluginsdk.ToolRequest, add bool) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue"))
	if err != nil {
		return nil, err
	}
	name := oneLine(req.StringParam("label"))
	i := slices.IndexFunc(is.Labels.Nodes, func(l idName) bool { return strings.EqualFold(oneLine(l.Name), name) })
	var l *idName
	switch {
	case add && i >= 0:
		return nil, fmt.Errorf("issue %s already has label %q: %w", is.Identifier, name, ErrState)
	case !add && i < 0:
		return nil, fmt.Errorf("issue %s has no label %q: %w", is.Identifier, name, ErrState)
	case add:
		if l, err = e.label(ctx, is.Team.ID, name); err != nil {
			return nil, err
		}
	default:
		l = &idName{ID: is.Labels.Nodes[i].ID, Name: oneLine(is.Labels.Nodes[i].Name)}
	}
	var before, after []string
	for _, x := range is.Labels.Nodes {
		before = append(before, oneLine(x.Name))
		if add || x.ID != l.ID {
			after = append(after, oneLine(x.Name))
		}
	}
	verb, mutation, field, inverse := "Add label %q to", "issueAddLabel", "issueAddLabel", toolRemoveLabel
	if add {
		after = append(after, l.Name)
	} else {
		verb, mutation, field, inverse = "Remove label %q from", "issueRemoveLabel", "issueRemoveLabel", toolAddLabel
	}
	p := &prepared{
		target:       "issue/" + is.Identifier,
		kind:         kindIssue,
		summary:      fmt.Sprintf(verb+" issue %s %q", l.Name, is.Identifier, oneLine(is.Title)),
		before:       map[string][]string{"labels": before},
		after:        map[string][]string{"labels": after},
		precondition: issueState(is) + "/label:" + l.ID,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out map[string]struct {
			Success bool `json:"success"`
		}
		q := fmt.Sprintf(`mutation IssueLabel($id: String!, $labelId: String!) {
  %s(id: $id, labelId: $labelId) { success }
}`, mutation)
		if err := e.c.mutate(ctx, q, map[string]any{"id": is.ID, "labelId": l.ID}, &out); err != nil {
			return nil, nil, err
		}
		if !out[field].Success {
			return nil, nil, fmt.Errorf("Linear did not change the labels of issue %s", is.Identifier)
		}
		undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"issue": is.Identifier, "label": capText(l.Name, maxLabelName)}}
		return map[string][]string{"labels": after}, undo, nil
	}
	return p, nil
}

func (e *engine) link(ctx context.Context, req pluginsdk.ToolRequest, add bool) (*prepared, error) {
	a, err := e.scopedIssue(ctx, req.StringParam("issue"))
	if err != nil {
		return nil, err
	}
	b, err := e.scopedIssue(ctx, req.StringParam("related_issue"))
	if err != nil {
		return nil, err
	}
	if a.ID == b.ID {
		return nil, fmt.Errorf("an issue cannot be linked to itself: %w", ErrState)
	}
	kind := req.StringParam("type")
	find := func(from, to *toolIssue) *relation {
		for i, r := range from.Relations.Nodes {
			if r.Type == kind && r.RelatedIssue != nil && r.RelatedIssue.ID == to.ID {
				return &from.Relations.Nodes[i]
			}
		}
		return nil
	}
	existing := find(a, b)
	precondition := issueState(a) + "/" + issueState(b)
	params := map[string]any{"issue": a.Identifier, "related_issue": b.Identifier, "type": kind}
	p := &prepared{target: "issue/" + a.Identifier, kind: kindIssue}
	if add {
		// A related link reads the same from both sides, so either direction already links them.
		if existing != nil || (kind == "related" && find(b, a) != nil) {
			return nil, fmt.Errorf("issues %s and %s are already linked as %s: %w", a.Identifier, b.Identifier, kind, ErrState)
		}
		p.summary = fmt.Sprintf("Link issue %s to %s as %s", a.Identifier, b.Identifier, kind)
		p.after = map[string]string{"relation": kind, "related_issue": b.Identifier}
		p.precondition = precondition
		p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var out struct {
				IssueRelationCreate struct {
					Success       bool `json:"success"`
					IssueRelation *struct {
						ID string `json:"id"`
					} `json:"issueRelation"`
				} `json:"issueRelationCreate"`
			}
			if err := e.c.mutate(ctx, `mutation IssueRelationCreate($input: IssueRelationCreateInput!) {
  issueRelationCreate(input: $input) { success issueRelation { id } }
}`, map[string]any{"input": map[string]any{"issueId": a.ID, "relatedIssueId": b.ID, "type": kind}}, &out); err != nil {
				return nil, nil, err
			}
			if !out.IssueRelationCreate.Success || out.IssueRelationCreate.IssueRelation == nil {
				return nil, nil, fmt.Errorf("Linear did not link issues %s and %s", a.Identifier, b.Identifier)
			}
			return map[string]string{"relation_id": out.IssueRelationCreate.IssueRelation.ID, "relation": kind, "related_issue": b.Identifier}, &pluginsdk.ToolRequest{Tool: toolUnlinkIssues, Params: params}, nil
		}
		return p, nil
	}
	if existing == nil {
		return nil, fmt.Errorf("issue %s has no %s relation to %s: %w", a.Identifier, kind, b.Identifier, ErrState)
	}
	p.summary = fmt.Sprintf("Unlink issue %s from %s, related as %s", a.Identifier, b.Identifier, kind)
	p.before = map[string]string{"relation": kind, "related_issue": b.Identifier}
	p.precondition = precondition + "/relation:" + existing.ID
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			IssueRelationDelete struct {
				Success bool `json:"success"`
			} `json:"issueRelationDelete"`
		}
		if err := e.c.mutate(ctx, `mutation IssueRelationDelete($id: String!) {
  issueRelationDelete(id: $id) { success }
}`, map[string]any{"id": existing.ID}, &out); err != nil {
			return nil, nil, err
		}
		if !out.IssueRelationDelete.Success {
			return nil, nil, fmt.Errorf("Linear did not unlink issues %s and %s", a.Identifier, b.Identifier)
		}
		return map[string]string{"removed": existing.ID}, &pluginsdk.ToolRequest{Tool: toolLinkIssues, Params: params}, nil
	}
	return p, nil
}

// issueSummary is what the reads return for one issue. People appear by display name only.
type issueSummary struct {
	ID          string           `json:"id"`
	Identifier  string           `json:"identifier"`
	Title       string           `json:"title"`
	URL         string           `json:"url,omitempty"`
	Team        string           `json:"team"`
	State       string           `json:"state"`
	StateType   string           `json:"state_type"`
	Priority    string           `json:"priority"`
	Assignee    string           `json:"assignee,omitempty"`
	Project     string           `json:"project,omitempty"`
	ProjectID   string           `json:"project_id,omitempty"`
	Labels      []string         `json:"labels,omitempty"`
	CreatedAt   string           `json:"created_at,omitempty"`
	UpdatedAt   string           `json:"updated_at,omitempty"`
	Description string           `json:"description,omitempty"`
	Relations   []map[string]any `json:"relations,omitempty"`
	Comments    []map[string]any `json:"comments,omitempty"`
}

func summarise(is *toolIssue, full bool) issueSummary {
	s := issueSummary{
		ID: is.ID, Identifier: is.Identifier, Title: oneLine(is.Title), URL: is.URL, Team: is.Team.Key,
		State: oneLine(is.State.Name), StateType: is.State.Type, Priority: priorityName(is.Priority),
		Assignee: displayName(is.Assignee), CreatedAt: is.CreatedAt, UpdatedAt: is.UpdatedAt,
	}
	if is.Project != nil {
		s.Project, s.ProjectID = oneLine(is.Project.Name), is.Project.ID
	}
	for _, l := range is.Labels.Nodes {
		if n := oneLine(l.Name); n != "" && !slices.Contains(s.Labels, n) {
			s.Labels = append(s.Labels, n)
		}
	}
	if !full {
		return s
	}
	s.Description = capText(stripControl(is.Description), maxDescriptionOutput)
	for _, r := range is.Relations.Nodes {
		if r.RelatedIssue != nil {
			s.Relations = append(s.Relations, map[string]any{"type": r.Type, "issue": r.RelatedIssue.Identifier})
		}
	}
	comments := slices.Clone(is.Comments.Nodes)
	sort.SliceStable(comments, func(i, j int) bool { return comments[i].CreatedAt > comments[j].CreatedAt })
	for _, c := range comments {
		s.Comments = append(s.Comments, map[string]any{
			"author": displayName(c.User), "created_at": c.CreatedAt, "body": capText(stripControl(c.Body), maxCommentOutput),
		})
	}
	return s
}

// searchFilter builds the IssueFilter for search_issues from its typed parameters; the caller never writes GraphQL. It asks only for the teams mayRead lets through, so that issues of other teams take no places in the answer.
func (e *engine) searchFilter(req pluginsdk.ToolRequest) map[string]any {
	var and []any
	if v := req.StringParam("team"); v != "" {
		and = append(and, map[string]any{"team": map[string]any{"key": map[string]any{"eqIgnoreCase": v}}})
	}
	if v := oneLine(req.StringParam("state")); v != "" {
		and = append(and, map[string]any{"state": map[string]any{"name": map[string]any{"eqIgnoreCase": v}}})
	}
	if v := req.StringParam("state_type"); v != "" {
		and = append(and, map[string]any{"state": map[string]any{"type": map[string]any{"eq": v}}})
	}
	if v := oneLine(req.StringParam("label")); v != "" {
		and = append(and, map[string]any{"labels": map[string]any{"some": map[string]any{"name": map[string]any{"eqIgnoreCase": v}}}})
	}
	if v := req.StringParam("priority"); v != "" {
		and = append(and, map[string]any{"priority": map[string]any{"eq": priorities[v]}})
	}
	if v := oneLine(req.StringParam("text")); v != "" {
		and = append(and, map[string]any{"or": []any{
			map[string]any{"title": map[string]any{"containsIgnoreCase": v}},
			map[string]any{"description": map[string]any{"containsIgnoreCase": v}},
		}})
	}
	teams := []any{map[string]any{"visibility": map[string]any{"eq": "public"}}}
	for _, k := range slices.Concat(e.config.Teams, e.config.Tools.Teams) {
		teams = append(teams, map[string]any{"key": map[string]any{"eqIgnoreCase": k}})
	}
	and = append(and, map[string]any{"team": map[string]any{"or": teams}})
	return map[string]any{"and": and}
}

const searchIssuesQuery = `query SearchIssues($filter: IssueFilter, $first: Int!, $after: String) {
  issues(first: $first, after: $after, orderBy: updatedAt, filter: $filter) {
    nodes {
      id identifier title url priority createdAt updatedAt
      team { id key visibility }
      state { id name type }
      assignee { id name displayName }
      project { id name }
      labels(first: 20) { nodes { id name } }
    }
    pageInfo { hasNextPage endCursor }
  }
}`

// maxSearchPages bounds how often a search asks for more in place of issues of private teams.
const maxSearchPages = 5

// searchIssues lists the issues a search finds and whether there are more, without those of private teams the pipeline does not name. It reads on when it left some out, or to see whether any that may be read come after a full list, so that neither the number of issues nor "more" gives the others away.
func (e *engine) searchIssues(ctx context.Context, filter map[string]any, limit int) ([]issueSummary, bool, error) {
	list := make([]issueSummary, 0, limit)
	vars := map[string]any{"filter": filter, "first": limit}
	for range maxSearchPages {
		var out struct {
			Issues connection[toolIssue] `json:"issues"`
		}
		if err := e.c.query(ctx, searchIssuesQuery, vars, &out); err != nil {
			return nil, false, err
		}
		left := false
		for i := range out.Issues.Nodes {
			is := &out.Issues.Nodes[i]
			if !e.mayRead(is.Team) {
				left = true
				continue
			}
			if len(list) == limit {
				return list, true, nil
			}
			list = append(list, summarise(is, false))
		}
		next := out.Issues.PageInfo
		if !next.HasNextPage || next.EndCursor == "" || next.EndCursor == vars["after"] {
			return list, false, nil
		}
		if len(list) < limit && !left {
			return list, true, nil
		}
		vars["after"], vars["first"] = next.EndCursor, pageSize
	}
	return list, true, nil
}

// read answers a read tool. Titles, descriptions and comments are written by people, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target string
		output any
	)
	switch req.Tool {
	case toolGetIssue:
		n, ok := req.IntParam("comments")
		if !ok {
			n = defaultComments
		}
		id := req.StringParam("issue")
		is, err := e.queryIssue(ctx, getIssueQuery, id, map[string]any{"id": id, "comments": n})
		if err != nil {
			return nil, err
		}
		target = "issue/" + is.Identifier
		output = summarise(is, true)
	case toolSearchIssues:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultSearchLimit
		}
		list, more, err := e.searchIssues(ctx, e.searchFilter(req), int(limit))
		if err != nil {
			return nil, err
		}
		target = "issues"
		output = map[string]any{"issues": list, "more": more}
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kindIssue, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}
