package zendesk

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// footerPrefix starts the line the plugin appends to every note it writes, naming the task run.
	footerPrefix       = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin
	defaultSearchLimit = 10
	maxComments        = 20
	maxCommentBytes    = 2048
)

// ticket holds the fields of a ticket the tools use. Of the people on a ticket only IDs are read here, and only display names are looked up.
type ticket struct {
	ID          int64    `json:"id"`
	Subject     string   `json:"subject"`
	Status      string   `json:"status"`
	Priority    *string  `json:"priority"`
	Type        *string  `json:"type"`
	GroupID     *int64   `json:"group_id"`
	BrandID     int64    `json:"brand_id"`
	AssigneeID  *int64   `json:"assignee_id"`
	RequesterID int64    `json:"requester_id"`
	Tags        []string `json:"tags"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

func derefID(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	acct   account
	// hc is where the article tools' help center is served.
	hc     *url.URL
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, acct, err := s.loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	hc, err := s.brandURL(acct, config.Tools.HelpCenterBrand)
	if err != nil {
		return nil, fmt.Errorf("tools.help_center_brand: %w", err)
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-zendesk/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, acct: acct, hc: hc, origin: origin}, nil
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

// Execute runs a read, or a write only if its target is still in the state its plan saw. Ticket writes also send Zendesk's safe update stamp, so a ticket changed between the check and the write is refused by Zendesk itself.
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
		if statusOf(err) == http.StatusConflict {
			return nil, fmt.Errorf("%s %w", p.target, ErrStale)
		}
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
	case toolUpdateTicket:
		return e.updateTicket(ctx, req)
	case toolCreateDraft:
		return e.createDraft(ctx, req)
	case toolUpdateDraft:
		return e.updateDraft(ctx, req)
	case toolArchiveDraft:
		return e.archiveDraft(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func ticketPath(tid string) string { return "/api/v2/tickets/" + url.PathEscape(tid) }

// readTicket reads one ticket by its number.
func (e *engine) readTicket(ctx context.Context, tid string) (ticket, error) {
	var out struct {
		Ticket ticket `json:"ticket"`
	}
	if err := e.c.get(ctx, endpoint(e.acct.base, ticketPath(tid), nil), &out); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
			return ticket{}, fmt.Errorf("ticket %s: %w", tid, ErrNotFound)
		}
		return ticket{}, err
	}
	if out.Ticket.ID == 0 {
		return ticket{}, fmt.Errorf("ticket %s: %w", tid, ErrNotFound)
	}
	return out.Ticket, nil
}

// scopedTicket reads a ticket and refuses it unless its group or brand is one tools may use.
func (e *engine) scopedTicket(ctx context.Context, tid string) (ticket, error) {
	t, err := e.readTicket(ctx, tid)
	if err != nil {
		return t, err
	}
	if !e.config.Tools.ticketInScope(t) {
		return t, fmt.Errorf("ticket %s is in a group and brand that are %w: allow one in tools.groups or tools.brands", tid, ErrOutOfScope)
	}
	return t, nil
}

func ticketVersion(t ticket) string { return "updated:" + t.UpdatedAt }

// ticketUpdate wraps the fields of a ticket change with Zendesk's safe update, which refuses the change with a 409 when the ticket was updated after the stamp.
func ticketUpdate(t ticket, fields map[string]any) map[string]any {
	fields["safe_update"] = true
	fields["updated_stamp"] = t.UpdatedAt
	return map[string]any{"ticket": fields}
}

func (e *engine) addNote(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	t, err := e.scopedTicket(ctx, req.StringParam("ticket_id"))
	if err != nil {
		return nil, err
	}
	if t.Status == "closed" {
		return nil, fmt.Errorf("ticket %d is closed: %w", t.ID, ErrState)
	}
	note := req.StringParam("note") + e.footer()
	p := &prepared{
		target:       "ticket/" + id(t.ID),
		kind:         kindTicket,
		summary:      fmt.Sprintf("Add an internal note to ticket %d", t.ID),
		after:        map[string]string{"internal_note": note},
		precondition: ticketVersion(t),
		warnings:     []string{"Zendesk keeps comments on the ticket; this note cannot be removed. Triggers in the account may run on the update."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Ticket ticket `json:"ticket"`
		}
		body := ticketUpdate(t, map[string]any{"comment": map[string]any{"body": note, "public": false}})
		if err := e.c.write(ctx, http.MethodPut, endpoint(e.acct.base, ticketPath(id(t.ID)), nil), body, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"internal_note": note, "updated_at": out.Ticket.UpdatedAt}, nil, nil
	}
	return p, nil
}

func (e *engine) updateTicket(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	newStatus, newPriority, newGroup := req.StringParam("status"), req.StringParam("priority"), req.StringParam("group_id")
	if newStatus == "" && newPriority == "" && newGroup == "" {
		return nil, fmt.Errorf("set at least one of status, priority and group_id: %w", ErrState)
	}
	if newGroup != "" && newGroup != none {
		gid, _ := strconv.ParseInt(newGroup, 10, 64)
		if !e.config.Tools.allowedGroup(gid) {
			return nil, fmt.Errorf("group %s is %w: allow it in tools.groups", newGroup, ErrOutOfScope)
		}
	}
	t, err := e.scopedTicket(ctx, req.StringParam("ticket_id"))
	if err != nil {
		return nil, err
	}
	switch t.Status {
	case "solved", "closed", "deleted":
		return nil, fmt.Errorf("ticket %d is %s: %w", t.ID, t.Status, ErrState)
	}
	before, after := map[string]string{}, map[string]string{}
	fields := map[string]any{}
	undo := map[string]any{"ticket_id": id(t.ID)}
	var warnings []string
	if newStatus != "" && newStatus != t.Status {
		before["status"], after["status"] = t.Status, newStatus
		fields["status"] = newStatus
		if t.Status == "new" {
			warnings = append(warnings, "The ticket's status is new, which Zendesk never returns to; the undo leaves the status as it is.")
		} else {
			undo["status"] = t.Status
		}
	}
	if oldPriority := firstNonEmpty(deref(t.Priority), none); newPriority != "" && newPriority != oldPriority {
		before["priority"], after["priority"] = oldPriority, newPriority
		if newPriority == none {
			fields["priority"] = nil
		} else {
			fields["priority"] = newPriority
		}
		undo["priority"] = oldPriority
	}
	oldGroup := none
	if g := derefID(t.GroupID); g != 0 {
		oldGroup = id(g)
	}
	if newGroup != "" && newGroup != oldGroup {
		before["group_id"], after["group_id"] = oldGroup, newGroup
		if newGroup == none {
			fields["group_id"] = nil
		} else {
			gid, _ := strconv.ParseInt(newGroup, 10, 64)
			fields["group_id"] = gid
		}
		undo["group_id"] = oldGroup
		if oldGroup != none && !e.config.Tools.allowedGroup(derefID(t.GroupID)) {
			warnings = append(warnings, "The ticket's current group is not in tools.groups, so the undo will be refused unless it is added.")
		}
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("ticket %d already has those values: %w", t.ID, ErrState)
	}
	warnings = append(warnings, "Triggers in the account may run on the update, and undoing the change does not take back what they did.")
	p := &prepared{
		target:       "ticket/" + id(t.ID),
		kind:         kindTicket,
		summary:      fmt.Sprintf("Update ticket %d: %s", t.ID, describeChange(after)),
		before:       before,
		after:        after,
		precondition: ticketVersion(t),
		warnings:     warnings,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Ticket ticket `json:"ticket"`
		}
		if err := e.c.write(ctx, http.MethodPut, endpoint(e.acct.base, ticketPath(id(t.ID)), nil), ticketUpdate(t, fields), &out); err != nil {
			return nil, nil, err
		}
		var u *pluginsdk.ToolRequest
		if len(undo) > 1 {
			u = &pluginsdk.ToolRequest{Tool: toolUpdateTicket, Params: undo}
		}
		return after, u, nil
	}
	return p, nil
}

func describeChange(after map[string]string) string {
	var parts []string
	for _, k := range []string{"status", "priority", "group_id"} {
		if v, ok := after[k]; ok {
			parts = append(parts, k+" "+v)
		}
	}
	return strings.Join(parts, ", ")
}

// helpArticle is an article as the tools read it.
type helpArticle struct {
	ID           int64  `json:"id"`
	SectionID    int64  `json:"section_id"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	Locale       string `json:"locale"`
	SourceLocale string `json:"source_locale"`
	Draft        bool   `json:"draft"`
	HTMLURL      string `json:"html_url"`
	UpdatedAt    string `json:"updated_at"`
	audience
}

