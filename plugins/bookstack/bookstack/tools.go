package bookstack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools search, read, update and create pages in the books the runner's tools.books lists. Every write is refused if its target changed after the plan, names its task run in the page's revision changelog, and never touches a draft. Nothing reads revisions, comments or users, and the only delete removes a page these tools created, proven by the receipt the creation returned.

const (
	toolSearchPages       = "search_pages"
	toolReadPage          = "read_page"
	toolUpdatePage        = "update_page"
	toolCreatePage        = "create_page"
	toolDeleteCreatedPage = "delete_created_page"
)

// kindPage is the one kind of object the tools change and the trigger reports.
const kindPage pluginsdk.TargetKind = "bookstack/page"

const (
	defaultHits = 10
	maxHits     = 25
	maxSnippet  = 300
	// maxReadText caps the text a read returns, well inside the SDK's cap on a read's output once encoded.
	maxReadText = 64 << 10
	// maxWriteText is the most text a write takes: what a tool parameter can carry. A page whose current text is longer cannot be updated, because the undo could not carry it back.
	maxWriteText  = pluginsdk.MaxLongStringParamLength
	maxNameLen    = 255
	maxChangelog  = 180
	receiptHexLen = 32
	maxPageID     = 1 << 40
	// maxToolBooks bounds the books one search reads, one request each.
	maxToolBooks = 50
	// maxDiffSide caps each side of a plan's diff.
	maxDiffSide = 8 << 10
)

// slugParamPattern is a book or chapter slug in a tool parameter.
const slugParamPattern = `[\p{Ll}\p{Lo}\p{N}_-]{1,255}`

var pageIDParam = pluginsdk.ToolParam{Name: "page_id", Description: "The page's ID, from its permalink /link/<id> or a search result", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxPageID}

// ToolSpecs is the plugin's tool manifest. Every tool works only on pages in the books the runner's tools.books lists, and none reaches a draft.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSearchPages, Version: 1, Title: "Search pages",
			Description: "Searches the pages of the books listed in tools.books with BookStack's own search, and returns up to 25 matches with each page's name, book, chapter, tags, link and an extract. Search filters and tag terms in the query are ignored, so it never widens its own scope. The names and extracts are wiki text and untrusted.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 200},
				{Name: "book", Description: "Search only this allowed book, by slug", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: slugParamPattern},
				{Name: "limit", Description: "How many matches to return, from 1 to 25. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHits},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolReadPage, Version: 1, Title: "Read a page",
			Description:   "Returns a page's name, book, chapter, tags, link and text as Markdown, cut at 64 KiB, for a published page in a book listed in tools.books. The text is wiki text and untrusted.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{pageIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolUpdatePage, Version: 1, Title: "Replace a page's text",
			Description: "Replaces the text of a published page in a book listed in tools.books, and optionally its name, only if no one has changed the page since the plan. BookStack keeps the old text as a revision whose changelog names the task run. " +
				"Undone by putting back the Markdown or HTML and the name it replaced; a page whose current text is over 64 KiB is refused, because the undo could not carry it.",
			Targets: []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				pageIDParam,
				{Name: "content", Description: "The page's whole new text, in the format given", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteText, Multiline: true},
				{Name: "format", Description: "Whether content is markdown or html. Defaults to markdown", Type: pluginsdk.ParamEnum, Enum: []string{"markdown", "html"}},
				{Name: "name", Description: "A new name for the page. Leave empty to keep its name", Type: pluginsdk.ParamString, MaxLength: maxNameLen},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolUpdatePage,
		},
		{
			Name: toolCreatePage, Version: 1, Title: "Create a page",
			Description: "Creates a page in a book listed in tools.books, at the end of the book or of one of its chapters, with a footer naming the task run. " +
				"Undone by deleting the page, which BookStack moves to its recycle bin.",
			Targets: []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				{Name: "book", Description: "The book to create the page in, by slug", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: slugParamPattern},
				{Name: "chapter", Description: "A chapter of that book to put the page in, by slug. Leave empty for the book itself", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: slugParamPattern},
				{Name: "name", Description: "The page's name", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameLen},
				{Name: "content", Description: "The page's text, in Markdown", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteText - 512, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDeleteCreatedPage,
		},
		{
			// Here as the inverse of create_page. It acts only on a page create_page made, proven by the receipt it returned, which nothing else can make.
			Name: toolDeleteCreatedPage, Version: 1, Title: "Delete a created page",
			Description: "Deletes a page create_page made, named by the page and the receipt it returned, so it cannot touch anyone else's page. BookStack moves the page to its recycle bin, where an admin can restore it; the plugin cannot. A page made before the token changed must be deleted in BookStack.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				pageIDParam,
				{Name: "receipt", Description: "The receipt create_page returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

var (
	// ErrStale is returned when the page or book changed after the tool was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a book tools.books leaves out, or a draft.
	ErrOutOfScope = errors.New("outside what the pipeline's tools may touch")
	// ErrNotOurs is returned for a page the tools did not create.
	ErrNotOurs = errors.New("not created by this plugin's tools")
	// ErrNotFound is returned for a book, chapter or page the token's user cannot see.
	ErrNotFound = errors.New("not found")
	// ErrBadInput is returned for parameters the tool cannot use.
	ErrBadInput = errors.New("invalid input")
	// ErrTooLarge is returned for a page whose current text an undo could not carry back.
	ErrTooLarge = errors.New("too large to undo")
)

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrTooLarge):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs), errors.Is(err, errBlind):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrBadInput):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusUnprocessableEntity:
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return err
}

