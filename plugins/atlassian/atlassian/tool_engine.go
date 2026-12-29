package atlassian

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// issueFooterPrefix starts the line the plugin adds to every issue description and comment it writes for a task run. footerPrefixes gives those for other callers.
	issueFooterPrefix = "Posted by Marmot, task run "
	// createdByProperty is the issue property create_issue sets, by which delete_issue recognises the plugin's own issues.
	createdByProperty = "marmot.created_by"
	// taskRunProperty is the issue property every other issue write sets, naming the task run and tool that last changed the issue.
	taskRunProperty    = "marmot.task_run"
	maxDescriptionRead = 8 << 10
	maxCommentRead     = 2 << 10
	createMetaPage     = 200
	maxCreateMetaPages = 10
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	tools  ToolsConfig
	origin string
	// projects are the projects discovery reads whether they are private or not.
	projects []string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newSiteClient(ctx, config)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c.userAgent = "marmot-plugin-atlassian/tools (origin " + origin + ")"
	return &engine{c: c, tools: config.Tools, origin: origin, projects: config.Projects}, nil
}

// callers words each kind of origin in a footer, without characters that Markdown escapes.
var callers = map[pluginsdk.OriginKind]string{
	pluginsdk.OriginTaskRun: "task run ", pluginsdk.OriginChatTurn: "chat turn ", pluginsdk.OriginMCPCall: "MCP call ",
}

// footerPrefixes returns the start of a footer for every kind of caller, from the one for a task run.
func footerPrefixes(taskRunPrefix string) []string {
	var out []string
	for _, caller := range callers {
		out = append(out, strings.TrimSuffix(taskRunPrefix, callers[pluginsdk.OriginTaskRun])+caller)
	}
	return out
}

func (e *engine) footer(taskRunPrefix string) string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // the SDK has already refused an origin it can't read
	return strings.TrimSuffix(taskRunPrefix, callers[pluginsdk.OriginTaskRun]) + callers[origin.Kind] + origin.ID
}

func (e *engine) issueFooter() string { return e.footer(issueFooterPrefix) }

// stamp is the issue property every issue write sets alongside its change.
func (e *engine) stamp(tool string) map[string]any {
	return map[string]any{"key": taskRunProperty, "value": map[string]any{"origin": e.origin, "tool": tool}}
}

// stampIssue sets the task run property on its own, for a write whose endpoint takes no properties. The change has already happened, so a failure is a warning rather than an error.
func (e *engine) stampIssue(ctx context.Context, key, tool string) []string {
	err := e.c.write(ctx, http.MethodPut, e.c.jira, "/rest/api/3/issue/"+url.PathEscape(key)+"/properties/"+taskRunProperty, nil, e.stamp(tool)["value"], nil)
	if err != nil {
		return []string{fmt.Sprintf("The change was made, but the property naming the task run could not be set on %s: %v", key, err)}
	}
	return nil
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
	// run makes the change; only Execute calls it. It may add warnings.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, warnings []string, err error)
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
	before, after := marshalOrNil(p.before), marshalOrNil(p.after)
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: before, After: after,
		Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw: the state is read again and compared with the plan's precondition just before the write.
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
	afterState, undo, more, err := p.run(ctx)
	if err != nil {
		if statusOf(err) == http.StatusConflict {
			return nil, fmt.Errorf("%s %w", p.target, ErrStale)
		}
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: marshalOrNil(p.before), After: marshalOrNil(afterState),
		Undo: undo, Warnings: append(p.warnings, more...),
	}, nil
}

// marshalOrNil encodes a before or after state. These are maps of strings the plugin built, so encoding cannot fail; a nil state stays empty.
func marshalOrNil(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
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
	case toolAddLabel, toolRemoveLabel:
		return e.changeLabel(ctx, req)
	case toolLinkIssues:
		return e.linkIssues(ctx, req)
	case toolUnlinkIssues:
		return e.unlinkIssues(ctx, req)
	case toolCreateDraft:
		return e.createDraft(ctx, req)
	case toolUpdateDraft:
		return e.updateDraft(ctx, req)
	case toolDeleteDraft:
		return e.deleteDraft(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:40]
}