// readable reports whether the tools may speak of an article: not one limited to a user segment, and a draft only in a section tools may write to.
func (e *engine) readable(a helpArticle) bool {
	return !a.restricted() && (!a.Draft || e.config.Tools.allowedSection(a.SectionID))
}

type searchHit struct {
	helpArticle
	LabelNames []string `json:"label_names"`
	Snippet    string   `json:"snippet"`
}

// maxSearchPages bounds the pages one search reads to fill the places of articles it leaves out.
const maxSearchPages = 5

// searchPage is how many matches come at once, whatever the caller asks for, so an answer does not depend on how many are left out.
const (
	searchPage = 100
	// maxLookups bounds how many articles a search reads one by one because it was not told who may read them.
	maxLookups    = 100
	stoppedEarly  = "The search stopped early, so there may be more. Make the query narrower to see it."
	readersUntold = "Something may be missing, because Zendesk did not send who may read the articles found (user_segment_id), so they could not be checked."
)

// searchArticles returns up to limit published articles that everyone who opens the help center may read, and what to warn of.
func (e *engine) searchArticles(ctx context.Context, query string, limit int) ([]searchHit, []string, error) {
	var hits []searchHit
	var warnings []string
	lookups, untold := 0, false
	for page := 1; page <= maxSearchPages; page++ {
		q := url.Values{"query": {query}, "per_page": {strconv.Itoa(searchPage)}}
		if page > 1 {
			q.Set("page", strconv.Itoa(page))
		}
		var out struct {
			Results []searchHit `json:"results"`
		}
		if err := e.c.get(ctx, endpoint(e.hc, "/api/v2/help_center/articles/search", q), &out); err != nil {
			return nil, nil, err
		}
		for _, r := range out.Results {
			if r.Draft {
				continue
			}
			if r.untold() && !untold {
				if lookups++; lookups > maxLookups {
					return hits, append(warnings, stoppedEarly), nil
				}
				a, err := e.audienceOf(ctx, r.ID)
				if err != nil {
					return nil, nil, err
				}
				// Where the article itself does not say either, asking about the others would not help.
				if untold = a.untold(); untold {
					warnings = append(warnings, readersUntold)
				}
				r.audience = a
			}
			if r.restricted() {
				continue
			}
			if hits = append(hits, r); len(hits) == limit {
				return hits, warnings, nil
			}
		}
		if len(out.Results) < searchPage {
			return hits, warnings, nil
		}
	}
	return hits, append(warnings, stoppedEarly), nil
}

