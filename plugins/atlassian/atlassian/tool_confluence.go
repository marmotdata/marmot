package atlassian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// draftFooterPrefix starts the line the plugin adds to every draft page it writes for a task run. footerPrefixes gives those for other callers. delete_draft_page discards only drafts that carry one.
const draftFooterPrefix = "Drafted by Marmot, task run "

func (e *engine) draftFooter() string { return e.footer(draftFooterPrefix) }

type toolSpace struct {
	ID         string `json:"id"`
	Key        string `json:"key"`
	Name       string `json:"name"`
	HomepageID string `json:"homepageId"`
}

type toolPage struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	SpaceID    string `json:"spaceId"`
	ParentID   string `json:"parentId"`
	ParentType string `json:"parentType"`
	Version    *struct {
		Number    int    `json:"number"`
		CreatedAt string `json:"createdAt"`
	} `json:"version"`
	Body *struct {
		AtlasDocFormat *struct {
			Value string `json:"value"`
		} `json:"atlas_doc_format"`
	} `json:"body"`
	Links struct {
		WebUI string `json:"webui"`
	} `json:"_links"`
}

func (p *toolPage) adf() string {
	if p.Body == nil || p.Body.AtlasDocFormat == nil {
		return ""
	}
	return p.Body.AtlasDocFormat.Value
}

func pagePath(id string) string { return "/wiki/api/v2/pages/" + url.PathEscape(id) }

// spaceByKey finds an allowed space by its key.
func (e *engine) spaceByKey(ctx context.Context, key string) (*toolSpace, error) {
	if !e.tools.spaceAllowed(key) {
		return nil, fmt.Errorf("space %s is %w: allow it in tools.confluence_spaces", key, ErrOutOfScope)
	}
	var out cursorPage[toolSpace]
	if err := e.c.get(ctx, e.c.confluence, "/wiki/api/v2/spaces", url.Values{"keys": {key}}, &out); err != nil {
		return nil, err
	}
	for i := range out.Results {
		if out.Results[i].Key == key {
			return &out.Results[i], nil
		}
	}
	return nil, fmt.Errorf("space %s: %w", key, errSpaceNotFound)
}

// spaceOf reads the space a page is in and refuses it unless it is one tools may use.
func (e *engine) spaceOf(ctx context.Context, p *toolPage) (*toolSpace, error) {
	var s toolSpace
	if err := e.c.get(ctx, e.c.confluence, "/wiki/api/v2/spaces/"+url.PathEscape(p.SpaceID), nil, &s); err != nil {
		return nil, err
	}
	if !e.tools.spaceAllowed(s.Key) {
		return nil, fmt.Errorf("page %s is %w: allow its space in tools.confluence_spaces", p.ID, ErrOutOfScope)
	}
	return &s, nil
}

// readDraft reads a page Marmot drafted that has never been published, in an allowed space. A published page is refused, even one with unpublished edits, so no tool ever touches what readers see.
func (e *engine) readDraft(ctx context.Context, id string) (*toolPage, *toolSpace, error) {
	var p toolPage
	err := e.c.get(ctx, e.c.confluence, pagePath(id), url.Values{"body-format": {"atlas_doc_format"}}, &p)
	if statusOf(err) == http.StatusNotFound {
		p = toolPage{}
		err = e.c.get(ctx, e.c.confluence, pagePath(id), url.Values{"body-format": {"atlas_doc_format"}, "get-draft": {"true"}}, &p)
	}
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, nil, e.pageNotFound(ctx, "page "+id)
		}
		return nil, nil, err
	}
	if p.ID == "" {
		return nil, nil, e.pageNotFound(ctx, "page "+id)
	}
	if p.Status != "draft" {
		if err := e.mayViewPage(ctx, "page "+id, id); err != nil {
			return nil, nil, err
		}
		if _, err := e.spaceOf(ctx, &p); err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("page %s is %s, not an unpublished draft, and tools never change a published page: %w", id, firstNonEmpty(p.Status, "published"), ErrState)
	}
	// A draft is seen only by its author and those they share it with, so one Marmot did not write is not there to be read.
	text := adfStringToMarkdown(p.adf())
	if !slices.ContainsFunc(footerPrefixes(draftFooterPrefix), func(prefix string) bool { return strings.Contains(text, prefix) }) {
		return nil, nil, e.pageNotFound(ctx, "page "+id)
	}
	s, err := e.spaceOf(ctx, &p)
	if err != nil {
		return nil, nil, err
	}
	return &p, s, nil
}