type issueLink struct {
	ID   string `json:"id"`
	Type struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Inward  string `json:"inward"`
		Outward string `json:"outward"`
	} `json:"type"`
	InwardIssue  *struct{ Key string } `json:"inwardIssue"`
	OutwardIssue *struct{ Key string } `json:"outwardIssue"`
}

// toolIssue is an issue as the tools read it.
type toolIssue struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Status      *struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			StatusCategory struct {
				Key string `json:"key"`
			} `json:"statusCategory"`
		} `json:"status"`
		IssueType *struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Subtask bool   `json:"subtask"`
		} `json:"issuetype"`
		Priority *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"priority"`
		Assignee *jiraUser `json:"assignee"`
		Reporter *jiraUser `json:"reporter"`
		Labels   []string  `json:"labels"`
		Created  string    `json:"created"`
		Updated  string    `json:"updated"`
		Parent   *struct {
			Key string `json:"key"`
		} `json:"parent"`
		Project *struct {
			Key string `json:"key"`
		} `json:"project"`
		Comment *struct {
			Total int `json:"total"`
		} `json:"comment"`
		Subtasks   []struct{ Key string } `json:"subtasks"`
		IssueLinks []issueLink            `json:"issuelinks"`
		issueLimits
	} `json:"fields"`
	Changelog *struct {
		Total     int               `json:"total"`
		Histories []json.RawMessage `json:"histories"`
	} `json:"changelog"`
	Properties map[string]json.RawMessage `json:"properties"`
}

func (is *toolIssue) projectKey() string {
	if is.Fields.Project != nil && is.Fields.Project.Key != "" {
		return is.Fields.Project.Key
	}
	k, _, _ := strings.Cut(is.Key, "-")
	return k
}

func (is *toolIssue) statusName() string {
	if is.Fields.Status == nil {
		return ""
	}
	return is.Fields.Status.Name
}

func issuePath(key string) string { return "/rest/api/3/issue/" + url.PathEscape(key) }

// withCreator asks for the property naming the run that created an issue.
func withCreator() url.Values { return url.Values{"properties": {createdByProperty}} }

// createdBy reports whether the plugin created an issue for a run. It is false unless the property naming the run was asked for.
func (is *toolIssue) createdBy(origin string) bool {
	var by struct {
		Origin string `json:"origin"`
	}
	return json.Unmarshal(is.Properties[createdByProperty], &by) == nil && by.Origin != "" && by.Origin == origin
}

// readIssue reads one issue with the fields asked for, and its project. One that only some may see is not found.
func (e *engine) readIssue(ctx context.Context, key, fields string, extra url.Values) (*toolIssue, error) {
	q := url.Values{"fields": {fields + ",project,updated," + issueLimitFields}}
	for k, v := range extra {
		q[k] = v
	}
	var is toolIssue
	if err := e.c.get(ctx, e.c.jira, issuePath(key), q, &is); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("issue %s: %w", key, errIssueNotFound)
		}
		return nil, err
	}
	// The tools that finish or take back what a run created ask who created an issue, and may act on a limited one of their own run, such as in a project that gives new issues a security level.
	if is.Key == "" || is.Fields.limited() && !is.createdBy(e.origin) {
		return nil, fmt.Errorf("issue %s: %w", key, errIssueNotFound)
	}
	return &is, nil
}

// scopedIssue reads an issue and refuses it unless its project is one tools may use. The refusal goes by the key the caller gave, so it doesn't tell whether the issue is there or which project it was moved to.
func (e *engine) scopedIssue(ctx context.Context, key, fields string, extra url.Values) (*toolIssue, error) {
	is, err := e.readIssue(ctx, key, fields, extra)
	if err == nil && e.tools.projectAllowed(is.projectKey()) {
		return is, nil
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if project := key[:max(0, strings.LastIndex(key, "-"))]; !e.tools.projectAllowed(project) {
		return nil, fmt.Errorf("issue %s: project %s is %w: allow it in tools.jira_projects", key, project, ErrOutOfScope)
	}
	return nil, fmt.Errorf("issue %s: %w", key, errIssueNotFound)
}

// openParent is the key of an issue's parent, or empty when only some may see the parent or that cannot be told.
func (e *engine) openParent(ctx context.Context, is *toolIssue) string {
	if is.Fields.Parent == nil || is.Fields.Parent.Key == "" {
		return ""
	}
	parent, err := e.readIssue(ctx, is.Fields.Parent.Key, "parent", nil)
	if err != nil {
		return ""
	}
	project := parent.projectKey()
	if project == is.projectKey() || e.tools.projectAllowed(project) || slices.Contains(e.projects, project) {
		return parent.Key
	}
	var p jiraProject
	if err := e.c.get(ctx, e.c.jira, "/rest/api/3/project/"+url.PathEscape(project), nil, &p); err != nil || p.IsPrivate {
		return ""
	}
	return parent.Key
}

func issueVersion(is *toolIssue) string { return "updated:" + is.Fields.Updated }

type createMetaField struct {
	Key             string `json:"key"`
	FieldID         string `json:"fieldId"`
	Name            string `json:"name"`
	Required        bool   `json:"required"`
	HasDefaultValue bool   `json:"hasDefaultValue"`
	AllowedValues   []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"allowedValues"`
}

