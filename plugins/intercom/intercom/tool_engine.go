package intercom

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// noteFooterPrefix starts the line the plugin appends to every note it writes, naming the task run.
	noteFooterPrefix   = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin
	defaultSearchLimit = 10
	// maxParts and maxPartBytes bound get_conversation's answer well inside pluginsdk.MaxReadOutputBytes.
	maxParts       = 20
	maxPartBytes   = 2048
	maxSnippet     = 300
	maxSubjectText = 512
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
	now    func() time.Time
	// actor is the teammate writes are made as, read once on the first write.
	actor flexID
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-intercom/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: origin, now: s.clock, actor: flexID(config.Tools.AdminID)}, nil
}

func (e *engine) footer() string {
	return noteFooterPrefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
}

// actingAdmin returns the teammate writes are made as: the configured one, else the one the token belongs to.
func (e *engine) actingAdmin(ctx context.Context) (flexID, error) {
	if e.actor != "" {
		return e.actor, nil
	}
	who, err := whoAmI(ctx, e.c)
	if err != nil {
		return "", err
	}
	if !idPattern.MatchString(string(who.ID)) {
		return "", fmt.Errorf("Intercom named no teammate for this token: set tools.admin_id: %w", ErrState)
	}
	e.actor = who.ID
	return e.actor, nil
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

// Execute runs a read, or a write only if its target is still in the state its plan saw. Intercom has no conditional writes, so the check is a fresh read just before the write.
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
	switch req.Tool {
	case toolAddNote:
		return e.addNote(ctx, req)
	case toolAssign:
		return e.assign(ctx, req)
	case toolCreateDraft:
		return e.createDraft(ctx, req)
	case toolUpdateDraft:
		return e.updateDraft(ctx, req)
	case toolDeleteDraft:
		return e.deleteDraft(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

type partAuthor struct {
	Type string  `json:"type"`
	Name *string `json:"name"`
}

type conversationPart struct {
	PartType  string     `json:"part_type"`
	Body      *string    `json:"body"`
	CreatedAt int64      `json:"created_at"`
	Author    partAuthor `json:"author"`
	Redacted  bool       `json:"redacted"`
}

// conversation holds only what the tools use. Contact and teammate email addresses are never decoded.
type conversation struct {
	ID              flexID  `json:"id"`
	Title           *string `json:"title"`
	CreatedAt       int64   `json:"created_at"`
	UpdatedAt       int64   `json:"updated_at"`
	Open            bool    `json:"open"`
	State           string  `json:"state"`
	Priority        string  `json:"priority"`
	AdminAssigneeID flexID  `json:"admin_assignee_id"`
	TeamAssigneeID  flexID  `json:"team_assignee_id"`
	Tags            tagList `json:"tags"`
	Source          struct {
		Type        string     `json:"type"`
		DeliveredAs string     `json:"delivered_as"`
		Subject     string     `json:"subject"`
		Body        string     `json:"body"`
		Author      partAuthor `json:"author"`
		Redacted    bool       `json:"redacted"`
	} `json:"source"`
	ConversationParts struct {
		ConversationParts []conversationPart `json:"conversation_parts"`
	} `json:"conversation_parts"`
}

func (e *engine) conversation(ctx context.Context, id string) (*conversation, error) {
	var out conversation
	if err := e.c.get(ctx, "/conversations/"+url.PathEscape(id), nil, &out); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("conversation %s: %w", id, ErrNotFound)
		}
		return nil, err
	}
	if out.ID == "" {
		return nil, fmt.Errorf("conversation %s: %w", id, ErrNotFound)
	}
	return &out, nil
}

// scopedConversation reads a conversation and refuses it unless it is assigned to a team tools may use.
func (e *engine) scopedConversation(ctx context.Context, id string) (*conversation, error) {
	conv, err := e.conversation(ctx, id)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.allowedTeam(conv.TeamAssigneeID) {
		team := string(conv.TeamAssigneeID)
		if team == "" {
			team = "no team"
		}
		return nil, fmt.Errorf("conversation %s is assigned to %s, which is %w: allow the team in tools.teams", id, team, ErrOutOfScope)
	}
	return conv, nil
}

// noteHTML turns a note's plain text into the HTML Intercom stores, so nothing in it is read as markup.
func noteHTML(text string) string {
	var b strings.Builder
	for _, para := range strings.Split(strings.TrimSpace(text), "\n\n") {
		b.WriteString("<p>")
		b.WriteString(strings.ReplaceAll(html.EscapeString(strings.TrimSpace(para)), "\n", "<br>"))
		b.WriteString("</p>")
	}
	return b.String()
}

func (e *engine) addNote(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("conversation_id")
	conv, err := e.scopedConversation(ctx, id)
	if err != nil {
		return nil, err
	}
	admin, err := e.actingAdmin(ctx)
	if err != nil {
		return nil, err
	}
	content := req.StringParam("note") + e.footer()
	p := &prepared{
		target:       "conversation/" + string(conv.ID),
		kind:         kindConversation,
		summary:      fmt.Sprintf("Add an internal note to conversation %s as teammate %s", conv.ID, admin),
		after:        map[string]string{"note": content},
		precondition: "team:" + string(conv.TeamAssigneeID) + "/state:" + conv.State,
		warnings:     []string{"Intercom cannot remove a note once it is added."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"message_type": "note", "type": "admin", "admin_id": string(admin), "body": noteHTML(content)}
		if err := e.c.write(ctx, http.MethodPost, "/conversations/"+url.PathEscape(string(conv.ID))+"/reply", body, nil); err != nil {
			return nil, nil, err
		}
		return map[string]string{"note": content}, nil, nil
	}
	return p, nil
}

func (e *engine) assign(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("conversation_id")
	to := flexID(req.StringParam("team_id"))
	if !e.config.Tools.allowedTeam(to) {
		return nil, fmt.Errorf("team %s is %w: allow it in tools.teams", to, ErrOutOfScope)
	}
	conv, err := e.scopedConversation(ctx, id)
	if err != nil {
		return nil, err
	}
	if conv.TeamAssigneeID == to {
		return nil, fmt.Errorf("conversation %s is already assigned to team %s: %w", id, to, ErrState)
	}
	admin, err := e.actingAdmin(ctx)
	if err != nil {
		return nil, err
	}
	from := conv.TeamAssigneeID
	p := &prepared{
		target:       "conversation/" + string(conv.ID),
		kind:         kindConversation,
		summary:      fmt.Sprintf("Assign conversation %s from team %s to team %s", conv.ID, from, to),
		before:       map[string]string{"team_id": string(from)},
		after:        map[string]string{"team_id": string(to)},
		precondition: "updated:" + itoa(conv.UpdatedAt),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"message_type": "assignment", "type": "team", "admin_id": string(admin), "assignee_id": string(to)}
		var out conversation
		if err := e.c.write(ctx, http.MethodPost, "/conversations/"+url.PathEscape(string(conv.ID))+"/parts", body, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolAssign, Params: map[string]any{"conversation_id": string(conv.ID), "team_id": string(from)}}
		return map[string]string{"team_id": firstNonEmpty(string(out.TeamAssigneeID), string(to))}, undo, nil
	}
	return p, nil
}

