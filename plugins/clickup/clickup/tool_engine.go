package clickup

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// commentFooterPrefix starts the line the plugin appends to every comment it posts, naming what asked for it.
const commentFooterPrefix = "\n\n[Posted by Marmot, "

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-clickup/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: origin}, nil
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a write only if its target is still in the state its plan saw. ClickUp has no conditional writes, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	var b, a json.RawMessage
	var err error
	if before != nil {
		if b, err = json.Marshal(before); err != nil {
			return nil, nil, err
		}
	}
	if after != nil {
		if a, err = json.Marshal(after); err != nil {
			return nil, nil, err
		}
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolCreateTask:
		return e.createTask(ctx, req)
	case toolDeleteTask:
		return e.deleteTask(ctx, req)
	case toolChangeStatus:
		return e.changeStatus(ctx, req)
	case toolAddComment:
		return e.addComment(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// digest is a short, opaque precondition over parts.
func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// receipt proves a task was made by create_task with this token: an HMAC keyed by the token, over the task ID. Nothing without the token can make one, so delete_task cannot be pointed at anyone else's task, or at the account's other tasks. A changed token makes older receipts unusable, which only means an old task must be deleted by hand.
func receipt(token, taskID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-clickup task receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(taskID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

// toolList decodes only what the tools need from a list.
type toolList struct {
	ID       flexString   `json:"id"`
	Name     string       `json:"name"`
	Archived bool         `json:"archived"`
	Statuses []taskStatus `json:"statuses"`
}

func (l *toolList) statusNames() []string { return statusNames(l.Statuses) }

// toolTask decodes only what the tools need from a task. Its description, people and custom field values are dropped as the answer is decoded.
type toolTask struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status struct {
		Status string `json:"status"`
	} `json:"status"`
	DateUpdated flexString `json:"date_updated"`
	Archived    bool       `json:"archived"`
	List        *struct {
		ID   flexString `json:"id"`
		Name string     `json:"name"`
	} `json:"list"`
}

func (e *engine) readList(ctx context.Context, id string) (*toolList, error) {
	if err := visible(ctx, e.c, e.config, id, fmt.Errorf("list %s is %w for this token", id, ErrNotFound)); err != nil {
		return nil, err
	}
	var l toolList
	if err := e.c.get(ctx, "/list/"+id, nil, &l); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("list %s is %w for this token", id, ErrNotFound)
		}
		return nil, err
	}
	if string(l.ID) != id {
		return nil, fmt.Errorf("list %s is %w for this token", id, ErrNotFound)
	}
	return &l, nil
}

// scopedTask reads a task and refuses one the token cannot see, one in a list tools may not change and one that is archived.
func (e *engine) scopedTask(ctx context.Context, id string) (*toolTask, error) {
	var t toolTask
	if err := e.c.get(ctx, "/task/"+id, nil, &t); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("task %s is %w for this token", id, ErrNotFound)
		}
		return nil, err
	}
	if t.ID != id || t.List == nil {
		return nil, fmt.Errorf("task %s is %w for this token", id, ErrNotFound)
	}
	if !e.config.Tools.writable(string(t.List.ID)) {
		return nil, fmt.Errorf("task %s is in list %s, which is %w: allow it in tools.lists", id, t.List.ID, ErrOutOfScope)
	}
	if err := visible(ctx, e.c, e.config, string(t.List.ID), fmt.Errorf("task %s is %w for this token", id, ErrNotFound)); err != nil {
		return nil, err
	}
	if t.Archived {
		return nil, fmt.Errorf("task %s is archived: %w", id, ErrState)
	}
	return &t, nil
}