func (f createMetaField) id() string { return firstNonEmpty(f.FieldID, f.Key) }

// createMeta reads the issue types a project's create screen offers, and the fields of the one named.
func (e *engine) createMeta(ctx context.Context, project, typeName string) (string, string, bool, []createMetaField, error) {
	base := "/rest/api/3/issue/createmeta/" + url.PathEscape(project) + "/issuetypes"
	var names []string
	typeID, chosen, subtask := "", "", false
	for page, start := 0, 0; page < maxCreateMetaPages && typeID == ""; page++ {
		var out struct {
			IssueTypes []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Subtask bool   `json:"subtask"`
			} `json:"issueTypes"`
			Total int `json:"total"`
		}
		q := url.Values{"startAt": {strconv.Itoa(start)}, "maxResults": {strconv.Itoa(createMetaPage)}}
		if err := e.c.get(ctx, e.c.jira, base, q, &out); err != nil {
			if statusOf(err) == http.StatusNotFound {
				return "", "", false, nil, fmt.Errorf("project %s: %w", project, errIssueNotFound)
			}
			return "", "", false, nil, err
		}
		for _, t := range out.IssueTypes {
			names = append(names, t.Name)
			if typeID == "" && strings.EqualFold(t.Name, typeName) {
				typeID, chosen, subtask = t.ID, t.Name, t.Subtask
			}
		}
		start += len(out.IssueTypes)
		if len(out.IssueTypes) == 0 || start >= out.Total {
			break
		}
	}
	if typeID == "" {
		return "", "", false, nil, fmt.Errorf("project %s offers no issue type %q; it offers %s: %w", project, typeName, strings.Join(names, ", "), ErrState)
	}
	var fields []createMetaField
	for page, start := 0, 0; page < maxCreateMetaPages; page++ {
		var out struct {
			Fields []createMetaField `json:"fields"`
			Total  int               `json:"total"`
		}
		q := url.Values{"startAt": {strconv.Itoa(start)}, "maxResults": {strconv.Itoa(createMetaPage)}}
		if err := e.c.get(ctx, e.c.jira, base+"/"+url.PathEscape(typeID), q, &out); err != nil {
			return "", "", false, nil, err
		}
		fields = append(fields, out.Fields...)
		start += len(out.Fields)
		if len(out.Fields) == 0 || start >= out.Total {
			break
		}
	}
	return typeID, chosen, subtask, fields, nil
}