// audienceOf reads who may read an article. One that Zendesk does not return is limited.
func (e *engine) audienceOf(ctx context.Context, aid int64) (audience, error) {
	var out struct {
		Article audience `json:"article"`
	}
	err := e.c.get(ctx, endpoint(e.hc, "/api/v2/help_center/articles/"+id(aid), nil), &out)
	if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
		return audience{UserSegmentID: json.RawMessage("0")}, nil
	}
	return out.Article, err
}

func (e *engine) readArticle(ctx context.Context, aid string) (helpArticle, error) {
	var out struct {
		Article helpArticle `json:"article"`
	}
	if err := e.c.get(ctx, endpoint(e.hc, "/api/v2/help_center/articles/"+url.PathEscape(aid), nil), &out); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
			return helpArticle{}, fmt.Errorf("article %s: %w", aid, ErrNotFound)
		}
		return helpArticle{}, err
	}
	if out.Article.ID == 0 || !e.readable(out.Article) {
		return helpArticle{}, fmt.Errorf("article %s: %w", aid, ErrNotFound)
	}
	if !e.config.Tools.allowedSection(out.Article.SectionID) {
		return helpArticle{}, fmt.Errorf("article %s is in a section that is %w: allow it in tools.sections", aid, ErrOutOfScope)
	}
	return out.Article, nil
}