// refused reports whether Intercom has nothing by an ID that the token may read.
func refused(err error) bool {
	s := statusOf(err)
	return s == http.StatusNotFound || s == http.StatusForbidden
}

func (e *engine) articleByID(ctx context.Context, id string) (*article, error) {
	var out article
	if err := e.c.get(ctx, "/articles/"+url.PathEscape(id), nil, &out); err != nil {
		if refused(err) {
			return nil, fmt.Errorf("article %s: %w", id, ErrNotFound)
		}
		return nil, err
	}
	if out.ID == "" {
		return nil, fmt.Errorf("article %s: %w", id, ErrNotFound)
	}
	return &out, nil
}

// scopedDraft reads an article and refuses it unless it is a draft in a collection tools may write to.
func (e *engine) scopedDraft(ctx context.Context, id string) (*article, error) {
	a, err := e.articleByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.allowedCollection(a.ParentID) || (a.ParentType != nil && *a.ParentType != "collection") {
		var seen article
		if err := e.c.at(audienceVersion).get(ctx, "/articles/"+url.PathEscape(id), nil, &seen); err != nil && !refused(err) {
			return nil, fmt.Errorf("article %s: reading who may see it: %w", id, err)
		}
		if seen.ID == "" || seen.restricted() {
			return nil, fmt.Errorf("article %s: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("article %s is in collection %s, which is %w: allow it in tools.collections", id, firstNonEmpty(string(a.ParentID), "none"), ErrOutOfScope)
	}
	if a.State != "draft" {
		return nil, fmt.Errorf("article %s is %s, and only drafts may be changed: %w", id, a.State, ErrState)
	}
	return a, nil
}

// undoable reports whether a title and body fit the parameters of the tool that would put them back.
func undoable(title, body string) bool {
	return title != "" && len(title) <= maxTitle && body != "" && len(body) <= pluginsdk.MaxLongStringParamLength
}

func (e *engine) createDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	colID := flexID(req.StringParam("collection_id"))
	title := strings.TrimSpace(req.StringParam("title"))
	body := req.StringParam("body")
	if !e.config.Tools.allowedCollection(colID) {
		return nil, fmt.Errorf("collection %s is %w: allow it in tools.collections", colID, ErrOutOfScope)
	}
	var col collection
	if err := e.c.get(ctx, "/help_center/collections/"+url.PathEscape(string(colID)), nil, &col); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("collection %s: %w", colID, ErrNotFound)
		}
		return nil, err
	}
	if col.ID == "" {
		return nil, fmt.Errorf("collection %s: %w", colID, ErrNotFound)
	}
	var found struct {
		Data foundArticles `json:"data"`
	}
	if err := e.c.get(ctx, "/articles/search", url.Values{"phrase": {title}, "state": {"all"}}, &found); err != nil {
		return nil, err
	}
	for _, a := range found.Data.Articles {
		if a.ParentID == colID && strings.EqualFold(oneLine(a.Title), oneLine(title)) {
			return nil, fmt.Errorf("collection %s already holds article %s titled %q: %w", colID, a.ID, oneLine(title), ErrState)
		}
	}
	admin, err := e.actingAdmin(ctx)
	if err != nil {
		return nil, err
	}
	authorID, err := strconv.ParseInt(string(admin), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("teammate ID %s is not a number: %w", admin, ErrState)
	}
	parentID, _ := strconv.ParseInt(string(colID), 10, 64)
	p := &prepared{
		target:       "collection/" + string(colID),
		kind:         kindArticle,
		summary:      fmt.Sprintf("Create a draft article %q in collection %s", oneLine(title), oneLine(firstNonEmpty(col.Name, string(colID)))),
		after:        map[string]string{"title": title, "state": "draft"},
		precondition: "collection:" + string(colID) + ":no-article-titled-so",
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		reqBody := map[string]any{"title": title, "body": body, "author_id": authorID, "state": "draft", "parent_id": parentID, "parent_type": "collection"}
		var out article
		if err := e.c.write(ctx, http.MethodPost, "/articles", reqBody, &out); err != nil {
			return nil, nil, err
		}
		var undo *pluginsdk.ToolRequest
		if out.ID != "" {
			undo = &pluginsdk.ToolRequest{Tool: toolDeleteDraft, Params: map[string]any{"article_id": string(out.ID)}}
		}
		return map[string]string{"article_id": string(out.ID), "title": out.Title, "state": out.State}, undo, nil
	}
	return p, nil
}