func (e *engine) createIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	project := req.StringParam("project_key")
	if !e.tools.projectAllowed(project) {
		return nil, fmt.Errorf("project %s is %w: allow it in tools.jira_projects", project, ErrOutOfScope)
	}
	typeID, typeName, subtask, fields, err := e.createMeta(ctx, project, strings.TrimSpace(req.StringParam("issue_type")))
	if err != nil {
		return nil, err
	}
	byID := map[string]createMetaField{}
	for _, f := range fields {
		byID[f.id()] = f
	}
	summary := oneLine(req.StringParam("summary"))
	if summary == "" {
		return nil, fmt.Errorf("the summary is empty: %w", ErrState)
	}
	set := map[string]any{"project": map[string]any{"key": project}, "issuetype": map[string]any{"id": typeID}, "summary": summary}
	after := map[string]any{"project": project, "issue_type": typeName, "summary": summary}
	description := strings.TrimSpace(req.StringParam("description"))
	if _, ok := byID["description"]; ok {
		set["description"] = textToADF(description, e.issueFooter())
		after["description_bytes"] = len(description)
	} else if description != "" {
		return nil, fmt.Errorf("issue type %s in %s has no description field: %w", typeName, project, ErrState)
	}
	if name := strings.TrimSpace(req.StringParam("priority")); name != "" {
		f, ok := byID["priority"]
		if !ok {
			return nil, fmt.Errorf("issue type %s in %s takes no priority: %w", typeName, project, ErrState)
		}
		i := slices.IndexFunc(f.AllowedValues, func(v struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}) bool {
			return strings.EqualFold(v.Name, name)
		})
		if i < 0 {
			var offered []string
			for _, v := range f.AllowedValues {
				offered = append(offered, v.Name)
			}
			return nil, fmt.Errorf("priority %q is not offered; %s offers %s: %w", name, project, strings.Join(offered, ", "), ErrState)
		}
		set["priority"] = map[string]any{"id": f.AllowedValues[i].ID}
		after["priority"] = f.AllowedValues[i].Name
	}
	parentKey := req.StringParam("parent_key")
	if parentKey != "" {
		if _, ok := byID["parent"]; !ok {
			return nil, fmt.Errorf("issue type %s in %s takes no parent: %w", typeName, project, ErrState)
		}
		if _, err := e.scopedIssue(ctx, parentKey, "summary", nil); err != nil {
			return nil, err
		}
		set["parent"] = map[string]any{"key": parentKey}
		after["parent"] = parentKey
	} else if subtask {
		return nil, fmt.Errorf("issue type %s is a subtask type, so it needs parent_key: %w", typeName, ErrState)
	}
	var missing []string
	var keys []string
	for _, f := range fields {
		keys = append(keys, fmt.Sprintf("%s=%t", f.id(), f.Required && !f.HasDefaultValue))
		if _, given := set[f.id()]; given || !f.Required || f.HasDefaultValue || f.id() == "reporter" {
			continue
		}
		missing = append(missing, firstNonEmpty(f.Name, f.id()))
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("issue type %s in %s requires fields this tool does not set (%s): %w", typeName, project, strings.Join(missing, ", "), ErrState)
	}
	slices.Sort(keys)
	properties := []any{
		map[string]any{"key": createdByProperty, "value": map[string]any{"origin": e.origin}},
		e.stamp(toolCreateIssue),
	}
	p := &prepared{
		target:       "project/" + project,
		kind:         kindProject,
		summary:      fmt.Sprintf("Create a %s in %s: %q", typeName, project, summary),
		after:        after,
		precondition: "createmeta:" + digest(append([]string{typeID}, keys...)...),
		warnings:     []string{"Jira notifies the project's watchers and may run automation rules on the new issue. The undo deletes the issue only while nothing but its creation has happened to it."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		var out struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		}
		if err := e.c.write(ctx, http.MethodPost, e.c.jira, "/rest/api/3/issue", nil, map[string]any{"fields": set, "properties": properties}, &out); err != nil {
			return nil, nil, nil, err
		}
		after["key"] = out.Key
		after["url"] = e.c.site + "/browse/" + url.PathEscape(out.Key)
		return after, &pluginsdk.ToolRequest{Tool: toolDeleteIssue, Params: map[string]any{"issue_key": out.Key}}, nil, nil
	}
	return p, nil
}