func (e *engine) createDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	sid := req.StringParam("section_id")
	n, _ := strconv.ParseInt(sid, 10, 64)
	if !e.config.Tools.allowedSection(n) {
		return nil, fmt.Errorf("section %s is %w: allow it in tools.sections", sid, ErrOutOfScope)
	}
	if e.config.Tools.PermissionGroupID == "" {
		return nil, fmt.Errorf("set tools.permission_group_id to the Guide permission group new drafts get: %w", ErrOutOfScope)
	}
	var sec struct {
		Section section `json:"section"`
	}
	if err := e.c.get(ctx, endpoint(e.hc, "/api/v2/help_center/sections/"+url.PathEscape(sid), nil), &sec); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("section %s: %w", sid, ErrNotFound)
		}
		return nil, err
	}
	title := oneLine(req.StringParam("title"))
	locale := firstNonEmpty(req.StringParam("locale"), sec.Section.Locale)
	existing, err := listAll[helpArticle](ctx, e.c, e.hc, "/api/v2/help_center/sections/"+url.PathEscape(sid)+"/articles", "articles", nil)
	if err != nil {
		return nil, err
	}
	for _, a := range existing {
		if e.readable(a) && strings.EqualFold(oneLine(a.Title), title) {
			return nil, fmt.Errorf("section %s already holds article %d titled %q: %w", sid, a.ID, title, ErrState)
		}
	}
	permGroup, _ := strconv.ParseInt(e.config.Tools.PermissionGroupID, 10, 64)
	body := req.StringParam("body")
	p := &prepared{
		target:       "section/" + sid,
		kind:         kindArticle,
		summary:      fmt.Sprintf("Create a draft article %q in section %s", title, firstNonEmpty(oneLine(sec.Section.Name), sid)),
		after:        map[string]any{"title": title, "locale": locale, "draft": true, "body_bytes": len(body)},
		precondition: "absent:" + sid,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Article helpArticle `json:"article"`
		}
		payload := map[string]any{
			"article":            map[string]any{"title": title, "body": body, "locale": locale, "draft": true, "permission_group_id": permGroup, "user_segment_id": nil},
			"notify_subscribers": false,
		}
		if err := e.c.write(ctx, http.MethodPost, endpoint(e.hc, "/api/v2/help_center/sections/"+url.PathEscape(sid)+"/articles", nil), payload, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolArchiveDraft, Params: map[string]any{"article_id": id(out.Article.ID)}}
		return map[string]any{"article_id": id(out.Article.ID), "title": title, "draft": true, "url": out.Article.HTMLURL}, undo, nil
	}
	return p, nil
}

type translation struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	Locale    string `json:"locale"`
	Draft     bool   `json:"draft"`
	UpdatedAt string `json:"updated_at"`
}

func translationPath(aid, locale string) string {
	return "/api/v2/help_center/articles/" + url.PathEscape(aid) + "/translations/" + url.PathEscape(locale)
}

