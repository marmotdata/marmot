package mediawiki

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools read, search and edit pages in the namespaces and categories tools.namespaces and tools.categories list, and add or remove those pages' categories. Every edit names its task run in the edit summary, is marked as a bot edit when the account has the bot right, and is refused if the page changed after the plan. Nothing deletes, moves or protects a page, and user pages are never touched.

// Target kinds, for policy to scope tools by what they touch.
const kindPage pluginsdk.TargetKind = "mediawiki/page"

// Tool names.
const (
	toolReadPage        = "read_page"
	toolSearchPages     = "search_pages"
	toolEditPage        = "edit_page"
	toolRestoreRevision = "restore_revision"
	toolAddCategory     = "add_category"
	toolRemoveCategory  = "remove_category"
)

const (
	// titleChars are the characters a title may hold: MediaWiki refuses # < > [ ] { } | in titles.
	titleChars = `[^#<>\[\]{}|\x00-\x1f\x7f]{1,255}`
	// maxReadText caps the text a read returns, well inside the SDK's cap on a read's output once encoded.
	maxReadText = 64 << 10
	// maxWriteText is the most text a write takes: what a tool parameter can carry.
	maxWriteText = 64 << 10
	// maxSummary keeps an edit summary inside MediaWiki's 500 character limit with room for the run's name.
	maxSummary  = 300
	maxSnippet  = 300
	defaultHits = 10
	maxHits     = 25
)