func (e *engine) deleteIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	key := req.StringParam("issue_key")
	is, err := e.scopedIssue(ctx, key, "summary,description,issuetype,priority,parent,comment,subtasks,created", url.Values{"expand": {"changelog"}, "properties": {createdByProperty}})
	if err != nil {
		return nil, err
	}
	if raw, ok := is.Properties[createdByProperty]; !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("issue %s is %w, so it is not deleted", is.Key, ErrNotOurs)
	}
	comments := 0
	if is.Fields.Comment != nil {
		comments = is.Fields.Comment.Total
	}
	changes := 0
	if is.Changelog != nil {
		changes = max(is.Changelog.Total, len(is.Changelog.Histories))
	}
	if comments > 0 || changes > 0 || len(is.Fields.Subtasks) > 0 {
		// How many is not said, since some of the comments may be for a role or group only.
		return nil, fmt.Errorf("issue %s has been commented on, changed or given subtasks since it was created, so the plugin will not delete it and creating it cannot be undone: %w", is.Key, ErrState)
	}
	description := withoutFooter(adfToMarkdown(is.Fields.Description), issueFooterPrefix)
	if len(description) > maxIssueText {
		return nil, fmt.Errorf("issue %s's description is too long to create again if undone: %w", is.Key, ErrState)
	}
	undo := map[string]any{"project_key": is.projectKey(), "summary": capText(oneLine(is.Fields.Summary), maxSummary)}
	if is.Fields.IssueType != nil {
		undo["issue_type"] = is.Fields.IssueType.Name
	}
	if description != "" {
		undo["description"] = description
	}
	if is.Fields.Priority != nil && is.Fields.Priority.Name != "" {
		undo["priority"] = is.Fields.Priority.Name
	}
	if is.Fields.Parent != nil && is.Fields.Parent.Key != "" {
		undo["parent_key"] = is.Fields.Parent.Key
	}
	p := &prepared{
		target:       "issue/" + is.Key,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Delete issue %s, %q, which the plugin created", is.Key, oneLine(is.Fields.Summary)),
		before:       map[string]any{"key": is.Key, "summary": oneLine(is.Fields.Summary), "status": is.statusName()},
		after:        map[string]any{"deleted": true},
		precondition: issueVersion(is),
		warnings:     []string{"Jira deletes an issue for good. The undo creates it again under a new key."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		if err := e.c.write(ctx, http.MethodDelete, e.c.jira, issuePath(is.Key), url.Values{"deleteSubtasks": {"false"}}, nil, nil); err != nil {
			return nil, nil, nil, err
		}
		return map[string]any{"deleted": true}, &pluginsdk.ToolRequest{Tool: toolCreateIssue, Params: undo}, nil, nil
	}
	return p, nil
}

func (e *engine) addComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue_key"), "status", withCreator())
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(req.StringParam("text"))
	if text == "" {
		return nil, fmt.Errorf("the comment is empty: %w", ErrState)
	}
	body := textToADF(text, e.issueFooter())
	p := &prepared{
		target:       "issue/" + is.Key,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Comment on %s", is.Key),
		after:        map[string]any{"comment": text + "\n\n" + e.issueFooter()},
		precondition: issueVersion(is),
		warnings:     []string{"Jira notifies the issue's watchers, and the notifications cannot be recalled even if the comment is later deleted."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		var out struct {
			ID string `json:"id"`
		}
		payload := map[string]any{"body": body, "properties": []any{e.stamp(toolAddComment)}}
		if err := e.c.write(ctx, http.MethodPost, e.c.jira, issuePath(is.Key)+"/comment", nil, payload, &out); err != nil {
			return nil, nil, nil, err
		}
		return map[string]any{"comment_id": out.ID}, nil, nil, nil
	}
	return p, nil
}

