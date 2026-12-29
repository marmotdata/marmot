package freshdesk

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// footerPrefix starts the line the plugin appends to every note it writes, naming the task run.
	footerPrefix       = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin
	defaultSearchLimit = 10
	maxSnippetBytes    = 500
)

// Ticket statuses, as Freshdesk numbers them.
const (
	statusResolved = 4
	statusClosed   = 5
)

// ticket holds the fields of a ticket the tools and trigger use. The requester, the description and every address on the ticket are never decoded.
type ticket struct {
	ID        int64  `json:"id"`
	Subject   string `json:"subject"`
	Status    int    `json:"status"`
	Priority  int    `json:"priority"`
	Type      string `json:"type"`
	GroupID   *int64 `json:"group_id"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

func derefID(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	acct   account
	origin string
	// open remembers whether what a folder holds may be read, by the folder's ID.
	open map[int64]bool
	// refused says whether Freshdesk did not let the key read one of those folders.
	refused bool
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, acct, err := s.loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-freshdesk/tools (origin %s)", origin))
	return &engine{c: c, config: config, acct: acct, origin: origin, open: map[int64]bool{}}, nil
}

func (e *engine) footer() string {
	return footerPrefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: before, After: after,
		Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. Freshdesk has no conditional update, so the check reads the target again just before the write.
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: before, After: after, Undo: undo, Warnings: p.warnings,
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
	case toolAddNote:
		return e.addNote(ctx, req)
	case toolAssignGroup:
		return e.assignGroup(ctx, req)
	case toolUpdateArticle:
		return e.updateArticle(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func ticketPath(tid string) string { return "/api/v2/tickets/" + url.PathEscape(tid) }

// scopedTicket reads a ticket and refuses it unless its group is one tools may use.
func (e *engine) scopedTicket(ctx context.Context, tid string) (ticket, error) {
	var t ticket
	if err := e.c.get(ctx, endpoint(e.acct.base, ticketPath(tid), nil), &t); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
			return t, fmt.Errorf("ticket %s: %w", tid, ErrNotFound)
		}
		return t, err
	}
	if t.ID == 0 {
		return t, fmt.Errorf("ticket %s: %w", tid, ErrNotFound)
	}
	if !e.config.Tools.allowedGroup(derefID(t.GroupID)) {
		return t, fmt.Errorf("ticket %s is in a group that is %w: allow it in tools.groups", tid, ErrOutOfScope)
	}
	return t, nil
}

func ticketVersion(t ticket) string { return "updated:" + t.UpdatedAt }

// noteHTML turns the note's plain text into the HTML Freshdesk stores, escaped so nothing in it is markup.
func noteHTML(text string) string {
	lines := strings.Split(html.EscapeString(text), "\n")
	return "<div>" + strings.Join(lines, "<br>") + "</div>"
}

func (e *engine) addNote(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	t, err := e.scopedTicket(ctx, req.StringParam("ticket_id"))
	if err != nil {
		return nil, err
	}
	if t.Status == statusClosed {
		return nil, fmt.Errorf("ticket %d is closed: %w", t.ID, ErrState)
	}
	note := req.StringParam("note") + e.footer()
	p := &prepared{
		target:       "ticket/" + id(t.ID),
		kind:         kindTicket,
		summary:      fmt.Sprintf("Add a private note to ticket %d", t.ID),
		after:        map[string]string{"private_note": note},
		precondition: ticketVersion(t),
		warnings:     []string{"The plugin cannot delete the note once it is added. Automation rules in the account may run on the update."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			ID int64 `json:"id"`
		}
		body := map[string]any{"body": noteHTML(note), "private": true}
		if err := e.c.write(ctx, http.MethodPost, endpoint(e.acct.base, ticketPath(id(t.ID))+"/notes", nil), body, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"private_note": note, "note_id": id(out.ID)}, nil, nil
	}
	return p, nil
}

func (e *engine) assignGroup(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	newGroup := req.StringParam("group_id")
	gid, _ := strconv.ParseInt(newGroup, 10, 64)
	if !e.config.Tools.allowedGroup(gid) {
		return nil, fmt.Errorf("group %s is %w: allow it in tools.groups", newGroup, ErrOutOfScope)
	}
	t, err := e.scopedTicket(ctx, req.StringParam("ticket_id"))
	if err != nil {
		return nil, err
	}
	if t.Status == statusResolved || t.Status == statusClosed {
		return nil, fmt.Errorf("ticket %d is resolved or closed: %w", t.ID, ErrState)
	}
	oldGroup := id(derefID(t.GroupID))
	if newGroup == oldGroup {
		return nil, fmt.Errorf("ticket %d is already in group %s: %w", t.ID, oldGroup, ErrState)
	}
	p := &prepared{
		target:       "ticket/" + id(t.ID),
		kind:         kindTicket,
		summary:      fmt.Sprintf("Move ticket %d from group %s to %s", t.ID, oldGroup, newGroup),
		before:       map[string]string{"group_id": oldGroup},
		after:        map[string]string{"group_id": newGroup},
		precondition: ticketVersion(t),
		warnings:     []string{"Automation rules in the account may run on the update, and undoing the change does not take back what they did."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out ticket
		if err := e.c.write(ctx, http.MethodPut, endpoint(e.acct.base, ticketPath(id(t.ID)), nil), map[string]any{"group_id": gid}, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolAssignGroup, Params: map[string]any{"ticket_id": id(t.ID), "group_id": oldGroup}}
		return map[string]string{"group_id": newGroup, "updated_at": out.UpdatedAt}, undo, nil
	}
	return p, nil
}

// solution is an article as the tools read it.
type solution struct {
	ID              int64    `json:"id"`
	CategoryID      int64    `json:"category_id"`
	FolderID        int64    `json:"folder_id"`
	Title           string   `json:"title"`
	Description     string   `json:"description"`
	DescriptionText string   `json:"description_text"`
	Status          int      `json:"status"`
	Tags            []string `json:"tags"`
	UpdatedAt       string   `json:"updated_at"`
}

func articlePath(aid string) string { return "/api/v2/solutions/articles/" + url.PathEscape(aid) }

// mayRead reports whether what a folder holds may be read: tools.folders names the folder, or everyone may see it and those it is in up to a category or a named one.
func (e *engine) mayRead(ctx context.Context, folderID int64) (bool, error) {
	var below []int64
	open := false
	for next := folderID; len(below) < maxFolderDepth; {
		known, ok := e.open[next]
		if ok || e.config.Tools.allowedFolder(next) {
			open = known || !ok
			break
		}
		below = append(below, next)
		var f folder
		if err := e.c.get(ctx, endpoint(e.acct.base, "/api/v2/solutions/folders/"+id(next), nil), &f); statusOf(err) == http.StatusForbidden {
			e.refused = true
		} else if err != nil && statusOf(err) != http.StatusNotFound {
			return false, fmt.Errorf("reading who may see a solution folder: %w", err)
		}
		if f.ID != next || !f.open() {
			break
		}
		if next = derefID(f.ParentFolderID); next == 0 {
			open = true
			break
		}
	}
	for _, f := range below {
		e.open[f] = open
	}
	return open, nil
}

func (e *engine) updateArticle(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	aid := req.StringParam("article_id")
	var a solution
	if err := e.c.get(ctx, endpoint(e.acct.base, articlePath(aid), nil), &a); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("article %s: %w", aid, ErrNotFound)
		}
		return nil, err
	}
	if a.ID == 0 {
		return nil, fmt.Errorf("article %s: %w", aid, ErrNotFound)
	}
	if !e.config.Tools.allowedFolder(a.FolderID) {
		if open, err := e.mayRead(ctx, a.FolderID); err != nil {
			return nil, err
		} else if !open || a.Status != articlePublished {
			return nil, fmt.Errorf("article %s: %w", aid, ErrNotFound)
		}
		return nil, fmt.Errorf("article %s is in a folder that is %w: allow it in tools.folders", aid, ErrOutOfScope)
	}
	if len(a.Description) > pluginsdk.MaxLongStringParamLength || len(oneLine(a.Title)) > maxTitle {
		return nil, fmt.Errorf("article %d is too long to restore if undone: %w", a.ID, ErrState)
	}
	oldTitle := oneLine(a.Title)
	title := firstNonEmpty(oneLine(req.StringParam("title")), oldTitle)
	body := req.StringParam("body")
	if title == oldTitle && body == a.Description {
		return nil, fmt.Errorf("article %d already has that title and body: %w", a.ID, ErrState)
	}
	var warnings []string
	if a.Status == articlePublished {
		warnings = append(warnings, "The article is published, so readers of the support portal see the new text at once.")
	}
	p := &prepared{
		target:       "article/" + id(a.ID),
		kind:         kindArticle,
		summary:      fmt.Sprintf("Replace the text of article %d, %q", a.ID, oldTitle),
		before:       map[string]any{"title": oldTitle, "body_bytes": len(a.Description)},
		after:        map[string]any{"title": title, "body_bytes": len(body)},
		precondition: "updated:" + a.UpdatedAt,
		warnings:     warnings,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out solution
		if err := e.c.write(ctx, http.MethodPut, endpoint(e.acct.base, articlePath(id(a.ID)), nil), map[string]any{"title": title, "description": body}, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUpdateArticle, Params: map[string]any{"article_id": id(a.ID), "title": oldTitle, "body": a.Description}}
		return map[string]any{"title": title, "body_bytes": len(body), "updated_at": out.UpdatedAt}, undo, nil
	}
	return p, nil
}

// read answers a read tool. Article text is written by people, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolSearchArticles {
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultSearchLimit
	}
	var results []solution
	if err := e.c.get(ctx, endpoint(e.acct.base, "/api/v2/search/solutions", url.Values{"term": {req.StringParam("query")}}), &results); err != nil {
		return nil, err
	}
	list := make([]map[string]any, 0, min(len(results), int(limit)))
	for _, r := range results {
		if len(list) == int(limit) {
			break
		}
		// Drafts are not published knowledge.
		if r.Status != articlePublished || r.ID == 0 {
			continue
		}
		if open, err := e.mayRead(ctx, r.FolderID); err != nil {
			return nil, err
		} else if !open {
			continue
		}
		text := r.DescriptionText
		if text == "" {
			text = htmlToText(r.Description)
		}
		list = append(list, map[string]any{
			"article_id": id(r.ID), "title": oneLine(r.Title), "folder_id": id(r.FolderID), "category_id": id(r.CategoryID),
			"url": endpoint(e.acct.base, "/support/solutions/articles/"+id(r.ID), nil).String(), "tags": r.Tags,
			"snippet": capText(oneLine(text), maxSnippetBytes), "updated_at": r.UpdatedAt,
		})
	}
	if e.refused {
		// The answer does not say so, since that would tell of a match in a folder the key may not read.
		log.Warn().Msg("Freshdesk did not let the key read a solution folder, so a search left out what it found there. It needs the API key of an agent who may see the solution folders")
	}
	raw, err := json.Marshal(map[string]any{"query": req.StringParam("query"), "articles": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: "solutions", TargetKind: kindArticle, Summary: "Searched solution articles", Output: raw, Untrusted: true}, nil
}