func (e *engine) updateDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	a, err := e.readArticle(ctx, req.StringParam("article_id"))
	if err != nil {
		return nil, err
	}
	locale := firstNonEmpty(req.StringParam("locale"), a.SourceLocale, a.Locale)
	var tr struct {
		Translation translation `json:"translation"`
	}
	if err := e.c.get(ctx, endpoint(e.hc, translationPath(id(a.ID), locale), nil), &tr); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("article %d has no %s translation: %w", a.ID, locale, ErrNotFound)
		}
		return nil, err
	}
	old := tr.Translation
	if !old.Draft {
		return nil, fmt.Errorf("the %s translation of article %d is published: %w", locale, a.ID, ErrState)
	}
	if len(old.Body) > pluginsdk.MaxLongStringParamLength || len(old.Title) > maxTitle {
		return nil, fmt.Errorf("the %s translation of article %d is too long to restore if undone: %w", locale, a.ID, ErrState)
	}
	title, body := oneLine(req.StringParam("title")), req.StringParam("body")
	p := &prepared{
		target:       "article/" + id(a.ID),
		kind:         kindArticle,
		summary:      fmt.Sprintf("Replace the %s draft of article %d, %q", locale, a.ID, oneLine(old.Title)),
		before:       map[string]any{"title": oneLine(old.Title), "body_bytes": len(old.Body)},
		after:        map[string]any{"title": title, "locale": locale, "body_bytes": len(body)},
		precondition: "translation:" + old.UpdatedAt,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Translation translation `json:"translation"`
		}
		if err := e.c.write(ctx, http.MethodPut, endpoint(e.hc, translationPath(id(a.ID), locale), nil), map[string]any{"translation": map[string]any{"title": title, "body": body}}, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUpdateDraft, Params: map[string]any{"article_id": id(a.ID), "locale": locale, "title": oneLine(old.Title), "body": old.Body}}
		return map[string]any{"title": title, "body_bytes": len(body), "updated_at": out.Translation.UpdatedAt}, undo, nil
	}
	return p, nil
}

func (e *engine) archiveDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	a, err := e.readArticle(ctx, req.StringParam("article_id"))
	if err != nil {
		return nil, err
	}
	if !a.Draft {
		return nil, fmt.Errorf("article %d is published: %w", a.ID, ErrState)
	}
	if len(a.Body) > pluginsdk.MaxLongStringParamLength || len(a.Title) > maxTitle {
		return nil, fmt.Errorf("article %d is too long to create again if undone: %w", a.ID, ErrState)
	}
	p := &prepared{
		target:       "article/" + id(a.ID),
		kind:         kindArticle,
		summary:      fmt.Sprintf("Archive draft article %d, %q", a.ID, oneLine(a.Title)),
		before:       map[string]any{"title": oneLine(a.Title), "draft": true},
		after:        map[string]any{"archived": true},
		precondition: "updated:" + a.UpdatedAt,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, endpoint(e.hc, "/api/v2/help_center/articles/"+id(a.ID), nil), nil, nil); err != nil {
			return nil, nil, err
		}
		params := map[string]any{"section_id": id(a.SectionID), "title": oneLine(a.Title), "body": a.Body}
		if l := firstNonEmpty(a.Locale, a.SourceLocale); localePattern(l) {
			params["locale"] = l
		}
		return map[string]any{"archived": true}, &pluginsdk.ToolRequest{Tool: toolCreateDraft, Params: params}, nil
	}
	return p, nil
}

// localePattern reports whether a locale fits the tools' locale parameter, so an undo carrying it is valid.
func localePattern(l string) bool {
	if l == "" || len(l) > 16 {
		return false
	}
	head, tail, found := strings.Cut(l, "-")
	if len(head) < 2 || len(head) > 3 || strings.Trim(head, "abcdefghijklmnopqrstuvwxyz") != "" {
		return false
	}
	return !found || (len(tail) >= 2 && len(tail) <= 8 && strings.Trim(tail, "abcdefghijklmnopqrstuvwxyz0123456789") == "")
}