func (e *engine) updateDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("article_id")
	title := strings.TrimSpace(req.StringParam("title"))
	body := req.StringParam("body")
	a, err := e.scopedDraft(ctx, id)
	if err != nil {
		return nil, err
	}
	oldBody := str(a.Body)
	p := &prepared{
		target:       "article/" + string(a.ID),
		kind:         kindArticle,
		summary:      fmt.Sprintf("Replace the title and body of draft article %s", a.ID),
		before:       map[string]string{"title": a.Title, "body": oldBody},
		after:        map[string]string{"title": title, "body": body},
		precondition: "updated:" + itoa(a.UpdatedAt),
	}
	if !undoable(a.Title, oldBody) {
		p.warnings = append(p.warnings, "The title or body this replaces does not fit a tool's parameters, so no undo is offered.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out article
		if err := e.c.write(ctx, http.MethodPut, "/articles/"+url.PathEscape(string(a.ID)), map[string]any{"title": title, "body": body}, &out); err != nil {
			return nil, nil, err
		}
		var undo *pluginsdk.ToolRequest
		if undoable(a.Title, oldBody) {
			undo = &pluginsdk.ToolRequest{Tool: toolUpdateDraft, Params: map[string]any{"article_id": string(a.ID), "title": a.Title, "body": oldBody}}
		}
		return map[string]string{"title": out.Title, "body": str(out.Body)}, undo, nil
	}
	return p, nil
}