type engine struct {
	config  *Config
	w       *wiki
	origin  string
	allowed map[int64]listedEntity
	order   []int64
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if len(config.Tools.Books) == 0 {
		return nil, fmt.Errorf("%w: the pipeline's tools.books setting lists no book", ErrOutOfScope)
	}
	if len(config.Tools.Books) > maxToolBooks {
		return nil, fmt.Errorf("%w: tools.books lists more than %d books", ErrBadInput, maxToolBooks)
	}
	w := newWiki(config, s.client(config))
	all, err := w.listBooks(ctx)
	if err != nil {
		return nil, err
	}
	books, err := resolveBooks("tools.books", config.Tools.Books, all)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadInput, err)
	}
	e := &engine{config: config, w: w, origin: origin, allowed: map[int64]listedEntity{}}
	for _, b := range books {
		e.allowed[b.ID] = b
		e.order = append(e.order, b.ID)
	}
	return e, nil
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	st, err := e.look(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return st.plan, nil
}

// ExecuteTool runs a read, or a write after checking nothing changed since its plan.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	switch req.Tool {
	case toolSearchPages:
		res, err := e.search(ctx, req)
		return res, wireError(err)
	case toolReadPage:
		res, err := e.read(ctx, req)
		return res, wireError(err)
	}
	st, err := e.look(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	if st.plan.Precondition != req.Precondition {
		return nil, wireError(ErrStale)
	}
	var res *pluginsdk.ToolResult
	switch req.Tool {
	case toolUpdatePage:
		res, err = e.update(ctx, st)
	case toolCreatePage:
		res, err = e.create(ctx, st)
	case toolDeleteCreatedPage:
		res, err = e.deleteCreated(ctx, st)
	}
	return res, wireError(err)
}

// book finds an allowed book by a tool's slug for it.
func (e *engine) book(slug string) (listedEntity, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	for _, id := range e.order {
		if b := e.allowed[id]; strings.EqualFold(b.Slug, slug) {
			return b, nil
		}
	}
	return listedEntity{}, fmt.Errorf("%w: book %q is not in the pipeline's tools.books setting", ErrOutOfScope, slug)
}

func noPage(id int64) error {
	return fmt.Errorf("%w: the token's user can see no page %d", ErrNotFound, id)
}

// page reads a published page the tools may act on: one in an allowed book that everyone may see.
func (e *engine) page(ctx context.Context, id int64) (*page, error) {
	var p page
	if err := e.w.c.get(ctx, "/api/pages/"+strconv.FormatInt(id, 10), nil, &p); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
			return nil, noPage(id)
		}
		return nil, fmt.Errorf("reading page %d: %w", id, err)
	}
	if _, ok := e.allowed[p.BookID]; !ok {
		return nil, fmt.Errorf("%w: page %d is not in a book the pipeline's tools.books setting lists", ErrOutOfScope, id)
	}
	if p.Draft {
		return nil, fmt.Errorf("%w: page %d is a draft", ErrOutOfScope, id)
	}
	if hidden, err := e.w.hidden(ctx, pageItems(p.ID, p.ChapterID, p.BookID)); err != nil {
		return nil, err
	} else if hidden {
		return nil, noPage(id)
	}
	return &p, nil
}

func (e *engine) pageTarget(p *page) string {
	return e.allowed[p.BookID].Slug + "/" + strconv.FormatInt(p.ID, 10)
}

func (e *engine) pageLink(p *page) string {
	return e.w.pageURL(e.allowed[p.BookID].Slug, p)
}

// askedBy words what asked for the tool, a task run, a chat turn or an MCP call.
func (e *engine) askedBy() string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // an origin that can't be read is worded as Marmot alone
	return origin.Label()
}