type transition struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	IsGlobal    bool   `json:"isGlobal"`
	IsAvailable *bool  `json:"isAvailable"`
	To          struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"to"`
	Fields map[string]struct {
		Name            string `json:"name"`
		Required        bool   `json:"required"`
		HasDefaultValue bool   `json:"hasDefaultValue"`
	} `json:"fields"`
}

func (t transition) available() bool { return t.IsAvailable == nil || *t.IsAvailable }

func (e *engine) transitions(ctx context.Context, key string) ([]transition, error) {
	var out struct {
		Transitions []transition `json:"transitions"`
	}
	err := e.c.get(ctx, e.c.jira, issuePath(key)+"/transitions", url.Values{"expand": {"transitions.fields"}}, &out)
	return out.Transitions, err
}

func (e *engine) transitionIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue_key"), "status", withCreator())
	if err != nil {
		return nil, err
	}
	if is.Fields.Status == nil {
		return nil, fmt.Errorf("issue %s has no status: %w", is.Key, ErrState)
	}
	from := *is.Fields.Status
	target := strings.TrimSpace(req.StringParam("to_status"))
	if strings.EqualFold(from.Name, target) {
		return nil, fmt.Errorf("issue %s is already %s: %w", is.Key, from.Name, ErrState)
	}
	all, err := e.transitions(ctx, is.Key)
	if err != nil {
		return nil, err
	}
	var byStatus, byName []transition
	var offered []string
	for _, t := range all {
		if !t.available() {
			continue
		}
		offered = append(offered, fmt.Sprintf("%s (to %s)", t.Name, t.To.Name))
		if strings.EqualFold(t.To.Name, target) {
			byStatus = append(byStatus, t)
		} else if strings.EqualFold(t.Name, target) {
			byName = append(byName, t)
		}
	}
	matches := byStatus
	if len(matches) == 0 {
		matches = byName
	}
	switch {
	case len(matches) == 0:
		return nil, fmt.Errorf("no transition available to issue %s reaches %q; it offers %s: %w", is.Key, target, strings.Join(offered, ", "), ErrState)
	case len(matches) > 1:
		var names []string
		for _, t := range matches {
			names = append(names, t.Name)
		}
		return nil, fmt.Errorf("several transitions reach %q (%s); name the transition instead: %w", target, strings.Join(names, ", "), ErrState)
	}
	t := matches[0]
	var needs []string
	for id, f := range t.Fields {
		if f.Required && !f.HasDefaultValue {
			needs = append(needs, firstNonEmpty(f.Name, id))
		}
	}
	if len(needs) > 0 {
		slices.Sort(needs)
		return nil, fmt.Errorf("transition %s of issue %s requires fields this tool does not set (%s): %w", t.Name, is.Key, strings.Join(needs, ", "), ErrState)
	}
	warning := fmt.Sprintf("Jira lists only the transitions available from where the issue is now, so whether %s leads back to %s is known only after the move; if no transition does, the result carries no undo.", t.To.Name, from.Name)
	if slices.ContainsFunc(all, func(o transition) bool { return o.IsGlobal && o.To.ID == from.ID }) {
		warning = fmt.Sprintf("A global transition leads back to %s, so the move can be undone.", from.Name)
	}
	p := &prepared{
		target:       "issue/" + is.Key,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Move %s from %s to %s by %s", is.Key, from.Name, t.To.Name, t.Name),
		before:       map[string]any{"status": from.Name},
		after:        map[string]any{"status": t.To.Name, "transition": t.Name},
		precondition: issueVersion(is) + ";status:" + from.ID,
		warnings:     []string{warning, "Jira may run automation rules and post functions on the transition, and undoing it does not take back what they did."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		payload := map[string]any{"transition": map[string]any{"id": t.ID}, "properties": []any{e.stamp(toolTransitionIssue)}}
		if err := e.c.write(ctx, http.MethodPost, e.c.jira, issuePath(is.Key)+"/transitions", nil, payload, nil); err != nil {
			return nil, nil, nil, err
		}
		after := map[string]any{"status": t.To.Name}
		back, err := e.transitions(ctx, is.Key)
		if err != nil {
			return after, nil, []string{fmt.Sprintf("The issue moved, but its transitions could not be read to find the way back: %v", err)}, nil
		}
		if slices.ContainsFunc(back, func(o transition) bool { return o.available() && o.To.ID == from.ID }) {
			return after, &pluginsdk.ToolRequest{Tool: toolTransitionIssue, Params: map[string]any{"issue_key": is.Key, "to_status": from.Name}}, nil, nil
		}
		return after, nil, []string{fmt.Sprintf("No transition leads from %s back to %s, so this move cannot be undone by a tool.", t.To.Name, from.Name)}, nil
	}
	return p, nil
}

func accountOf(u *jiraUser) string {
	if u == nil || u.AccountID == "" {
		return unassigned
	}
	return u.AccountID
}

func displayOf(u *jiraUser) string {
	if u == nil {
		return "Unassigned"
	}
	return firstNonEmpty(u.name(), u.AccountID)
}

func (e *engine) assignIssue(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue_key"), "assignee", nil)
	if err != nil {
		return nil, err
	}
	target := req.StringParam("account_id")
	old := accountOf(is.Fields.Assignee)
	if target == old {
		return nil, fmt.Errorf("issue %s already has that assignee: %w", is.Key, ErrState)
	}
	newName := "Unassigned"
	if target != unassigned {
		var users []jiraUser
		q := url.Values{"issueKey": {is.Key}, "accountId": {target}, "maxResults": {"10"}}
		if err := e.c.get(ctx, e.c.jira, "/rest/api/3/user/assignable/search", q, &users); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(users, func(u jiraUser) bool { return u.AccountID == target })
		if i < 0 {
			return nil, fmt.Errorf("issue %s cannot be assigned to account %s: %w", is.Key, target, ErrState)
		}
		newName = displayOf(&users[i])
	}
	var warnings []string
	if old != unassigned {
		warnings = append(warnings, fmt.Sprintf("The undo assigns the issue back to %s, which Jira refuses if they can no longer be assigned it.", displayOf(is.Fields.Assignee)))
	}
	p := &prepared{
		target:       "issue/" + is.Key,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Assign %s to %s", is.Key, newName),
		before:       map[string]any{"assignee": displayOf(is.Fields.Assignee), "account_id": old},
		after:        map[string]any{"assignee": newName, "account_id": target},
		precondition: issueVersion(is) + ";assignee:" + old,
		warnings:     warnings,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		var account any
		if target != unassigned {
			account = target
		}
		if err := e.c.write(ctx, http.MethodPut, e.c.jira, issuePath(is.Key)+"/assignee", nil, map[string]any{"accountId": account}, nil); err != nil {
			return nil, nil, nil, err
		}
		more := e.stampIssue(ctx, is.Key, toolAssignIssue)
		return p.after, &pluginsdk.ToolRequest{Tool: toolAssignIssue, Params: map[string]any{"issue_key": is.Key, "account_id": old}}, more, nil
	}
	return p, nil
}

func (e *engine) changeLabel(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue_key"), "labels", nil)
	if err != nil {
		return nil, err
	}
	label := req.StringParam("label")
	has := slices.Contains(is.Fields.Labels, label)
	add := req.Tool == toolAddLabel
	op, inverse, verb := "add", toolRemoveLabel, "Add"
	if !add {
		op, inverse, verb = "remove", toolAddLabel, "Remove"
	}
	switch {
	case add && has:
		return nil, fmt.Errorf("issue %s already has label %s: %w", is.Key, label, ErrState)
	case !add && !has:
		return nil, fmt.Errorf("issue %s has no label %s: %w", is.Key, label, ErrState)
	}
	after := slices.DeleteFunc(slices.Clone(is.Fields.Labels), func(l string) bool { return l == label })
	if add {
		after = append(after, label)
	}
	p := &prepared{
		target:       "issue/" + is.Key,
		kind:         kindIssue,
		summary:      fmt.Sprintf("%s label %s on %s", verb, label, is.Key),
		before:       map[string]any{"labels": nonNil(is.Fields.Labels)},
		after:        map[string]any{"labels": nonNil(after)},
		precondition: issueVersion(is) + ";labels:" + digest(is.Fields.Labels...),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		payload := map[string]any{
			"update":     map[string]any{"labels": []any{map[string]any{op: label}}},
			"properties": []any{e.stamp(req.Tool)},
		}
		if err := e.c.write(ctx, http.MethodPut, e.c.jira, issuePath(is.Key), nil, payload, nil); err != nil {
			return nil, nil, nil, err
		}
		return p.after, &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"issue_key": is.Key, "label": label}}, nil, nil
	}
	return p, nil
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// linkBetween finds a link of the given type between from and to, in either direction, among from's links.
func linkBetween(links []issueLink, typeID, to string) *issueLink {
	for i := range links {
		l := &links[i]
		if l.Type.ID != typeID {
			continue
		}
		if l.InwardIssue != nil && l.InwardIssue.Key == to || l.OutwardIssue != nil && l.OutwardIssue.Key == to {
			return l
		}
	}
	return nil
}

func (e *engine) linkIssues(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	fromKey, toKey := req.StringParam("from_issue"), req.StringParam("to_issue")
	if fromKey == toKey {
		return nil, fmt.Errorf("an issue cannot be linked to itself: %w", ErrState)
	}
	from, err := e.scopedIssue(ctx, fromKey, "issuelinks", nil)
	if err != nil {
		return nil, err
	}
	to, err := e.scopedIssue(ctx, toKey, "summary", nil)
	if err != nil {
		return nil, err
	}
	var types struct {
		IssueLinkTypes []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Inward  string `json:"inward"`
			Outward string `json:"outward"`
		} `json:"issueLinkTypes"`
	}
	if err := e.c.get(ctx, e.c.jira, "/rest/api/3/issueLinkType", nil, &types); err != nil {
		return nil, err
	}
	want := strings.TrimSpace(req.StringParam("link_type"))
	var names []string
	i := -1
	for j, t := range types.IssueLinkTypes {
		names = append(names, t.Name)
		if i < 0 && strings.EqualFold(t.Name, want) {
			i = j
		}
	}
	if i < 0 {
		return nil, fmt.Errorf("the site has no link type %q; it has %s: %w", want, strings.Join(names, ", "), ErrState)
	}
	lt := types.IssueLinkTypes[i]
	if l := linkBetween(from.Fields.IssueLinks, lt.ID, to.Key); l != nil {
		return nil, fmt.Errorf("%s and %s are already linked by %s (link %s): %w", from.Key, to.Key, lt.Name, l.ID, ErrState)
	}
	p := &prepared{
		target:       "issue/" + from.Key,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Link %s %s %s", from.Key, firstNonEmpty(lt.Outward, lt.Name), to.Key),
		after:        map[string]any{"from_issue": from.Key, "to_issue": to.Key, "link_type": lt.Name},
		precondition: "from:" + from.Fields.Updated + ";to:" + to.Fields.Updated,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		payload := map[string]any{"type": map[string]any{"name": lt.Name}, "outwardIssue": map[string]any{"key": from.Key}, "inwardIssue": map[string]any{"key": to.Key}}
		if err := e.c.write(ctx, http.MethodPost, e.c.jira, "/rest/api/3/issueLink", nil, payload, nil); err != nil {
			return nil, nil, nil, err
		}
		more := e.stampIssue(ctx, from.Key, toolLinkIssues)
		now, err := e.readIssue(ctx, from.Key, "issuelinks", nil)
		if err != nil {
			return p.after, nil, append(more, fmt.Sprintf("The issues were linked, but the new link could not be read back to offer an undo: %v", err)), nil
		}
		l := linkBetween(now.Fields.IssueLinks, lt.ID, to.Key)
		if l == nil || l.ID == "" {
			return p.after, nil, append(more, "The issues were linked, but Jira did not list the new link, so no undo is offered."), nil
		}
		after := map[string]any{"from_issue": from.Key, "to_issue": to.Key, "link_type": lt.Name, "link_id": l.ID}
		return after, &pluginsdk.ToolRequest{Tool: toolUnlinkIssues, Params: map[string]any{"link_id": l.ID}}, more, nil
	}
	return p, nil
}

func (e *engine) unlinkIssues(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("link_id")
	var link issueLink
	if err := e.c.get(ctx, e.c.jira, "/rest/api/3/issueLink/"+url.PathEscape(id), nil, &link); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("issue link %s: %w", id, errIssueNotFound)
		}
		return nil, err
	}
	if link.InwardIssue == nil || link.OutwardIssue == nil {
		return nil, fmt.Errorf("issue link %s: %w", id, errIssueNotFound)
	}
	// The person named the link, so an issue that is not there must not be named to them.
	end := func(key string) (*toolIssue, error) {
		is, err := e.scopedIssue(ctx, key, "summary", nil)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrOutOfScope) {
			return nil, fmt.Errorf("issue link %s: %w", id, errIssueNotFound)
		}
		return is, err
	}
	from, err := end(link.OutwardIssue.Key)
	if err != nil {
		return nil, err
	}
	to, err := end(link.InwardIssue.Key)
	if err != nil {
		return nil, err
	}
	p := &prepared{
		target:       "issue/" + from.Key,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Delete the link %s %s %s", from.Key, firstNonEmpty(link.Type.Outward, link.Type.Name), to.Key),
		before:       map[string]any{"from_issue": from.Key, "to_issue": to.Key, "link_type": link.Type.Name, "link_id": id},
		after:        map[string]any{"deleted": true},
		precondition: "link:" + id + ";from:" + from.Fields.Updated + ";to:" + to.Fields.Updated,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		if err := e.c.write(ctx, http.MethodDelete, e.c.jira, "/rest/api/3/issueLink/"+url.PathEscape(id), nil, nil, nil); err != nil {
			return nil, nil, nil, err
		}
		more := e.stampIssue(ctx, from.Key, toolUnlinkIssues)
		undo := &pluginsdk.ToolRequest{Tool: toolLinkIssues, Params: map[string]any{"from_issue": from.Key, "to_issue": to.Key, "link_type": link.Type.Name}}
		return map[string]any{"deleted": true}, undo, more, nil
	}
	return p, nil
}