func (e *engine) deleteDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("article_id")
	a, err := e.scopedDraft(ctx, id)
	if err != nil {
		return nil, err
	}
	oldBody := str(a.Body)
	p := &prepared{
		target:       "article/" + string(a.ID),
		kind:         kindArticle,
		summary:      fmt.Sprintf("Delete draft article %s %q", a.ID, oneLine(a.Title)),
		before:       map[string]string{"title": a.Title, "body": oldBody, "collection_id": string(a.ParentID)},
		precondition: "updated:" + itoa(a.UpdatedAt),
	}
	if !undoable(a.Title, oldBody) {
		p.warnings = append(p.warnings, "The draft's title or body does not fit a tool's parameters, so no undo is offered.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, "/articles/"+url.PathEscape(string(a.ID)), nil, nil); err != nil {
			return nil, nil, err
		}
		var undo *pluginsdk.ToolRequest
		if undoable(a.Title, oldBody) {
			undo = &pluginsdk.ToolRequest{Tool: toolCreateDraft, Params: map[string]any{"collection_id": string(a.ParentID), "title": a.Title, "body": oldBody}}
		}
		return map[string]string{"deleted": string(a.ID)}, undo, nil
	}
	return p, nil
}

// articleHit is what search_articles returns for one article.
type articleHit struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	URL          string `json:"url,omitempty"`
	CollectionID string `json:"collection_id,omitempty"`
	// CollectionIDs takes CollectionID's place when Intercom names several: the article's collections and those around them, in no telling order.
	CollectionIDs []flexID `json:"collection_ids,omitempty"`
	Snippet       string   `json:"snippet,omitempty"`
}

// partOut is what get_conversation returns for one part: the author by display name only.
type partOut struct {
	Type       string `json:"type"`
	CreatedAt  string `json:"created_at,omitempty"`
	AuthorType string `json:"author_type,omitempty"`
	Author     string `json:"author,omitempty"`
	Body       string `json:"body,omitempty"`
	Redacted   bool   `json:"redacted,omitempty"`
}