// changelog is the revision note every write leaves, naming what asked for it.
func (e *engine) changelog() string {
	if run, ok := strings.CutPrefix(e.origin, pluginsdk.TaskRunOrigin); ok {
		return capText("Marmot task run "+oneLine(run), maxChangelog)
	}
	return capText(oneLine(e.askedBy()), maxChangelog)
}

func (e *engine) footer() string {
	return "_Created by " + oneLine(e.askedBy()) + "_"
}

// state is what a write looked at, and the plan made from it.
type state struct {
	req     pluginsdk.ToolRequest
	book    listedEntity
	chapter *contentItem
	page    *page
	// before is the page's text and format before an update.
	before, beforeFormat string
	plan                 *pluginsdk.ToolPlan
}

// current is a page's stored text and the format it is in: its Markdown when it has any, else its stored HTML.
func current(p *page) (string, string) {
	if p.Markdown != "" {
		return p.Markdown, "markdown"
	}
	return p.RawHTML, "html"
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func diffSide(mark, s string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(capText(s, maxDiffSide), "\n") {
		b.WriteString(mark + line + "\n")
	}
	return b.String()
}

func (e *engine) look(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	st := &state{req: req}
	id, _ := req.IntParam("page_id")
	switch req.Tool {
	case toolUpdatePage:
		p, err := e.page(ctx, id)
		if err != nil {
			return nil, err
		}
		st.page = p
		st.before, st.beforeFormat = current(p)
		if len(st.before) > maxWriteText {
			return nil, fmt.Errorf("%w: page %d holds %d bytes, more than the %d an undo can put back; edit it in BookStack", ErrTooLarge, id, len(st.before), maxWriteText)
		}
		format := req.StringParam("format")
		if format == "" {
			format = "markdown"
		}
		if format != "markdown" && format != "html" {
			return nil, fmt.Errorf("%w: format must be markdown or html", ErrBadInput)
		}
		name := oneLine(req.StringParam("name"))
		if name == "" {
			name = oneLine(p.Name)
		}
		content := req.StringParam("content")
		if strings.TrimSpace(content) == "" {
			return nil, fmt.Errorf("%w: the content is empty", ErrBadInput)
		}
		st.plan = &pluginsdk.ToolPlan{
			Target:       e.pageTarget(p),
			TargetKind:   kindPage,
			Summary:      fmt.Sprintf("Replace the text of the page %q", capText(oneLine(p.Name), 80)),
			Before:       mustJSON(map[string]any{"name": oneLine(p.Name), "format": st.beforeFormat, "bytes": len(st.before)}),
			After:        mustJSON(map[string]any{"name": name, "format": format, "bytes": len(content)}),
			Diff:         diffSide("- ", st.before) + diffSide("+ ", content),
			Precondition: fmt.Sprintf("page:%d:%s:%d:%s", p.ID, p.UpdatedAt, p.RevisionCount, digest(p.Name, p.RawHTML, p.Markdown)),
		}
		if st.beforeFormat != format {
			st.plan.Warnings = append(st.plan.Warnings, fmt.Sprintf("the page is stored as %s and will be stored as %s", st.beforeFormat, format))
		}
		return st, nil
	case toolCreatePage:
		b, err := e.book(req.StringParam("book"))
		if err != nil {
			return nil, err
		}
		st.book = b
		if hidden, err := e.w.hidden(ctx, bookItems(b.ID)); err != nil {
			return nil, err
		} else if hidden {
			return nil, fmt.Errorf("%w: the wiki has no book %q that everyone may see", ErrNotFound, b.Slug)
		}
		name := oneLine(req.StringParam("name"))
		if name == "" {
			return nil, fmt.Errorf("%w: the name is empty", ErrBadInput)
		}
		target := b.Slug
		precondition := "book:" + strconv.FormatInt(b.ID, 10) + ":" + b.Slug
		if slug := strings.ToLower(strings.TrimSpace(req.StringParam("chapter"))); slug != "" {
			var full book
			if err := e.w.c.get(ctx, "/api/books/"+strconv.FormatInt(b.ID, 10), nil, &full); err != nil {
				return nil, fmt.Errorf("reading book %s: %w", b.Slug, err)
			}
			i := slices.IndexFunc(full.Contents, func(c contentItem) bool { return c.Type == "chapter" && strings.EqualFold(c.Slug, slug) })
			hidden := i < 0
			if !hidden {
				if hidden, err = e.w.hidden(ctx, chapterItems(full.Contents[i].ID, b.ID)); err != nil {
					return nil, err
				}
			}
			if hidden {
				return nil, fmt.Errorf("%w: book %s has no chapter %q", ErrNotFound, b.Slug, slug)
			}
			st.chapter = &full.Contents[i]
			target += "/" + st.chapter.Slug
			precondition += ":chapter:" + strconv.FormatInt(st.chapter.ID, 10) + ":" + st.chapter.Slug
		}
		st.plan = &pluginsdk.ToolPlan{
			Target:       target,
			TargetKind:   kindPage,
			Summary:      fmt.Sprintf("Create the page %q in %s", capText(name, 80), target),
			After:        mustJSON(map[string]any{"book": b.Slug, "name": name}),
			Diff:         diffSide("+ ", req.StringParam("content")),
			Precondition: precondition,
		}
		return st, nil
	case toolDeleteCreatedPage:
		if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(e.receipt(id))) {
			return nil, fmt.Errorf("%w: the receipt does not match the page", ErrNotOurs)
		}
		p, err := e.page(ctx, id)
		if err != nil {
			return nil, err
		}
		st.page = p
		st.plan = &pluginsdk.ToolPlan{
			Target:       e.pageTarget(p),
			TargetKind:   kindPage,
			Summary:      fmt.Sprintf("Delete the page %q, which Marmot created", capText(oneLine(p.Name), 80)),
			Before:       mustJSON(map[string]any{"page_id": p.ID, "name": oneLine(p.Name)}),
			Precondition: fmt.Sprintf("page:%d:%s:%d", p.ID, p.UpdatedAt, p.RevisionCount),
		}
		if p.RevisionCount > 1 {
			st.plan.Warnings = append(st.plan.Warnings, "the page was edited after it was created, and those edits go to the recycle bin with it")
		}
		return st, nil
	}
	return nil, fmt.Errorf("%w: unknown tool %q", ErrBadInput, req.Tool)
}