// mayViewPage refuses a page that only some of its space's people may view, in the words for one that is not there. The refusal calls the page what.
func (e *engine) mayViewPage(ctx context.Context, what, id string) error {
	switch newRestrictions(e.c).ofContent(ctx, "page", id) {
	case accessOpen:
		return nil
	case accessUnread:
		return errAccessUnread
	}
	return e.pageNotFound(ctx, what)
}

// pageNotFound answers for a page that is not there to be read, and names the scope for folders when the connection lacks it, since a page in a folder cannot be checked without it. It asks about a folder that does not exist, so that a page that is hidden and one that is absent get the same answer.
func (e *engine) pageNotFound(ctx context.Context, what string) error {
	limits := newRestrictions(e.c)
	page, folder := restrictionScopes["page"], restrictionScopes["folder"]
	scope := page
	if a := limits.ask(ctx, "folder", noSuchFolder.path(), nil, nil); a == accessUnread {
		scope = page + " and " + folder
	} else if limits.refused[folder] {
		scope = folder
	}
	return fmt.Errorf("%s: %w", what, notFound("Confluence", scope))
}

func draftVersion(p *toolPage) string {
	n, at := 0, ""
	if p.Version != nil {
		n, at = p.Version.Number, p.Version.CreatedAt
	}
	return fmt.Sprintf("draft:%d:%s", n, digest(at, p.Title, p.adf()))
}

func (e *engine) pageLink(webui string) string {
	if webui == "" || !strings.HasPrefix(webui, "/") {
		return ""
	}
	return e.c.site + "/wiki" + webui
}

func (e *engine) createDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	s, err := e.spaceByKey(ctx, req.StringParam("space_key"))
	if err != nil {
		return nil, err
	}
	title := oneLine(req.StringParam("title"))
	if title == "" {
		return nil, fmt.Errorf("the title is empty: %w", ErrState)
	}
	parentID := req.StringParam("parent_id")
	if parentID != "" {
		var parent toolPage
		if err := e.c.get(ctx, e.c.confluence, pagePath(parentID), nil, &parent); err != nil {
			if statusOf(err) == http.StatusNotFound {
				return nil, e.pageNotFound(ctx, "parent page "+parentID)
			}
			return nil, err
		}
		if err := e.mayViewPage(ctx, "parent page "+parentID, parentID); err != nil {
			return nil, err
		}
		if parent.SpaceID != s.ID {
			return nil, fmt.Errorf("parent page %s is not in space %s: %w", parentID, s.Key, ErrState)
		}
	}
	var same cursorPage[toolPage]
	if err := e.c.get(ctx, e.c.confluence, "/wiki/api/v2/pages", url.Values{"space-id": {s.ID}, "title": {title}, "status": {"current"}}, &same); err != nil {
		return nil, err
	}
	for _, p := range same.Results {
		if strings.EqualFold(oneLine(p.Title), title) {
			// Confluence takes a draft whose title a published page has, so a page only some may view is not told of.
			if err := e.mayViewPage(ctx, "page "+p.ID, p.ID); errors.Is(err, ErrNotFound) {
				continue
			} else if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("space %s already has page %s titled %q: %w", s.Key, p.ID, title, ErrState)
		}
	}
	body := req.StringParam("body")
	doc := adfJSON(textToADF(body, e.draftFooter()))
	after := map[string]any{"space": s.Key, "title": title, "status": "draft", "body_bytes": len(body)}
	if parentID != "" {
		after["parent_id"] = parentID
	}
	p := &prepared{
		target:       "space/" + s.Key,
		kind:         kindSpace,
		summary:      fmt.Sprintf("Draft a page %q in space %s", title, s.Key),
		after:        after,
		precondition: "absent:" + s.ID + ":" + digest(strings.ToLower(title), parentID),
		warnings:     []string{"The page stays an unpublished draft until a person publishes it."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		payload := map[string]any{
			"spaceId": s.ID, "status": "draft", "title": title,
			"body": map[string]any{"representation": "atlas_doc_format", "value": doc},
		}
		if parentID != "" {
			payload["parentId"] = parentID
		}
		var out toolPage
		if err := e.c.write(ctx, http.MethodPost, e.c.confluence, "/wiki/api/v2/pages", nil, payload, &out); err != nil {
			return nil, nil, nil, err
		}
		after["page_id"] = out.ID
		if link := e.pageLink(out.Links.WebUI); link != "" {
			after["url"] = link
		}
		return after, &pluginsdk.ToolRequest{Tool: toolDeleteDraft, Params: map[string]any{"page_id": out.ID}}, nil, nil
	}
	return p, nil
}

// plainNodes are the ADF nodes the plain text form of a page holds; anything else comes back as its text alone when a page is restored from that form.
var plainNodes = map[string]bool{"doc": true, "paragraph": true, "text": true, "hardBreak": true, "heading": true, "bulletList": true, "listItem": true, "codeBlock": true}