// read answers a read tool. Article text and conversations are written by people, so the output is marked untrusted.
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
		hits := make([]articleHit, 0, limit)
		for page := 1; int64(len(hits)) < limit; page++ {
			if page > maxArticlePages {
				warnings = []string{"The search stopped early, so there may be more. Make the query narrower to see it."}
				break
			}
			found, last, err := e.searchPage(ctx, req.StringParam("query"), page)
			if err != nil {
				return nil, err
			}
			for _, a := range found {
				if int64(len(hits)) == limit {
					break
				}
				if a.ID == "" || a.State != "published" || a.restricted() {
					continue
				}
				snippet := firstNonEmpty(oneLine(str(a.Description)), oneLine(htmlToText(str(a.Body))))
				hit := articleHit{ID: string(a.ID), Title: oneLine(a.Title), URL: str(a.URL), Snippet: capText(snippet, maxSnippet)}
				if len(a.ParentIDs) == 1 {
					hit.CollectionID = string(a.ParentIDs[0])
				} else {
					hit.CollectionIDs = a.ParentIDs
				}
				hits = append(hits, hit)
			}
			if last {
				break
			}
		}
		target, kind = "articles", kindArticle
		output = map[string]any{"query": req.StringParam("query"), "articles": hits}
	case toolGetConv:
		if !e.config.Tools.ReadConversations {
			return nil, fmt.Errorf("reading conversations is %w: turn on tools.read_conversations", ErrOutOfScope)
		}
		conv, err := e.scopedConversation(ctx, req.StringParam("conversation_id"))
		if err != nil {
			return nil, err
		}
		target, kind = "conversation/"+string(conv.ID), kindConversation
		output = conversationOut(conv)
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Warnings: warnings, Untrusted: true}, nil
}

// foundArticles is what a search found. With no match Intercom sends an empty list in place of the object.
type foundArticles struct {
	Articles []article `json:"articles"`
}

func (f *foundArticles) UnmarshalJSON(raw []byte) error {
	if bytes.HasPrefix(raw, []byte("[")) {
		return nil
	}
	type plain foundArticles
	return json.Unmarshal(raw, (*plain)(f))
}

// searchPage reads one page of an article search and reports whether it is the last.
func (e *engine) searchPage(ctx context.Context, query string, page int) ([]article, bool, error) {
	var out struct {
		Data  foundArticles `json:"data"`
		Pages pages         `json:"pages"`
	}
	q := url.Values{"phrase": {query}, "state": {"published"}, "page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(pageSize)}}
	if err := e.c.at(searchVersion).get(ctx, "/articles/search", q, &out); err != nil {
		if refused(err) {
			return nil, false, fmt.Errorf("articles: %w", ErrNotFound)
		}
		return nil, false, err
	}
	return out.Data.Articles, len(out.Data.Articles) == 0 || page >= out.Pages.TotalPages, nil
}

// conversationOut reduces a conversation to what get_conversation returns: people by display name only, bodies as capped plain text, and the most recent parts.
func conversationOut(conv *conversation) map[string]any {
	var tags []string
	for _, t := range conv.Tags.Tags {
		if n := oneLine(t.Name); n != "" {
			tags = append(tags, n)
		}
	}
	source := map[string]any{"type": conv.Source.Type, "delivered_as": conv.Source.DeliveredAs, "author_type": conv.Source.Author.Type, "author": oneLine(str(conv.Source.Author.Name))}
	if conv.Source.Redacted {
		source["redacted"] = true
	} else {
		source["subject"] = capText(oneLine(htmlToText(conv.Source.Subject)), maxSubjectText)
		source["body"] = capText(htmlToText(conv.Source.Body), maxPartBytes)
	}
	parts := conv.ConversationParts.ConversationParts
	if len(parts) > maxParts {
		parts = parts[len(parts)-maxParts:]
	}
	outParts := make([]partOut, 0, len(parts))
	for _, p := range parts {
		o := partOut{Type: p.PartType, CreatedAt: unixTime(p.CreatedAt), AuthorType: p.Author.Type, Author: oneLine(str(p.Author.Name)), Redacted: p.Redacted}
		if !p.Redacted {
			o.Body = capText(htmlToText(str(p.Body)), maxPartBytes)
		}
		outParts = append(outParts, o)
	}
	return map[string]any{
		"id":         string(conv.ID),
		"title":      oneLine(str(conv.Title)),
		"state":      conv.State,
		"open":       conv.Open,
		"priority":   conv.Priority == "priority",
		"team_id":    string(conv.TeamAssigneeID),
		"created_at": unixTime(conv.CreatedAt),
		"updated_at": unixTime(conv.UpdatedAt),
		"tags":       tags,
		"source":     source,
		"parts":      outParts,
		"parts_more": len(conv.ConversationParts.ConversationParts) > maxParts,
	}
}