var (
	titleParam    = pluginsdk.ToolParam{Name: "title", Description: "The page's full title, with its namespace prefix, such as Help:Contents", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: titleChars}
	categoryParam = pluginsdk.ToolParam{Name: "category", Description: "The category's name, with or without the namespace prefix", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: titleChars}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolReadPage, Version: 1, Title: "Read a page",
			Description:   "Returns the wikitext of a page tools may read, with its title, categories, current revision and link, cut at 64 KiB.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{titleParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolSearchPages, Version: 1, Title: "Search pages",
			Description: "Searches the pages tools may read with the wiki's own search, and returns each match's title, link and a snippet of the text around the match.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 300},
				{Name: "limit", Description: "How many matches to return, from 1 to 25. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHits},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolEditPage, Version: 1, Title: "Replace a page's text",
			Description: "Replaces the wikitext of an existing page tools may edit, only if no one has edited it since the plan. Undone by restoring the revision it replaced.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{titleParam,
				{Name: "text", Description: "The page's whole new wikitext", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteText, Multiline: true},
				{Name: "summary", Description: "What the edit changes, for the page history. The task run's name is added to it", Type: pluginsdk.ParamString, MaxLength: maxSummary},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRestoreRevision,
		},
		{
			Name: toolRestoreRevision, Version: 1, Title: "Restore a page revision",
			Description: "Makes an earlier revision of a page tools may edit its current text again, as a new edit, only if no one has edited the page since the plan. Undone by restoring the revision it replaced.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{titleParam,
				{Name: "revision_id", Description: "ID of the revision to restore, from the page history", Type: pluginsdk.ParamString, Required: true, MaxLength: 12, Pattern: `[1-9][0-9]{0,11}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRestoreRevision,
		},
		{
			Name: toolAddCategory, Version: 1, Title: "Add a page to a category",
			Description:   "Adds a category link to the end of a page tools may edit, only if no one has edited it since the plan. Undone by removing it.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{titleParam, categoryParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRemoveCategory,
		},
		{
			Name: toolRemoveCategory, Version: 1, Title: "Remove a page from a category",
			Description:   "Removes a category's links from the wikitext of a page tools may edit, only if no one has edited it since the plan. A category a template adds cannot be removed this way. Undone by adding it back, at the end of the page.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{titleParam, categoryParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolAddCategory,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a page the tools config does not allow.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return st.plan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

type engine struct {
	config *Config
	client *client
	site   *site
	origin string
	limits *limits
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if len(config.Tools.Namespaces) == 0 && len(config.Tools.Categories) == 0 {
		return nil, fmt.Errorf("%w: tools.namespaces and tools.categories are empty, so tools may touch no page", ErrOutOfScope)
	}
	// The run that asked is stamped on every call's user agent, so a change traces back to it.
	c := s.client(config, userAgentBase+" ("+req.Origin+")")
	st, err := readSite(ctx, c, config.URL)
	if err != nil {
		return nil, err
	}
	l, err := s.limits(ctx, config, c)
	if err != nil {
		return nil, err
	}
	return &engine{config: config, client: c, site: st, origin: req.Origin, limits: l}, nil
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// current is a page as a tool reads it: its latest revision with its wikitext, and its categories.
type current struct {
	page *page
	rev  *revision
}

func (c *current) text() string { return c.rev.Slots.Main.Content }

// readPage reads a page by title with its latest revision. One that only some may read is answered for as if it were not there.
func (e *engine) readPage(ctx context.Context, title string) (*current, error) {
	set := newPageSet()
	err := e.client.query(ctx, url.Values{
		"titles":  {normalizeTitle(title)},
		"prop":    {"info|categories|revisions"},
		"inprop":  {"url"},
		"clprop":  {"hidden"},
		"cllimit": {"max"},
		"rvprop":  {"ids|timestamp|user|content"},
		"rvslots": {"main"},
	}, set.add)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", oneLine(title), err)
	}
	pages := set.list()
	if len(pages) != 1 || pages[0].Missing || pages[0].Invalid || pages[0].PageID == 0 {
		return nil, status.Error(codes.NotFound, "no page "+oneLine(title))
	}
	p := pages[0]
	limited, err := e.limits.limited(ctx, []string{p.Title})
	if err != nil {
		return nil, err
	}
	if limited[p.Title] {
		return nil, status.Error(codes.NotFound, "no page "+oneLine(title))
	}
	rev := p.latest()
	if rev == nil {
		return nil, status.Error(codes.NotFound, "page "+oneLine(p.Title)+" has no readable revision")
	}
	if rev.Slots.Main.TextHidden || rev.Slots.Main.TextMissing {
		return nil, fmt.Errorf("the current text of %s is hidden: %w", oneLine(p.Title), ErrNotReady)
	}
	return &current{page: p, rev: rev}, nil
}

// allowed checks tools may touch a page: its namespace is listed, or it is in a listed category and is neither a talk page nor a user page.
func (e *engine) allowed(p *page) error {
	if why := forbiddenNamespace(p.NS); why != "" {
		return fmt.Errorf("%w: %s: %s", ErrOutOfScope, oneLine(p.Title), why)
	}
	if slices.Contains(e.config.Tools.Namespaces, p.NS) {
		return nil
	}
	if p.NS%2 == 0 {
		for _, c := range p.Categories {
			if e.allowedCategory(e.site.categoryName(c.Title)) {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: %s is in no namespace or category tools may touch", ErrOutOfScope, oneLine(p.Title))
}

func (e *engine) allowedCategory(name string) bool {
	for _, c := range e.config.Tools.Categories {
		if e.site.canonical(c) == name {
			return true
		}
	}
	return false
}

// readable reads a page tools may read.
func (e *engine) readable(ctx context.Context, title string) (*current, error) {
	c, err := e.readPage(ctx, title)
	if err != nil {
		return nil, err
	}
	if err := e.allowed(c.page); err != nil {
		return nil, err
	}
	return c, nil
}

// writable reads a page tools may edit: allowed, wikitext and not a redirect.
func (e *engine) writable(ctx context.Context, title string) (*current, error) {
	c, err := e.readable(ctx, title)
	if err != nil {
		return nil, err
	}
	if c.page.Redirect {
		return nil, fmt.Errorf("%s is a redirect: %w", oneLine(c.page.Title), ErrNotReady)
	}
	if c.page.ContentModel != "wikitext" {
		return nil, fmt.Errorf("%s holds %s, not wikitext: %w", oneLine(c.page.Title), c.page.ContentModel, ErrNotReady)
	}
	return c, nil
}

// state is what a write looked at, and the plan made from it.
type state struct {
	plan *pluginsdk.ToolPlan
	cur  *current
	// text is the page's wikitext after the write.
	text    string
	summary string
}

func pageTarget(p *page) string { return "page/" + strconv.FormatInt(p.PageID, 10) }

// categoryLinkPattern matches the links to one category in wikitext, with any sort key, and the line break after a link on a line of its own.
func (e *engine) categoryLinkPattern(name string) *regexp.Regexp {
	var prefixes []string
	for _, p := range e.site.categoryPrefixes() {
		prefixes = append(prefixes, namePattern(p))
	}
	if len(prefixes) == 0 {
		prefixes = []string{"category"}
	}
	slices.Sort(prefixes)
	// On a first-letter wiki the first letter of the name matches in either case.
	first, rest := "", name
	if e.site.Case != "case-sensitive" && name != "" {
		r := []rune(name)
		first = "[" + regexp.QuoteMeta(strings.ToUpper(string(r[0]))) + regexp.QuoteMeta(strings.ToLower(string(r[0]))) + "]"
		rest = string(r[1:])
	}
	return regexp.MustCompile(`(?i:\[\[\s*(?:` + strings.Join(prefixes, "|") + `)\s*:)\s*` + first + namePattern(rest) + `\s*(?:\|[^\]]*)?\]\](?:[ \t]*\n)?`)
}

// namePattern matches a name with spaces and underscores interchangeable.
func namePattern(name string) string {
	var b strings.Builder
	for _, part := range strings.Split(normalizeTitle(name), " ") {
		if b.Len() > 0 {
			b.WriteString(`[ _]+`)
		}
		b.WriteString(regexp.QuoteMeta(part))
	}
	return b.String()
}

func (e *engine) inCategory(p *page, name string) bool {
	return slices.ContainsFunc(p.Categories, func(c titleRef) bool { return e.site.categoryName(c.Title) == name })
}

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	switch req.Tool {
	case toolEditPage:
		c, err := e.writable(ctx, req.StringParam("title"))
		if err != nil {
			return nil, err
		}
		text := req.StringParam("text")
		if strings.TrimSpace(text) == strings.TrimSpace(c.text()) {
			return nil, fmt.Errorf("%s already has this text: %w", oneLine(c.page.Title), ErrNotReady)
		}
		summary := e.summary(req.StringParam("summary"), "Edit")
		return &state{cur: c, text: text, summary: summary, plan: &pluginsdk.ToolPlan{
			Target: pageTarget(c.page), TargetKind: kindPage,
			Summary:      "Replace the text of " + oneLine(c.page.Title),
			Before:       mustJSON(map[string]any{"revision_id": c.rev.RevID, "bytes": len(c.text())}),
			After:        mustJSON(map[string]any{"bytes": len(text), "summary": summary}),
			Diff:         diffLines(c.text(), text),
			Precondition: fingerprint(req.Tool, c.page.PageID, c.rev.RevID, text, summary),
		}}, nil

	case toolRestoreRevision:
		c, err := e.writable(ctx, req.StringParam("title"))
		if err != nil {
			return nil, err
		}
		want, err := strconv.ParseInt(req.StringParam("revision_id"), 10, 64)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "revision_id is not a revision ID")
		}
		if want == c.rev.RevID {
			return nil, fmt.Errorf("revision %d is already the current revision of %s: %w", want, oneLine(c.page.Title), ErrNotReady)
		}
		old, err := e.revision(ctx, want)
		if err != nil {
			return nil, err
		}
		if old.page != c.page.PageID {
			return nil, status.Error(codes.NotFound, fmt.Sprintf("%s has no revision %d", oneLine(c.page.Title), want))
		}
		if old.hidden {
			return nil, fmt.Errorf("the text of revision %d is hidden: %w", want, ErrNotReady)
		}
		summary := e.summary("", fmt.Sprintf("Restore revision %d", want))
		var warnings []string
		if strings.TrimSpace(old.text) == strings.TrimSpace(c.text()) {
			warnings = append(warnings, "The revision holds the page's current text, so restoring it changes nothing but adds a revision.")
		}
		return &state{cur: c, text: old.text, summary: summary, plan: &pluginsdk.ToolPlan{
			Target: pageTarget(c.page), TargetKind: kindPage,
			Summary:      fmt.Sprintf("Restore revision %d of %s", want, oneLine(c.page.Title)),
			Before:       mustJSON(map[string]any{"revision_id": c.rev.RevID, "bytes": len(c.text())}),
			After:        mustJSON(map[string]any{"restored": want, "bytes": len(old.text)}),
			Diff:         diffLines(c.text(), old.text),
			Precondition: fingerprint(req.Tool, c.page.PageID, c.rev.RevID, want, summary),
			Warnings:     warnings,
		}}, nil

	case toolAddCategory, toolRemoveCategory:
		c, err := e.writable(ctx, req.StringParam("title"))
		if err != nil {
			return nil, err
		}
		name := e.site.categoryName(req.StringParam("category"))
		if name == "" {
			return nil, status.Error(codes.InvalidArgument, "category is empty")
		}
		pattern := e.categoryLinkPattern(name)
		text, verb := c.text(), ""
		if req.Tool == toolAddCategory {
			if e.inCategory(c.page, name) || pattern.MatchString(text) {
				return nil, fmt.Errorf("%s is already in %s: %w", oneLine(c.page.Title), name, ErrNotReady)
			}
			text = strings.TrimRight(text, "\n") + "\n[[" + e.site.categoryTitle(name) + "]]"
			verb = "Add " + oneLine(c.page.Title) + " to " + name
		} else {
			if !pattern.MatchString(text) {
				if e.inCategory(c.page, name) {
					return nil, fmt.Errorf("a template puts %s in %s, so only editing the template or the page can take it out: %w", oneLine(c.page.Title), name, ErrNotReady)
				}
				return nil, fmt.Errorf("%s is not in %s: %w", oneLine(c.page.Title), name, ErrNotReady)
			}
			text = strings.TrimRight(pattern.ReplaceAllString(text, ""), "\n")
			verb = "Remove " + oneLine(c.page.Title) + " from " + name
		}
		summary := e.summary("", verb)
		return &state{cur: c, text: text, summary: summary, plan: &pluginsdk.ToolPlan{
			Target: pageTarget(c.page), TargetKind: kindPage,
			Summary:      verb,
			Before:       mustJSON(map[string]any{"revision_id": c.rev.RevID}),
			After:        mustJSON(map[string]any{"category": name}),
			Diff:         diffLines(c.text(), text),
			Precondition: fingerprint(req.Tool, c.page.PageID, c.rev.RevID, name),
		}}, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

// summary is an edit summary naming what asked for the edit.
func (e *engine) summary(given, fallback string) string {
	s := oneLine(given)
	if s == "" {
		s = fallback
	}
	by := capText(oneLine(e.origin), 150)
	if strings.HasPrefix(by, pluginsdk.TaskRunOrigin) {
		by = "task run " + by
	}
	return capText(s, maxSummary) + " (Marmot " + by + ")"
}

type oldRevision struct {
	page   int64
	text   string
	hidden bool
}

// revision reads one revision's page and text.
func (e *engine) revision(ctx context.Context, id int64) (*oldRevision, error) {
	set := newPageSet()
	if err := e.client.query(ctx, url.Values{"revids": {strconv.FormatInt(id, 10)}, "prop": {"revisions"}, "rvprop": {"ids|content"}, "rvslots": {"main"}}, set.add); err != nil {
		return nil, fmt.Errorf("reading revision %d: %w", id, err)
	}
	for _, p := range set.list() {
		for _, r := range p.Revisions {
			if r.RevID == id {
				return &oldRevision{page: p.PageID, text: r.Slots.Main.Content, hidden: r.Slots.Main.TextHidden || r.Slots.Main.TextMissing}, nil
			}
		}
	}
	return nil, status.Error(codes.NotFound, fmt.Sprintf("no revision %d", id))
}

// canBot says whether the account has the bot right, so its edits can be marked as bot edits.
func (e *engine) canBot(ctx context.Context) (bool, error) {
	var out struct {
		Query struct {
			UserInfo struct {
				Rights []string `json:"rights"`
			} `json:"userinfo"`
		} `json:"query"`
	}
	if err := e.client.get(ctx, url.Values{"action": {"query"}, "meta": {"userinfo"}, "uiprop": {"rights"}}, &out); err != nil {
		return false, fmt.Errorf("reading the account's rights: %w", err)
	}
	return slices.Contains(out.Query.UserInfo.Rights, "bot"), nil
}

// edit saves text as the page's new revision on top of the revision the plan read. baserevid and basetimestamp make MediaWiki refuse the edit as a conflict if anyone saved the page since.
func (e *engine) edit(ctx context.Context, st *state) (int64, int64, error) {
	if !e.client.authenticated() {
		return 0, 0, fmt.Errorf("%w: edits need a bot password or an OAuth access token, so they are never made anonymously", ErrOutOfScope)
	}
	bot, err := e.canBot(ctx)
	if err != nil {
		return 0, 0, err
	}
	token, err := e.client.token(ctx)
	if err != nil {
		return 0, 0, err
	}
	params := url.Values{
		"action":        {"edit"},
		"pageid":        {strconv.FormatInt(st.cur.page.PageID, 10)},
		"text":          {st.text},
		"summary":       {st.summary},
		"baserevid":     {strconv.FormatInt(st.cur.rev.RevID, 10)},
		"basetimestamp": {st.cur.rev.Timestamp},
		"nocreate":      {"1"},
		"watchlist":     {"nochange"},
		"contentmodel":  {"wikitext"},
		"token":         {token},
	}
	if bot {
		params.Set("bot", "1")
	}
	var out struct {
		Edit struct {
			Result   string `json:"result"`
			OldRevID int64  `json:"oldrevid"`
			NewRevID int64  `json:"newrevid"`
			NoChange bool   `json:"nochange"`
		} `json:"edit"`
	}
	if err := e.client.post(ctx, params, &out); err != nil {
		switch codeOf(err) {
		case "editconflict", "missingtitle", "pagedeleted":
			return 0, 0, ErrStale
		}
		return 0, 0, fmt.Errorf("editing %s: %w", oneLine(st.cur.page.Title), err)
	}
	if out.Edit.Result != "Success" {
		return 0, 0, fmt.Errorf("editing %s: the wiki did not save the edit (%s): %w", oneLine(st.cur.page.Title), oneLine(out.Edit.Result), ErrNotReady)
	}
	if out.Edit.NoChange {
		return st.cur.rev.RevID, st.cur.rev.RevID, nil
	}
	// A save on top of a later revision means MediaWiki merged the edit into someone else's change.
	if out.Edit.OldRevID != 0 && out.Edit.OldRevID != st.cur.rev.RevID {
		return out.Edit.OldRevID, out.Edit.NewRevID, fmt.Errorf("editing %s: someone saved revision %d after the plan and MediaWiki merged this edit into it as revision %d; check the page", oneLine(st.cur.page.Title), out.Edit.OldRevID, out.Edit.NewRevID)
	}
	return st.cur.rev.RevID, out.Edit.NewRevID, nil
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolReadPage:
		return e.readTool(ctx, req)
	case toolSearchPages:
		return e.search(ctx, req)
	}

	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if st.plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	result := &pluginsdk.ToolResult{Target: st.plan.Target, TargetKind: st.plan.TargetKind, Before: st.plan.Before, After: st.plan.After}
	old, revID, err := e.edit(ctx, st)
	if err != nil {
		return nil, err
	}
	title := oneLine(st.cur.page.Title)
	result.After = mustJSON(map[string]any{"revision_id": revID, "url": e.site.pageURL(st.cur.page.Title)})
	if revID == old {
		result.Summary = "The wiki saved no change to " + title
		return result, nil
	}
	switch req.Tool {
	case toolEditPage:
		result.Summary = fmt.Sprintf("Replaced the text of %s; revision %d keeps the old text", title, old)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRestoreRevision, Params: map[string]any{"title": title, "revision_id": strconv.FormatInt(old, 10)}}
	case toolRestoreRevision:
		result.Summary = fmt.Sprintf("Restored revision %s of %s; revision %d keeps the text it replaced", req.StringParam("revision_id"), title, old)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRestoreRevision, Params: map[string]any{"title": title, "revision_id": strconv.FormatInt(old, 10)}}
	case toolAddCategory:
		name := e.site.categoryName(req.StringParam("category"))
		result.Summary = "Added " + title + " to " + name
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRemoveCategory, Params: map[string]any{"title": title, "category": name}}
	case toolRemoveCategory:
		name := e.site.categoryName(req.StringParam("category"))
		result.Summary = "Removed " + title + " from " + name
		result.Undo = &pluginsdk.ToolRequest{Tool: toolAddCategory, Params: map[string]any{"title": title, "category": name}}
	}
	return result, nil
}

// diffLines is a whole-text diff: the old lines removed and the new ones added, cut to keep a plan small.
func diffLines(before, after string) string {
	var b strings.Builder
	for _, l := range splitLines(before) {
		b.WriteString("- " + l + "\n")
	}
	for _, l := range splitLines(after) {
		b.WriteString("+ " + l + "\n")
	}
	return capText(b.String(), 16<<10)
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

func (e *engine) readTool(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	c, err := e.readable(ctx, req.StringParam("title"))
	if err != nil {
		return nil, err
	}
	var categories []string
	for _, cat := range c.page.Categories {
		if !cat.Hidden {
			categories = append(categories, e.site.categoryName(cat.Title))
		}
	}
	text := stripControl(c.text())
	return &pluginsdk.ToolResult{
		Target: pageTarget(c.page), TargetKind: kindPage,
		Summary: "Text of " + oneLine(c.page.Title),
		Output: mustJSON(map[string]any{
			"page_id": c.page.PageID, "title": oneLine(c.page.Title), "namespace_id": c.page.NS, "categories": categories,
			"revision_id": c.rev.RevID, "content_model": c.page.ContentModel, "url": e.site.pageURL(c.page.Title),
			"text": capText(text, maxReadText), "truncated": len(text) > maxReadText,
		}),
		Untrusted: true,
	}, nil
}

// searchNamespaces are the namespaces a search covers: the allowed ones, and when categories are allowed, the catalogued namespaces that are neither talk nor user namespaces, whose hits are then kept only when in an allowed category.
func (e *engine) searchNamespaces() []int {
	var out []int
	for _, id := range e.config.Tools.Namespaces {
		if forbiddenNamespace(id) == "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(e.config.Tools.Categories) > 0 {
		for _, id := range e.config.Namespaces {
			if forbiddenNamespace(id) == "" && id%2 == 0 && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

var searchMatchTag = regexp.MustCompile(`<[^>]*>`)

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultHits
	}
	namespaces := e.searchNamespaces()
	if len(namespaces) == 0 {
		return nil, fmt.Errorf("%w: no namespace may be searched", ErrOutOfScope)
	}
	nsParts := make([]string, len(namespaces))
	for i, id := range namespaces {
		nsParts[i] = strconv.Itoa(id)
	}
	var out struct {
		Query struct {
			Search []struct {
				NS      int    `json:"ns"`
				Title   string `json:"title"`
				PageID  int64  `json:"pageid"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	// Ask for more than the limit, since hits outside the allowed categories are dropped.
	if err := e.client.get(ctx, url.Values{
		"action": {"query"}, "list": {"search"}, "srsearch": {req.StringParam("query")}, "srnamespace": {strings.Join(nsParts, "|")},
		"srlimit": {"50"}, "srprop": {"snippet"}, "srwhat": {"text"},
	}, &out); err != nil {
		return nil, fmt.Errorf("searching: %w", err)
	}
	// Hits only a category allows are checked against the categories they are in now.
	inCategory := map[int64]bool{}
	var check []string
	for _, h := range out.Query.Search {
		if !slices.Contains(e.config.Tools.Namespaces, h.NS) {
			check = append(check, strconv.FormatInt(h.PageID, 10))
		}
	}
	if len(check) > 0 && len(e.config.Tools.Categories) > 0 {
		cats := make([]string, len(e.config.Tools.Categories))
		for i, c := range e.config.Tools.Categories {
			cats[i] = e.site.categoryTitle(c)
		}
		set := newPageSet()
		if err := e.client.query(ctx, url.Values{"pageids": {strings.Join(check, "|")}, "prop": {"categories"}, "clcategories": {strings.Join(cats, "|")}, "cllimit": {"max"}}, set.add); err != nil {
			return nil, fmt.Errorf("checking the categories of search hits: %w", err)
		}
		for _, p := range set.list() {
			if len(p.Categories) > 0 {
				inCategory[p.PageID] = true
			}
		}
	}
	titles := make([]string, len(out.Query.Search))
	for i, h := range out.Query.Search {
		titles[i] = h.Title
	}
	limited, err := e.limits.limited(ctx, titles)
	if err != nil {
		return nil, err
	}
	type match struct {
		PageID  int64  `json:"page_id"`
		Title   string `json:"title"`
		URL     string `json:"url"`
		Snippet string `json:"snippet,omitempty"`
	}
	matches := []match{}
	for _, h := range out.Query.Search {
		if int64(len(matches)) >= limit {
			break
		}
		if limited[h.Title] || forbiddenNamespace(h.NS) != "" || (!slices.Contains(e.config.Tools.Namespaces, h.NS) && !inCategory[h.PageID]) {
			continue
		}
		snippet := html.UnescapeString(searchMatchTag.ReplaceAllString(h.Snippet, ""))
		matches = append(matches, match{PageID: h.PageID, Title: oneLine(h.Title), URL: e.site.pageURL(h.Title), Snippet: capText(oneLine(snippet), maxSnippet)})
	}
	return &pluginsdk.ToolResult{
		Target: "search", TargetKind: kindPage,
		Summary:   fmt.Sprintf("%d matching pages", len(matches)),
		Output:    mustJSON(map[string]any{"matches": matches}),
		Untrusted: true,
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	var ve pluginsdk.ValidationErrors
	if errors.As(err, &ve) {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if denied(err) || codeOf(err) == "protectedpage" || codeOf(err) == "cascadeprotected" {
		return status.Error(codes.PermissionDenied, err.Error())
	}
	if statusOf(err) == http.StatusNotFound {
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}