// receipt proves a page was created by these tools with this token: an HMAC keyed by the token's secret, over the wiki and page. Nothing without the secret can make one, so delete_created_page cannot be pointed at someone else's page. A changed token makes older receipts unusable, which only means an old page must be deleted by hand.
func (e *engine) receipt(pageID int64) string {
	k := hmac.New(sha256.New, []byte(e.config.TokenSecret))
	k.Write([]byte("marmot-plugin-bookstack page receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(e.w.host() + "\x00" + strconv.FormatInt(pageID, 10)))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

func (e *engine) update(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	format := st.req.StringParam("format")
	if format == "" {
		format = "markdown"
	}
	body := map[string]any{format: st.req.StringParam("content"), "changelog": e.changelog()}
	if name := oneLine(st.req.StringParam("name")); name != "" {
		body["name"] = name
	}
	var p page
	if err := e.w.c.send(ctx, http.MethodPut, "/api/pages/"+strconv.FormatInt(st.page.ID, 10), body, &p); err != nil {
		return nil, fmt.Errorf("updating page %d: %w", st.page.ID, err)
	}
	return &pluginsdk.ToolResult{
		Target:     st.plan.Target,
		TargetKind: kindPage,
		Summary:    "Replaced the page's text",
		Before:     st.plan.Before,
		After:      st.plan.After,
		Undo: &pluginsdk.ToolRequest{Tool: toolUpdatePage, Params: map[string]any{
			"page_id": st.page.ID, "content": st.before, "format": st.beforeFormat, "name": oneLine(st.page.Name),
		}},
	}, nil
}

func (e *engine) create(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	body := map[string]any{
		"name":      oneLine(st.req.StringParam("name")),
		"markdown":  strings.TrimRight(st.req.StringParam("content"), "\n ") + "\n\n" + e.footer(),
		"changelog": e.changelog(),
	}
	if st.chapter != nil {
		body["chapter_id"] = st.chapter.ID
	} else {
		body["book_id"] = st.book.ID
	}
	var made page
	if err := e.w.c.send(ctx, http.MethodPost, "/api/pages", body, &made); err != nil {
		return nil, fmt.Errorf("creating the page in %s: %w", st.plan.Target, err)
	}
	return &pluginsdk.ToolResult{
		Target:     st.book.Slug + "/" + strconv.FormatInt(made.ID, 10),
		TargetKind: kindPage,
		Summary:    "Created a page in " + st.plan.Target,
		After:      mustJSON(map[string]any{"page_id": made.ID, "url": e.w.pageURL(st.book.Slug, &made)}),
		Undo: &pluginsdk.ToolRequest{Tool: toolDeleteCreatedPage, Params: map[string]any{
			"page_id": made.ID, "receipt": e.receipt(made.ID),
		}},
	}, nil
}

func (e *engine) deleteCreated(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	if err := e.w.c.send(ctx, http.MethodDelete, "/api/pages/"+strconv.FormatInt(st.page.ID, 10), nil, nil); err != nil {
		return nil, fmt.Errorf("deleting page %d: %w", st.page.ID, err)
	}
	return &pluginsdk.ToolResult{
		Target:     st.plan.Target,
		TargetKind: kindPage,
		Summary:    "Moved the page to the recycle bin",
		Before:     st.plan.Before,
	}, nil
}

// searchWords keeps the plain words of a query: BookStack reads {filter} and [tag] terms as filters, so they are dropped and a query cannot change its own scope.
func searchWords(q string) []string {
	var words []string
	for w := range strings.FieldsSeq(q) {
		if !strings.ContainsAny(w, "{}[]") {
			words = append(words, w)
		}
	}
	return words
}

type pageHit struct {
	PageID  int64    `json:"page_id"`
	Name    string   `json:"name"`
	Book    string   `json:"book"`
	Chapter string   `json:"chapter,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	URL     string   `json:"url"`
	Extract string   `json:"extract,omitempty"`
}

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	words := searchWords(req.StringParam("query"))
	if len(words) == 0 {
		return nil, fmt.Errorf("%w: the query has no words to search for", ErrBadInput)
	}
	limit := defaultHits
	if n, ok := req.IntParam("limit"); ok && n >= 1 && n <= maxHits {
		limit = int(n)
	}
	scope := e.order
	target := "allowed books"
	if slug := req.StringParam("book"); slug != "" {
		b, err := e.book(slug)
		if err != nil {
			return nil, err
		}
		scope = []int64{b.ID}
		target = b.Slug
	}
	query := strings.Join(words, " ") + " {type:page}"
	hits := []pageHit{}
	for _, id := range scope {
		if len(hits) >= limit {
			break
		}
		b := e.allowed[id]
		var r struct {
			Data []searchHit `json:"data"`
		}
		q := url.Values{"query": {query}, "count": {strconv.Itoa(limit)}}
		if err := e.w.c.get(ctx, "/api/search/book/"+strconv.FormatInt(id, 10), q, &r); err != nil {
			return nil, fmt.Errorf("searching book %s: %w", b.Slug, err)
		}
		for _, h := range r.Data {
			if h.Type != "page" || h.Draft || h.BookID != id || len(hits) >= limit {
				continue
			}
			if hidden, err := e.w.hidden(ctx, pageItems(h.ID, h.ChapterID, id)); err != nil {
				return nil, err
			} else if hidden {
				continue
			}
			chapter := ""
			if h.ChapterID != 0 {
				hidden, err := e.w.hidden(ctx, chapterItems(h.ChapterID, id))
				if err != nil {
					return nil, err
				}
				if !hidden {
					chapter = oneLine(h.Chapter.Name)
				}
			}
			hits = append(hits, pageHit{
				PageID:  h.ID,
				Name:    oneLine(h.Name),
				Book:    b.Slug,
				Chapter: chapter,
				Tags:    tagStrings(h.Tags),
				URL:     e.w.bookURL(b.Slug) + "/page/" + url.PathEscape(h.Slug),
				Extract: capText(oneLine(textOf(parseHTML(h.Preview.Content).root)), maxSnippet),
			})
		}
	}
	return &pluginsdk.ToolResult{
		Target:     target,
		TargetKind: kindPage,
		Summary:    fmt.Sprintf("Found %d pages in %s", len(hits), target),
		Output:     mustJSON(map[string]any{"pages": hits}),
		Untrusted:  true,
	}, nil
}

func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	id, _ := req.IntParam("page_id")
	p, err := e.page(ctx, id)
	if err != nil {
		return nil, err
	}
	text := pageText(p)
	out := map[string]any{
		"page_id":   p.ID,
		"name":      oneLine(p.Name),
		"book":      e.allowed[p.BookID].Slug,
		"url":       e.pageLink(p),
		"text":      capText(text, maxReadText),
		"truncated": len(text) > maxReadText,
	}
	if t := tagStrings(p.Tags); len(t) > 0 {
		out["tags"] = t
	}
	if p.ChapterID != 0 {
		out["chapter_id"] = p.ChapterID
	}
	return &pluginsdk.ToolResult{
		Target:     e.pageTarget(p),
		TargetKind: kindPage,
		Summary:    fmt.Sprintf("Read the page %q", capText(oneLine(p.Name), 80)),
		Output:     mustJSON(out),
		Untrusted:  true,
	}, nil
}