func (e *engine) createTask(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	listID := req.StringParam("list_id")
	if !e.config.Tools.writable(listID) {
		return nil, fmt.Errorf("list %s is %w: allow it in tools.lists", listID, ErrOutOfScope)
	}
	l, err := e.readList(ctx, listID)
	if err != nil {
		return nil, err
	}
	if l.Archived {
		return nil, fmt.Errorf("list %s is archived: %w", listID, ErrState)
	}
	statuses := l.statusNames()
	want := oneLine(req.StringParam("status"))
	if want != "" && !slices.ContainsFunc(statuses, func(s string) bool { return strings.EqualFold(s, want) }) {
		return nil, fmt.Errorf("list %q has no status %q; the tool never adds statuses: %w", oneLine(l.Name), want, ErrState)
	}
	name := oneLine(req.StringParam("name"))
	if name == "" {
		return nil, fmt.Errorf("name is empty once control characters and spaces are dropped: %w", ErrState)
	}
	p := &prepared{
		target:       "list/" + listID,
		kind:         kindList,
		summary:      fmt.Sprintf("Create task %q in list %q", name, oneLine(l.Name)),
		after:        map[string]string{"name": name, "status": want},
		precondition: "list:" + digest(append([]string{fmt.Sprint(l.Archived)}, statuses...)...),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"name": name}
		if want != "" {
			body["status"] = want
		}
		var made struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			URL    string `json:"url"`
			Status struct {
				Status string `json:"status"`
			} `json:"status"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/list/"+listID+"/task", body, &made); err != nil {
			return nil, nil, err
		}
		if !taskIDPattern.MatchString(made.ID) {
			return nil, nil, fmt.Errorf("ClickUp did not return the task it created in list %s", listID)
		}
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteTask, Params: map[string]any{"task_id": made.ID, "receipt": receipt(e.c.token, made.ID)}}
		return map[string]string{"task_id": made.ID, "name": oneLine(made.Name), "status": oneLine(made.Status.Status), "url": made.URL}, undo, nil
	}
	return p, nil
}

func (e *engine) deleteTask(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	taskID := req.StringParam("task_id")
	// The receipt is checked before anything is read, so a task the tools did not make is never looked at.
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.c.token, taskID))) {
		return nil, fmt.Errorf("task %s is %w: the receipt does not match", taskID, ErrNotOurs)
	}
	t, err := e.scopedTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	listID := string(t.List.ID)
	p := &prepared{
		target:       "task/" + t.ID,
		kind:         kindTask,
		summary:      fmt.Sprintf("Delete task %q from list %q", oneLine(t.Name), oneLine(t.List.Name)),
		before:       map[string]string{"name": oneLine(t.Name), "status": oneLine(t.Status.Status)},
		precondition: "task:" + digest(t.Status.Status, string(t.DateUpdated)),
		warnings:     []string{"Undoing creates a new task with the same name and status; ClickUp keeps the deleted task in its trash for a while."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, "/task/"+t.ID, nil, nil); err != nil {
			return nil, nil, err
		}
		params := map[string]any{"list_id": listID, "name": capText(oneLine(t.Name), maxTaskName)}
		if s := capText(oneLine(t.Status.Status), maxStatusLength); s != "" {
			params["status"] = s
		}
		return map[string]string{"deleted": t.ID}, &pluginsdk.ToolRequest{Tool: toolCreateTask, Params: params}, nil
	}
	return p, nil
}

func (e *engine) changeStatus(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	taskID := req.StringParam("task_id")
	want := oneLine(req.StringParam("status"))
	// The scope check reads the task first, so nothing about a list outside the scope is read further.
	t, err := e.scopedTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	l, err := e.readList(ctx, string(t.List.ID))
	if err != nil {
		return nil, err
	}
	statuses := l.statusNames()
	i := slices.IndexFunc(statuses, func(s string) bool { return strings.EqualFold(s, want) })
	if want == "" || i < 0 {
		return nil, fmt.Errorf("list %q has no status %q; the tool never adds statuses: %w", oneLine(l.Name), want, ErrState)
	}
	want = statuses[i]
	previous := oneLine(t.Status.Status)
	if strings.EqualFold(previous, want) {
		return nil, fmt.Errorf("task %s already has status %q: %w", taskID, want, ErrState)
	}
	p := &prepared{
		target:       "task/" + taskID,
		kind:         kindTask,
		summary:      fmt.Sprintf("Change the status of task %q in list %q from %q to %q", oneLine(t.Name), oneLine(l.Name), previous, want),
		before:       map[string]string{"status": previous},
		after:        map[string]string{"status": want},
		precondition: "status:" + digest(previous, string(t.DateUpdated)),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodPut, "/task/"+taskID, map[string]any{"status": want}, nil); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolChangeStatus, Params: map[string]any{"task_id": taskID, "status": capText(previous, maxStatusLength)}}
		return map[string]string{"status": want}, undo, nil
	}
	return p, nil
}

func (e *engine) addComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	t, err := e.scopedTask(ctx, req.StringParam("task_id"))
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(req.StringParam("body")) + commentFooterPrefix + e.origin + "]"
	p := &prepared{
		target:       "task/" + t.ID,
		kind:         kindTask,
		summary:      fmt.Sprintf("Comment on task %q in list %q", oneLine(t.Name), oneLine(t.List.Name)),
		after:        map[string]string{"comment": text},
		precondition: "task:" + digest(fmt.Sprint(t.Archived), string(t.List.ID)),
		warnings:     []string{"ClickUp notifies the task's assignees and watchers of the comment."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res struct {
			ID flexString `json:"id"`
		}
		// Plain text, so the comment shows as written and cannot carry markup.
		if err := e.c.write(ctx, http.MethodPost, "/task/"+t.ID+"/comment", map[string]any{"comment_text": text, "notify_all": false}, &res); err != nil {
			return nil, nil, err
		}
		return map[string]string{"comment_id": string(res.ID), "comment": text}, nil, nil
	}
	return p, nil
}