// lossyADF reports whether a body holds formatting the plain text form cannot carry.
func lossyADF(value string) bool {
	var doc adfNode
	if err := json.Unmarshal([]byte(value), &doc); err != nil {
		return value != ""
	}
	var walk func(n adfNode) bool
	walk = func(n adfNode) bool {
		if !plainNodes[n.Type] {
			return true
		}
		for _, m := range n.Marks {
			if m.Type != "em" {
				return true
			}
		}
		for _, c := range n.Content {
			if walk(c) {
				return true
			}
		}
		return false
	}
	return walk(doc)
}

// restorable renders a draft's body as the text an undo restores, or refuses when it would not fit the tool's parameters.
func restorable(p *toolPage) (string, string, error) {
	text := withoutFooter(adfStringToMarkdown(p.adf()), draftFooterPrefix)
	title := oneLine(p.Title)
	if len(text) > pluginsdk.MaxLongStringParamLength || len(title) > maxPageTitle || title == "" {
		return "", "", fmt.Errorf("draft %s is too long, or untitled, to restore if undone: %w", p.ID, ErrState)
	}
	return title, text, nil
}

func (e *engine) updateDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	page, s, err := e.readDraft(ctx, req.StringParam("page_id"))
	if err != nil {
		return nil, err
	}
	oldTitle, oldText, err := restorable(page)
	if err != nil {
		return nil, err
	}
	title := oneLine(req.StringParam("title"))
	if title == "" {
		return nil, fmt.Errorf("the title is empty: %w", ErrState)
	}
	body := req.StringParam("body")
	doc := adfJSON(textToADF(body, e.draftFooter()))
	var warnings []string
	if lossyADF(page.adf()) {
		warnings = append(warnings, "The draft holds formatting the plain text form cannot carry, such as tables, links or macros; the undo restores its text without that formatting.")
	}
	p := &prepared{
		target:       "page/" + page.ID,
		kind:         kindPage,
		summary:      fmt.Sprintf("Replace draft page %s, %q, in space %s", page.ID, oldTitle, s.Key),
		before:       map[string]any{"title": oldTitle, "body_bytes": len(oldText)},
		after:        map[string]any{"title": title, "body_bytes": len(body)},
		precondition: draftVersion(page),
		warnings:     warnings,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		// Confluence takes version 1 for every write to a page that stays a draft.
		payload := map[string]any{
			"id": page.ID, "status": "draft", "title": title,
			"body":    map[string]any{"representation": "atlas_doc_format", "value": doc},
			"version": map[string]any{"number": 1, "message": e.draftFooter()},
		}
		if err := e.c.write(ctx, http.MethodPut, e.c.confluence, pagePath(page.ID), nil, payload, nil); err != nil {
			return nil, nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUpdateDraft, Params: map[string]any{"page_id": page.ID, "title": oldTitle, "body": oldText}}
		return p.after, undo, nil, nil
	}
	return p, nil
}

func (e *engine) deleteDraft(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	page, s, err := e.readDraft(ctx, req.StringParam("page_id"))
	if err != nil {
		return nil, err
	}
	title, text, err := restorable(page)
	if err != nil {
		return nil, err
	}
	undo := map[string]any{"space_key": s.Key, "title": title, "body": text}
	if page.ParentID != "" && page.ParentID != s.HomepageID && page.ParentType == "page" {
		undo["parent_id"] = page.ParentID
	}
	var warnings []string
	if lossyADF(page.adf()) {
		warnings = append(warnings, "The draft holds formatting the plain text form cannot carry, such as tables, links or macros; the undo drafts its text without that formatting.")
	}
	warnings = append(warnings, "Confluence discards a deleted draft for good rather than moving it to the trash. The undo drafts it again under a new ID.")
	p := &prepared{
		target:       "page/" + page.ID,
		kind:         kindPage,
		summary:      fmt.Sprintf("Discard draft page %s, %q, in space %s", page.ID, title, s.Key),
		before:       map[string]any{"title": title, "status": "draft"},
		after:        map[string]any{"deleted": true},
		precondition: draftVersion(page),
		warnings:     warnings,
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		if err := e.c.write(ctx, http.MethodDelete, e.c.confluence, pagePath(page.ID), url.Values{"draft": {"true"}}, nil, nil); err != nil {
			return nil, nil, nil, err
		}
		return map[string]any{"deleted": true}, &pluginsdk.ToolRequest{Tool: toolCreateDraft, Params: undo}, nil, nil
	}
	return p, nil
}
