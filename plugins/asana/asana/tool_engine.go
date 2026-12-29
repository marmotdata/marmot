package asana

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// createdFooterPrefix starts the line the plugin appends to the notes of every task it creates, naming the task run. delete_task refuses tasks without it.
	createdFooterPrefix = "\n\n[Created by Marmot, " + pluginsdk.TaskRunOrigin
	// commentFooterPrefix starts the line the plugin appends to every comment it posts.
	commentFooterPrefix = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin
	toolTaskFields      = "name,notes,completed,resource_subtype,due_on,permalink_url,modified_at,assignee.name,tags.name,memberships.project.name,memberships.section.name,parent.name"
	listTaskFields      = "name,completed,due_on,modified_at,assignee.name"
	// maxTaskDepth is how many tasks above a subtask are read to find its project; Asana nests them five deep.
	maxTaskDepth = 5
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
	// open remembers which projects may be read, and refused which Asana did not let the token look up.
	open    map[string]bool
	refused int
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-asana/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: origin, open: map[string]bool{}}, nil
}

func (e *engine) footer(prefix string) string {
	return prefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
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
	defer e.warnRefused()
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

// Execute runs a read, or a write only if its target is still in the state its plan saw. Asana has no conditional writes, so the check is a fresh read of modified_at just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	defer e.warnRefused()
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
	switch req.Tool {
	case toolCreateTask:
		return e.createTask(ctx, req)
	case toolDeleteTask:
		return e.deleteTask(ctx, req)
	case toolAddComment:
		return e.addComment(ctx, req)
	case toolCompleteTask:
		return e.setCompleted(ctx, req, true)
	case toolUncompleteTask:
		return e.setCompleted(ctx, req, false)
	case toolMoveTask:
		return e.moveTask(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// mayRead reports whether a project's tasks may be read: one that discovery may read, or that the tools' own settings name. One the token cannot see may not.
func (e *engine) mayRead(ctx context.Context, projectID string) (bool, error) {
	if e.config.Tools.writable(projectID) {
		return true, nil
	}
	if open, ok := e.open[projectID]; ok {
		return open, nil
	}
	open, err := e.openProject(ctx, projectID)
	if absent(err) {
		if statusOf(err) == http.StatusForbidden {
			e.refused++
		}
		open, err = false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading who may see an Asana project: %w", err)
	}
	e.open[projectID] = open
	return open, nil
}

// warnRefused logs that Asana refused to say who may see any of the projects asked about, which a missing scope does to all of them.
func (e *engine) warnRefused() {
	if e.refused > 0 && e.refused == len(e.open) {
		log.Warn().Int("projects", e.refused).Msg("Asana did not let the token read who may see any project a tool asked about, so nothing in them is read. The token needs projects:read and teams:read, and full permissions for private projects")
	}
}

// absent reports whether Asana did not give something: it is not there, or the token may not read it.
func absent(err error) bool {
	s := statusOf(err)
	return s == http.StatusNotFound || s == http.StatusForbidden
}

func (e *engine) openProject(ctx context.Context, id string) (bool, error) {
	var p struct {
		project
		Workspace *named `json:"workspace"`
	}
	if err := e.c.get(ctx, "/projects/"+url.PathEscape(id), url.Values{"opt_fields": {"privacy_setting,team.name,workspace.name"}}, &p); err != nil {
		return false, err
	}
	if len(e.config.Workspaces) > 0 && (p.Workspace == nil || !slices.Contains(e.config.Workspaces, p.Workspace.GID)) {
		return false, nil
	}
	if p.Team == nil && len(e.config.Teams) > 0 {
		return false, nil
	}
	if p.Team != nil {
		t := team{GID: p.Team.GID, Name: p.Team.Name}
		err := e.c.get(ctx, "/teams/"+url.PathEscape(p.Team.GID), url.Values{"opt_fields": {teamFields}}, &t)
		if (err == nil || absent(err)) && len(e.config.Teams) > 0 && !e.config.names(t) {
			return false, nil
		}
		if absent(err) && p.PrivacySetting == "public_to_workspace" {
			// The whole workspace may see the project, whatever its team, so a team the token may not read is not needed to tell.
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if !e.config.openTeam(t) {
			return false, nil
		}
		p.forTeam, p.teamGID = e.config.openToTeam(t), t.GID
	}
	return mayCatalogue(ctx, e.c, &p.project)
}

func notFound(kind, id string) error { return fmt.Errorf("%s %s: %w", kind, id, ErrNotFound) }

// task reads a task without the projects that may not be read. A task in none that may be is not found, unless it is a subtask of one that is in such a project.
func (e *engine) task(ctx context.Context, id string) (*task, error) {
	t, err := e.readTask(ctx, id)
	if err != nil {
		return nil, err
	}
	above := t
	for range maxTaskDepth {
		if len(above.Memberships) > 0 || above.Parent == nil {
			break
		}
		if above, err = e.readTask(ctx, above.Parent.GID); err != nil {
			if !errors.Is(err, ErrNotFound) {
				return nil, err
			}
			return nil, notFound("task", id)
		}
	}
	if len(above.Memberships) == 0 {
		return nil, notFound("task", id)
	}
	return t, nil
}

func (e *engine) readTask(ctx context.Context, id string) (*task, error) {
	var t task
	if err := e.c.get(ctx, "/tasks/"+url.PathEscape(id), url.Values{"opt_fields": {toolTaskFields}}, &t); err != nil && !absent(err) {
		return nil, err
	}
	if t.GID == "" {
		return nil, notFound("task", id)
	}
	var open []membership
	for _, m := range t.Memberships {
		if m.Project == nil {
			continue
		}
		ok, err := e.mayRead(ctx, m.Project.GID)
		if err != nil {
			return nil, err
		}
		if ok {
			open = append(open, m)
		}
	}
	if len(t.Memberships) > 0 && len(open) == 0 {
		return nil, notFound("task", id)
	}
	t.Memberships = open
	return &t, nil
}

// scopedTask reads a task and returns it with the first of its projects tools may change, refusing a task in none of them.
func (e *engine) scopedTask(ctx context.Context, id string) (*task, string, string, error) {
	t, err := e.task(ctx, id)
	if err != nil {
		return nil, "", "", err
	}
	for _, m := range t.Memberships {
		if m.Project != nil && e.config.Tools.writable(m.Project.GID) {
			sectionID := ""
			if m.Section != nil {
				sectionID = m.Section.GID
			}
			return t, m.Project.GID, sectionID, nil
		}
	}
	return nil, "", "", fmt.Errorf("task %s is in no project tools may change, so it is %w: allow its project in tools.projects", id, ErrOutOfScope)
}

func taskState(t *task) string {
	return "modified:" + t.ModifiedAt
}

type projectState struct {
	GID        string `json:"gid"`
	Name       string `json:"name"`
	Archived   bool   `json:"archived"`
	ModifiedAt string `json:"modified_at"`
}

type sectionState struct {
	GID     string `json:"gid"`
	Name    string `json:"name"`
	Project *named `json:"project"`
}

// section reads a section and its project. One in a project that may not be read is not found.
func (e *engine) section(ctx context.Context, id string) (*sectionState, error) {
	var s sectionState
	if err := e.c.get(ctx, "/sections/"+url.PathEscape(id), url.Values{"opt_fields": {"name,project.name"}}, &s); err != nil && !absent(err) {
		return nil, err
	}
	if s.GID == "" || s.Project == nil {
		return nil, notFound("section", id)
	}
	open, err := e.mayRead(ctx, s.Project.GID)
	if err != nil {
		return nil, err
	}
	if !open {
		return nil, notFound("section", id)
	}
	return &s, nil
}

func (e *engine) createTask(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	projectID := req.StringParam("project_id")
	sectionID := req.StringParam("section_id")
	if !e.config.Tools.writable(projectID) {
		return nil, fmt.Errorf("project %s is %w: allow it in tools.projects", projectID, ErrOutOfScope)
	}
	var proj projectState
	if err := e.c.get(ctx, "/projects/"+url.PathEscape(projectID), url.Values{"opt_fields": {"name,archived,modified_at"}}, &proj); err != nil {
		return nil, err
	}
	if proj.Archived {
		return nil, fmt.Errorf("project %s is archived: %w", projectID, ErrState)
	}
	precondition := "project:" + proj.ModifiedAt
	where := fmt.Sprintf("project %s", projectID)
	if sectionID != "" {
		sec, err := e.section(ctx, sectionID)
		if err != nil {
			return nil, err
		}
		if sec.Project.GID != projectID {
			return nil, fmt.Errorf("section %s is not in project %s: %w", sectionID, projectID, ErrState)
		}
		precondition += "/section:" + sec.GID
		where = fmt.Sprintf("section %q of project %s", oneLine(sec.Name), projectID)
	}
	name := oneLine(req.StringParam("name"))
	notes := strings.TrimSpace(req.StringParam("notes") + e.footer(createdFooterPrefix))
	p := &prepared{
		target:       "project/" + projectID,
		kind:         kindProject,
		summary:      fmt.Sprintf("Create task %q in %s", name, where),
		after:        map[string]string{"name": name, "notes": notes},
		precondition: precondition,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"name": name, "notes": notes}
		if sectionID != "" {
			body["memberships"] = []map[string]string{{"project": projectID, "section": sectionID}}
		} else {
			body["projects"] = []string{projectID}
		}
		var out task
		if err := e.c.write(ctx, http.MethodPost, "/tasks", body, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteTask, Params: map[string]any{"task_id": out.GID}}
		return map[string]string{"task_id": out.GID, "name": out.Name, "url": out.PermalinkURL}, undo, nil
	}
	return p, nil
}

// ownNotes returns a task's notes without the plugin's footer, and whether they carry the footer at all.
func ownNotes(notes string) (string, bool) {
	i := strings.LastIndex(notes, createdFooterPrefix)
	if strings.HasPrefix(notes, strings.TrimLeft(createdFooterPrefix, "\n")) {
		// Created without notes: the footer is all there is.
		i, notes = 0, "\n\n"+notes
	}
	if i < 0 || !strings.HasSuffix(notes, "]") || strings.Contains(notes[i+len(createdFooterPrefix):], "\n") {
		return "", false
	}
	return notes[:i], true
}

func (e *engine) deleteTask(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	t, projectID, sectionID, err := e.scopedTask(ctx, req.StringParam("task_id"))
	if err != nil {
		return nil, err
	}
	text, ours := ownNotes(t.Notes)
	if !ours {
		return nil, fmt.Errorf("task %s is %w", t.GID, ErrNotOurs)
	}
	p := &prepared{
		target:       "task/" + t.GID,
		kind:         kindTask,
		summary:      fmt.Sprintf("Delete task %q from project %s", oneLine(t.Name), projectID),
		before:       map[string]any{"name": oneLine(t.Name), "notes": t.Notes, "completed": t.Completed},
		precondition: taskState(t),
		warnings:     []string{"Comments and attachments on the task go with it; undoing creates a new task with the same name and notes."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, "/tasks/"+url.PathEscape(t.GID), nil, nil); err != nil {
			return nil, nil, err
		}
		params := map[string]any{"project_id": projectID, "name": capText(oneLine(t.Name), maxTaskNameLength)}
		if sectionID != "" {
			params["section_id"] = sectionID
		}
		if s := strings.TrimSpace(text); s != "" {
			params["notes"] = capText(s, maxTaskNotesLength)
		}
		return map[string]string{"deleted": t.GID}, &pluginsdk.ToolRequest{Tool: toolCreateTask, Params: params}, nil
	}
	return p, nil
}

func (e *engine) addComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	t, projectID, _, err := e.scopedTask(ctx, req.StringParam("task_id"))
	if err != nil {
		return nil, err
	}
	text := req.StringParam("text") + e.footer(commentFooterPrefix)
	p := &prepared{
		target:       "task/" + t.GID,
		kind:         kindTask,
		summary:      fmt.Sprintf("Comment on task %q in project %s", oneLine(t.Name), projectID),
		after:        map[string]string{"comment": text},
		precondition: taskState(t),
		warnings:     []string{"Asana notifies the task's followers of the comment."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			GID  string `json:"gid"`
			Text string `json:"text"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/tasks/"+url.PathEscape(t.GID)+"/stories", map[string]string{"text": text}, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"comment_id": out.GID, "comment": out.Text}, nil, nil
	}
	return p, nil
}

func (e *engine) setCompleted(ctx context.Context, req pluginsdk.ToolRequest, completed bool) (*prepared, error) {
	t, projectID, _, err := e.scopedTask(ctx, req.StringParam("task_id"))
	if err != nil {
		return nil, err
	}
	if t.Completed == completed {
		return nil, fmt.Errorf("task %s is already %s: %w", t.GID, map[bool]string{true: "complete", false: "open"}[completed], ErrState)
	}
	verb, inverse := "Complete", toolUncompleteTask
	if !completed {
		verb, inverse = "Reopen", toolCompleteTask
	}
	p := &prepared{
		target:       "task/" + t.GID,
		kind:         kindTask,
		summary:      fmt.Sprintf("%s task %q in project %s", verb, oneLine(t.Name), projectID),
		before:       map[string]bool{"completed": t.Completed},
		after:        map[string]bool{"completed": completed},
		precondition: taskState(t),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out task
		if err := e.c.write(ctx, http.MethodPut, "/tasks/"+url.PathEscape(t.GID), map[string]bool{"completed": completed}, &out); err != nil {
			return nil, nil, err
		}
		return map[string]bool{"completed": out.Completed}, &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"task_id": t.GID}}, nil
	}
	return p, nil
}

func (e *engine) moveTask(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	taskID := req.StringParam("task_id")
	sec, err := e.section(ctx, req.StringParam("section_id"))
	if err != nil {
		return nil, err
	}
	projectID := sec.Project.GID
	if !e.config.Tools.writable(projectID) {
		return nil, fmt.Errorf("section %s is in project %s, which is %w: allow it in tools.projects", sec.GID, projectID, ErrOutOfScope)
	}
	t, err := e.task(ctx, taskID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(t.Memberships, func(m membership) bool {
		return m.Project != nil && m.Project.GID == projectID
	})
	if i < 0 {
		return nil, fmt.Errorf("task %s is not in project %s, so it cannot move to one of its sections: %w", t.GID, projectID, ErrState)
	}
	from := t.Memberships[i].Section
	if from == nil {
		return nil, fmt.Errorf("Asana did not say which section of project %s task %s is in", projectID, t.GID)
	}
	if from.GID == sec.GID {
		return nil, fmt.Errorf("task %s is already in section %s: %w", t.GID, sec.GID, ErrState)
	}
	p := &prepared{
		target:       "task/" + t.GID,
		kind:         kindTask,
		summary:      fmt.Sprintf("Move task %q from section %q to section %q in project %s", oneLine(t.Name), from.name(), oneLine(sec.Name), projectID),
		before:       map[string]string{"section_id": from.GID, "section": from.name()},
		after:        map[string]string{"section_id": sec.GID, "section": oneLine(sec.Name)},
		precondition: taskState(t) + "/section:" + from.GID,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodPost, "/sections/"+url.PathEscape(sec.GID)+"/addTask", map[string]string{"task": t.GID}, nil); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolMoveTask, Params: map[string]any{"task_id": t.GID, "section_id": from.GID}}
		return map[string]string{"section_id": sec.GID, "section": oneLine(sec.Name)}, undo, nil
	}
	return p, nil
}

// taskSummary is what the reads return for one task. People appear by display name only.
type taskSummary struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	Completed  bool                `json:"completed"`
	Subtype    string              `json:"subtype,omitempty"`
	Assignee   string              `json:"assignee,omitempty"`
	DueOn      string              `json:"due_on,omitempty"`
	ModifiedAt string              `json:"modified_at,omitempty"`
	Tags       []string            `json:"tags,omitempty"`
	Placement  []map[string]string `json:"projects,omitempty"`
	Notes      string              `json:"notes,omitempty"`
	URL        string              `json:"url,omitempty"`
}

func summarise(t *task, withNotes bool) taskSummary {
	s := taskSummary{
		ID: t.GID, Name: oneLine(t.Name), Completed: t.Completed, Subtype: t.ResourceSubtype,
		Assignee: t.Assignee.name(), DueOn: t.DueOn, ModifiedAt: t.ModifiedAt, URL: t.PermalinkURL,
	}
	for _, tg := range t.Tags {
		if n := oneLine(tg.Name); n != "" && !slices.Contains(s.Tags, n) {
			s.Tags = append(s.Tags, n)
		}
	}
	for _, m := range t.Memberships {
		if m.Project == nil {
			continue
		}
		pl := map[string]string{"project_id": m.Project.GID, "project": m.Project.name()}
		if m.Section != nil {
			pl["section_id"], pl["section"] = m.Section.GID, m.Section.name()
		}
		s.Placement = append(s.Placement, pl)
	}
	if withNotes {
		s.Notes = capText(stripControl(t.Notes), maxNotesOutputBytes)
	}
	return s
}

// read answers a read tool. Task names and notes are written by people, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target string
		kind   pluginsdk.TargetKind
		output any
	)
	switch req.Tool {
	case toolGetTask:
		t, err := e.task(ctx, req.StringParam("task_id"))
		if err != nil {
			return nil, err
		}
		target, kind = "task/"+t.GID, kindTask
		output = summarise(t, true)
	case toolListSection:
		sectionID := req.StringParam("section_id")
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultListLimit
		}
		if _, err := e.section(ctx, sectionID); err != nil {
			return nil, err
		}
		q := url.Values{"opt_fields": {listTaskFields}, "limit": {strconv.FormatInt(limit, 10)}}
		if !req.BoolParam("include_completed") {
			q.Set("completed_since", "now")
		}
		raw, err := e.c.read(ctx, "/sections/"+url.PathEscape(sectionID)+"/tasks", q)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data     []task          `json:"data"`
			NextPage json.RawMessage `json:"next_page"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("decoding Asana tasks: %w", err)
		}
		list := make([]taskSummary, 0, len(page.Data))
		for i := range page.Data {
			list = append(list, summarise(&page.Data[i], false))
		}
		more := len(page.NextPage) > 0 && string(page.NextPage) != "null"
		target, kind = "section/"+sectionID, kindSection
		output = map[string]any{"section_id": sectionID, "tasks": list, "more": more}
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}