// read answers a read tool. Article text and ticket comments are written by people, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target   string
		kind     pluginsdk.TargetKind
		output   any
		warnings []string
	)
	switch req.Tool {
	case toolSearchArticles:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultSearchLimit
		}
		hits, warned, err := e.searchArticles(ctx, req.StringParam("query"), int(limit))
		if err != nil {
			return nil, err
		}
		list := make([]map[string]any, 0, len(hits))
		for _, r := range hits {
			list = append(list, map[string]any{
				"article_id": id(r.ID), "title": oneLine(r.Title), "url": r.HTMLURL, "section_id": id(r.SectionID),
				"labels": r.LabelNames, "snippet": capText(oneLine(htmlToText(r.Snippet)), maxCommentBytes), "updated_at": r.UpdatedAt,
			})
		}
		target, kind = "help_center", kindArticle
		output, warnings = map[string]any{"query": req.StringParam("query"), "articles": list}, warned
	case toolGetTicket:
		if !e.config.Tools.ReadTickets {
			return nil, fmt.Errorf("reading tickets is %w: set tools.read_tickets", ErrOutOfScope)
		}
		t, err := e.scopedTicket(ctx, req.StringParam("ticket_id"))
		if err != nil {
			return nil, err
		}
		output, err = e.ticketOutput(ctx, t)
		if err != nil {
			return nil, err
		}
		target, kind = "ticket/"+id(t.ID), kindTicket
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Warnings: warnings, Untrusted: true}, nil
}

// ticketOutput is what get_ticket returns: the ticket's fields, people by display name only, and its most recent comments as plain text, without attachments or the client, address and location Zendesk records with each comment.
func (e *engine) ticketOutput(ctx context.Context, t ticket) (any, error) {
	var cs struct {
		Comments []struct {
			ID        int64  `json:"id"`
			AuthorID  int64  `json:"author_id"`
			Body      string `json:"body"`
			HTMLBody  string `json:"html_body"`
			Public    bool   `json:"public"`
			CreatedAt string `json:"created_at"`
		} `json:"comments"`
	}
	q := url.Values{"sort_order": {"desc"}, "page[size]": {strconv.Itoa(maxComments)}}
	if err := e.c.get(ctx, endpoint(e.acct.base, ticketPath(id(t.ID))+"/comments", q), &cs); err != nil {
		return nil, err
	}
	people := []int64{t.RequesterID}
	if a := derefID(t.AssigneeID); a != 0 {
		people = append(people, a)
	}
	for _, c := range cs.Comments {
		people = append(people, c.AuthorID)
	}
	var ids []int64
	for _, p := range people {
		if p != 0 && !containsID(ids, p) {
			ids = append(ids, p)
		}
	}
	names, err := e.c.userNames(ctx, e.acct.base, ids)
	if err != nil {
		return nil, err
	}
	groupName := ""
	if g := derefID(t.GroupID); g != 0 {
		var out struct {
			Group group `json:"group"`
		}
		if err := e.c.get(ctx, endpoint(e.acct.base, "/api/v2/groups/"+id(g), nil), &out); err != nil {
			return nil, err
		}
		groupName = oneLine(out.Group.Name)
	}
	comments := make([]map[string]any, 0, len(cs.Comments))
	for i, c := range cs.Comments {
		if i == maxComments {
			break
		}
		text := c.Body
		if text == "" {
			text = htmlToText(c.HTMLBody)
		}
		comments = append(comments, map[string]any{
			"author": names[c.AuthorID], "public": c.Public, "created_at": c.CreatedAt, "text": capText(tidy(text), maxCommentBytes),
		})
	}
	return map[string]any{
		"ticket": map[string]any{
			"id": id(t.ID), "subject": oneLine(t.Subject), "status": t.Status, "priority": deref(t.Priority), "type": deref(t.Type),
			"group": groupName, "group_id": idOrEmpty(derefID(t.GroupID)), "brand_id": idOrEmpty(t.BrandID), "tags": t.Tags,
			"requester": names[t.RequesterID], "assignee": names[derefID(t.AssigneeID)], "created_at": t.CreatedAt, "updated_at": t.UpdatedAt,
		},
		"comments": comments,
	}, nil
}

func containsID(list []int64, v int64) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func idOrEmpty(n int64) string {
	if n == 0 {
		return ""
	}
	return id(n)
}
