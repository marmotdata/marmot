package wikijs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools search and read pages under tools.paths, and update and create pages under tools.write_paths. Every write is checked against the page's updatedAt as the plan saw it, and the call carries the task run in its user agent. Nothing moves pages, reads history or comments, or deletes a page the tools did not create.

// kindPage is the one kind of object the tools change and the trigger reports.
const kindPage pluginsdk.TargetKind = "wikijs/page"

const (
	toolSearchPages       = "search_pages"
	toolReadPage          = "read_page"
	toolUpdatePage        = "update_page"
	toolCreatePage        = "create_page"
	toolDeleteCreatedPage = "delete_created_page"
)

const (
	// maxReadText caps the text read_page returns, well inside the SDK's cap on a read's output once encoded.
	maxReadText = 64 << 10
	// maxWriteText is the most text a write takes: what a tool parameter can carry. A page longer than this cannot be updated, since its undo could not carry the old text.
	maxWriteText   = pluginsdk.MaxLongStringParamLength
	maxTitle       = 255
	maxDescParam   = 1024
	maxSearchHits  = 20
	maxSnippet     = 300
	receiptHexLen  = 32
	maxPageID      = 1 << 31
	maxCreatedTags = 10
)

const (
	localeParamPattern = `[a-z]{2,3}(-[a-zA-Z]{2,4})?`
	tagItem            = `[^\s,/#?&%<>"'\x60]{1,50}`
	tagsParamPattern   = `(` + tagItem + `(,` + tagItem + `){0,9})?`
)

var (
	localeParam = pluginsdk.ToolParam{Name: "locale", Description: "The page's locale, such as en", Type: pluginsdk.ParamString, Required: true, MaxLength: 12, Pattern: localeParamPattern}
	pathParam   = pluginsdk.ToolParam{Name: "path", Description: "The page's path without its locale or a leading slash, such as engineering/runbooks/deploy", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: pathChars}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSearchPages, Version: 1, Title: "Search pages",
			Description:   "Searches the published pages under the paths listed in tools.paths with the wiki's own search, and returns up to 20 with each page's title, description, path, locale and link. The titles and descriptions are wiki text and untrusted.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 200}, {Name: "locale", Description: "Search only pages in this locale, such as en", Type: pluginsdk.ParamString, MaxLength: 12, Pattern: localeParamPattern}},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolReadPage, Version: 1, Title: "Read a page",
			Description:   "Returns the text of a page under a path listed in tools.paths, in the page's own format, with its title, description, tags, last change time and link, cut at 64 KiB. The text is wiki text and untrusted.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{localeParam, pathParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolUpdatePage, Version: 1, Title: "Update a page",
			Description: "Replaces the text, and optionally the title and description, of a page under a path listed in tools.write_paths, only if no one has changed the page since the plan. Its tags, publishing and scripts stay as they are. Undone by restoring the text, title and description it replaced.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{localeParam, pathParam,
				{Name: "content", Description: "The page's whole new text, in the page's own format: Markdown for a Markdown page, HTML for a visual editor page", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteText, Multiline: true},
				{Name: "title", Description: "The page's new title. Leave empty to keep it", Type: pluginsdk.ParamString, MaxLength: maxTitle},
				{Name: "description", Description: "The page's new description. Leave empty to keep it", Type: pluginsdk.ParamString, MaxLength: maxDescParam},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolUpdatePage,
		},
		{
			Name: toolCreatePage, Version: 1, Title: "Create a page",
			Description: "Creates a published Markdown page at a free path under one listed in tools.write_paths. Undone by deleting the page, which works only while its text is the text this tool wrote.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{localeParam, pathParam,
				{Name: "title", Description: "The page's title", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitle},
				{Name: "content", Description: "The page's text, in Markdown", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteText, Multiline: true},
				{Name: "description", Description: "A short description of the page", Type: pluginsdk.ParamString, MaxLength: maxDescParam},
				{Name: "tags", Description: "Tags as a comma-separated list, such as runbook,orders. At most 10", Type: pluginsdk.ParamString, MaxLength: 600, Pattern: tagsParamPattern},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDeleteCreatedPage,
		},
		{
			// Here as the inverse of create_page. It acts only on a page create_page made, proven by the receipt it returned, which nothing without the API key can make.
			Name: toolDeleteCreatedPage, Version: 1, Title: "Delete a created page",
			Description: "Deletes a page create_page made, named by its ID and the receipt create_page returned, so it cannot delete anyone else's page. It refuses once anyone has changed the page's text, and a page made before the API key changed must be deleted in Wiki.js. Cannot be undone by the plugin.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				{Name: "page_id", Description: "The page's ID, as create_page returned it", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxPageID},
				{Name: "receipt", Description: "The receipt create_page returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

var (
	// ErrStale is returned when the page changed after the tool was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a path the runner's tools config leaves out, or a page discovery would leave out.
	ErrOutOfScope = errors.New("outside what the pipeline's tools may touch")
	// ErrNotOurs is returned for a page the tools did not create, or whose text changed since.
	ErrNotOurs = errors.New("not created by this plugin's tools, or changed since")
	// ErrNotReady is returned when the page is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
	// ErrBadInput is returned for parameters the tool cannot use.
	ErrBadInput = errors.New("invalid input")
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
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrBadInput):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	var ve pluginsdk.ValidationErrors
	if errors.As(err, &ve) {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch {
	case notFound(err):
		return status.Error(codes.NotFound, err.Error())
	case forbidden(err):
		return status.Error(codes.PermissionDenied, err.Error())
	case errorCode(err) == codeDuplicate:
		return status.Error(codes.FailedPrecondition, err.Error())
	case errorCode(err) == codeIllegalPath:
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return err
}

type engine struct {
	config *Config
	client *client
	// limits is nil when the pipeline takes in what only some may see.
	limits *limits
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if len(config.Tools.Paths) == 0 && len(config.Tools.WritePaths) == 0 {
		return nil, fmt.Errorf("%w: tools.paths and tools.write_paths are empty, so tools may touch no page", ErrOutOfScope)
	}
	// The run that asked is stamped on every call's user agent, so a change traces back to it.
	c := s.client(ctx, config, userAgentBase+" ("+oneLine(req.Origin)+")")
	if err := c.checkSignIn(ctx); err != nil {
		return nil, err
	}
	e := &engine{config: config, client: c}
	if !config.IncludeLimited {
		if e.limits, err = readLimits(ctx, c); err != nil {
			return nil, err
		}
	}
	return e, nil
}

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
	res, err := e.execute(ctx, req)
	return res, wireError(err)
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// writeFields are the fields a write reads, so an update can send back everything it does not change.
const writeFields = "id path locale title description contentType editor isPublished isPrivate createdAt updatedAt publishStartDate publishEndDate scriptCss scriptJs tags { tag } content"

// writePage is a page as a write reads it.
type writePage struct {
	page
	PublishStartDate string `json:"publishStartDate"`
	PublishEndDate   string `json:"publishEndDate"`
}

// byPath reads a page by locale and path with fields, or returns nil when there is none.
func (e *engine) byPath(ctx context.Context, locale, path, fields string) (*writePage, error) {
	var resp struct {
		Pages struct {
			Page *writePage `json:"singleByPath"`
		} `json:"pages"`
	}
	err := e.client.query(ctx, `query($path: String!, $locale: String!) { pages { singleByPath(path: $path, locale: $locale) { `+fields+` } } }`, map[string]any{"path": path, "locale": locale}, &resp)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s/%s: %w", locale, path, err)
	}
	return resp.Pages.Page, nil
}

// byID reads a page by ID with fields, or returns nil when there is none.
func (e *engine) byID(ctx context.Context, id int64, fields string) (*writePage, error) {
	var resp struct {
		Pages struct {
			Page *writePage `json:"single"`
		} `json:"pages"`
	}
	err := e.client.query(ctx, `query($id: Int!) { pages { single(id: $id) { `+fields+` } } }`, map[string]any{"id": id}, &resp)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading page %d: %w", id, err)
	}
	return resp.Pages.Page, nil
}

// visible checks a page is one discovery would catalogue: published and not private, unless the config opts in.
func (e *engine) visible(p *page) error {
	if !p.IsPublished && !e.config.IncludeUnpublished {
		return fmt.Errorf("%w: %s/%s is not published", ErrOutOfScope, p.Locale, p.Path)
	}
	if p.IsPrivate && !e.config.IncludePrivate {
		return fmt.Errorf("%w: %s/%s is private", ErrOutOfScope, p.Locale, p.Path)
	}
	return nil
}

// limited reports whether only some may see a page, which the tools then answer for as if it were not there.
func (e *engine) limited(p *page) bool { return e.limits.limited(p.Locale, p.Path, p.rawTags()) }

func (e *engine) readable(path string) bool { return underAny(path, e.config.Tools.Paths) }
func (e *engine) writable(path string) bool { return underAny(path, e.config.Tools.WritePaths) }

func pageTarget(locale, path string) string { return locale + "/" + path }

// state is what a write looked at, and the plan made from it.
type state struct {
	plan    *pluginsdk.ToolPlan
	page    *writePage
	content string
	title   string
	desc    string
	tags    []string
}

func cleanParamPath(req pluginsdk.ToolRequest) (string, string, error) {
	locale := strings.TrimSpace(req.StringParam("locale"))
	path := strings.Trim(strings.TrimSpace(req.StringParam("path")), "/")
	if !localePattern.MatchString(locale) || !pathPattern.MatchString(path) {
		return "", "", fmt.Errorf("%w: %q/%q is not a locale and page path", ErrBadInput, locale, path)
	}
	return locale, path, nil
}

// parseTags reads a comma-separated tag list, lowercased as Wiki.js stores tags, without repeats.
func parseTags(s string) ([]string, error) {
	out := []string{}
	for t := range strings.SplitSeq(s, ",") {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) > maxCreatedTags {
		return nil, fmt.Errorf("%w: at most %d tags", ErrBadInput, maxCreatedTags)
	}
	return out, nil
}

func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	switch req.Tool {
	case toolUpdatePage:
		locale, path, err := cleanParamPath(req)
		if err != nil {
			return nil, err
		}
		if !e.writable(path) {
			return nil, fmt.Errorf("%w: %s is not under the pipeline's tools.write_paths setting", ErrOutOfScope, pageTarget(locale, path))
		}
		p, err := e.byPath(ctx, locale, path, writeFields)
		if err != nil {
			return nil, err
		}
		if p == nil || e.limited(&p.page) {
			return nil, status.Error(codes.NotFound, "no page "+pageTarget(locale, path))
		}
		if err := e.visible(&p.page); err != nil {
			return nil, err
		}
		old := p.text()
		if len(old) > maxWriteText || len(p.Title) > maxTitle || len(p.Description) > maxDescParam {
			return nil, fmt.Errorf("%w: %s is too long for its undo to restore it, so it must be edited in Wiki.js", ErrNotReady, pageTarget(locale, path))
		}
		content := req.StringParam("content")
		if strings.TrimSpace(content) == "" {
			return nil, fmt.Errorf("%w: Wiki.js refuses a page with no text", ErrBadInput)
		}
		title := oneLine(req.StringParam("title"))
		if title == "" {
			title = p.Title
		}
		desc := oneLine(req.StringParam("description"))
		if desc == "" {
			desc = p.Description
		}
		if content == old && title == p.Title && desc == p.Description {
			return nil, fmt.Errorf("%w: %s already has this text, title and description", ErrNotReady, pageTarget(locale, path))
		}
		return &state{page: p, content: content, title: title, desc: desc, plan: &pluginsdk.ToolPlan{
			Target: pageTarget(locale, path), TargetKind: kindPage,
			Summary:      "Update the page " + capText(oneLine(p.Title), 80) + " at " + pageTarget(locale, path),
			Before:       mustJSON(map[string]any{"title": p.Title, "description": p.Description, "bytes": len(old), "updated_at": p.UpdatedAt}),
			After:        mustJSON(map[string]any{"title": title, "description": desc, "bytes": len(content)}),
			Diff:         diffLines(old, content),
			Precondition: fingerprint(req.Tool, p.ID, p.UpdatedAt, content, title, desc),
		}}, nil

	case toolCreatePage:
		locale, path, err := cleanParamPath(req)
		if err != nil {
			return nil, err
		}
		if !e.writable(path) {
			return nil, fmt.Errorf("%w: %s is not under the pipeline's tools.write_paths setting", ErrOutOfScope, pageTarget(locale, path))
		}
		title := oneLine(req.StringParam("title"))
		content := req.StringParam("content")
		if title == "" || strings.TrimSpace(content) == "" {
			return nil, fmt.Errorf("%w: a page needs a title and text", ErrBadInput)
		}
		tags, err := parseTags(req.StringParam("tags"))
		if err != nil {
			return nil, err
		}
		existing, err := e.byPath(ctx, locale, path, "id")
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return nil, fmt.Errorf("%w: a page already exists at %s", ErrNotReady, pageTarget(locale, path))
		}
		desc := oneLine(req.StringParam("description"))
		return &state{content: content, title: title, desc: desc, tags: tags, plan: &pluginsdk.ToolPlan{
			Target: pageTarget(locale, path), TargetKind: kindPage,
			Summary:      fmt.Sprintf("Create the page %q at %s", capText(title, 80), pageTarget(locale, path)),
			After:        mustJSON(map[string]any{"title": title, "description": desc, "tags": tags, "bytes": len(content)}),
			Diff:         diffLines("", content),
			Precondition: fingerprint(req.Tool, locale, path, "absent", title, desc, tags, content),
		}}, nil

	case toolDeleteCreatedPage:
		id, _ := req.IntParam("page_id")
		p, err := e.byID(ctx, id, writeFields)
		if err != nil {
			return nil, err
		}
		if p == nil || e.limited(&p.page) {
			return nil, status.Error(codes.NotFound, fmt.Sprintf("no page %d", id))
		}
		if !e.writable(p.Path) {
			return nil, fmt.Errorf("%w: %s is not under the pipeline's tools.write_paths setting", ErrOutOfScope, pageTarget(p.Locale, p.Path))
		}
		if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(e.receipt(p.ID, p.text()))) {
			return nil, fmt.Errorf("%w: the receipt does not match page %d as it is now", ErrNotOurs, id)
		}
		return &state{page: p, plan: &pluginsdk.ToolPlan{
			Target: pageTarget(p.Locale, p.Path), TargetKind: kindPage,
			Summary:      fmt.Sprintf("Delete the page %q at %s, which create_page made", capText(oneLine(p.Title), 80), pageTarget(p.Locale, p.Path)),
			Before:       mustJSON(map[string]any{"page_id": p.ID, "title": p.Title, "bytes": len(p.text())}),
			Diff:         diffLines(p.text(), ""),
			Precondition: fingerprint(req.Tool, p.ID, p.UpdatedAt),
			Warnings:     []string{"the plugin cannot bring a deleted page back"},
		}}, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

// receipt proves a page was created by these tools with this API key and still holds the text they wrote: an HMAC keyed by the key, over the wiki, the page and its text. Nothing without the key can make one, so delete_created_page cannot be pointed at someone else's page, and once anyone edits the text the receipt no longer matches. A changed key makes older receipts unusable, which only means such a page must be deleted in Wiki.js.
func (e *engine) receipt(id int64, content string) string {
	k := hmac.New(sha256.New, []byte(e.config.APIKey))
	k.Write([]byte("marmot-plugin-wikijs page receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	sum := sha256.Sum256([]byte(content))
	m.Write([]byte(e.config.host() + "\x00" + strconv.FormatInt(id, 10) + "\x00" + hex.EncodeToString(sum[:])))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

const pageResult = `responseResult { succeeded errorCode message } page { id updatedAt }`

type mutationPage struct {
	Result response `json:"responseResult"`
	Page   *struct {
		ID        int64  `json:"id"`
		UpdatedAt string `json:"updatedAt"`
	} `json:"page"`
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolSearchPages:
		return e.search(ctx, req)
	case toolReadPage:
		return e.read(ctx, req)
	}
	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if st.plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	switch req.Tool {
	case toolUpdatePage:
		return e.update(ctx, st)
	case toolCreatePage:
		return e.create(ctx, req, st)
	case toolDeleteCreatedPage:
		return e.delete(ctx, st)
	}
	return nil, status.Error(codes.InvalidArgument, "unknown tool "+req.Tool)
}

func (e *engine) update(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	p := st.page
	// Wiki.js's update writes every field it is sent and blanks some it is not, so everything the tool does not change is sent back as it was read.
	vars := map[string]any{
		"id": p.ID, "content": st.content, "title": st.title, "description": st.desc,
		"isPublished": p.IsPublished, "isPrivate": p.IsPrivate, "locale": p.Locale, "path": p.Path, "tags": p.tagNames(),
		"publishStartDate": dateOrNil(p.PublishStartDate), "publishEndDate": dateOrNil(p.PublishEndDate), "scriptCss": p.ScriptCSS, "scriptJs": p.ScriptJS,
	}
	var resp struct {
		Pages struct {
			Update mutationPage `json:"update"`
		} `json:"pages"`
	}
	if err := e.client.mutate(ctx, `mutation($id: Int!, $content: String!, $title: String!, $description: String!, $isPublished: Boolean!, $isPrivate: Boolean!, $locale: String!, $path: String!, $tags: [String]!, $publishStartDate: Date, $publishEndDate: Date, $scriptCss: String, $scriptJs: String) {
  pages { update(id: $id, content: $content, title: $title, description: $description, isPublished: $isPublished, isPrivate: $isPrivate, locale: $locale, path: $path, tags: $tags, publishStartDate: $publishStartDate, publishEndDate: $publishEndDate, scriptCss: $scriptCss, scriptJs: $scriptJs) { `+pageResult+` } } }`, vars, &resp); err != nil {
		return nil, fmt.Errorf("updating %s: %w", st.plan.Target, err)
	}
	if err := resp.Pages.Update.Result.err(); err != nil {
		return nil, fmt.Errorf("updating %s: %w", st.plan.Target, err)
	}
	return &pluginsdk.ToolResult{
		Target: st.plan.Target, TargetKind: kindPage,
		Summary: "Updated the page at " + st.plan.Target,
		Before:  st.plan.Before,
		After:   mustJSON(map[string]any{"title": st.title, "description": st.desc, "bytes": len(st.content), "url": e.config.pageURL(p.Locale, p.Path)}),
		Undo: &pluginsdk.ToolRequest{Tool: toolUpdatePage, Params: map[string]any{
			"locale": p.Locale, "path": p.Path, "content": p.text(), "title": p.Title, "description": p.Description,
		}},
	}, nil
}

// dateOrNil sends an unset publishing date as null, which Wiki.js stores as no date.
func dateOrNil(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func (e *engine) create(ctx context.Context, req pluginsdk.ToolRequest, st *state) (*pluginsdk.ToolResult, error) {
	locale, path, _ := cleanParamPath(req) // checked by plan
	vars := map[string]any{"content": st.content, "description": st.desc, "locale": locale, "path": path, "tags": st.tags, "title": st.title}
	var resp struct {
		Pages struct {
			Create mutationPage `json:"create"`
		} `json:"pages"`
	}
	if err := e.client.mutate(ctx, `mutation($content: String!, $description: String!, $locale: String!, $path: String!, $tags: [String]!, $title: String!) {
  pages { create(content: $content, description: $description, editor: "markdown", isPublished: true, isPrivate: false, locale: $locale, path: $path, tags: $tags, title: $title) { `+pageResult+` } } }`, vars, &resp); err != nil {
		return nil, fmt.Errorf("creating %s: %w", st.plan.Target, err)
	}
	made := resp.Pages.Create
	if err := made.Result.err(); err != nil {
		return nil, fmt.Errorf("creating %s: %w", st.plan.Target, err)
	}
	if made.Page == nil || made.Page.ID == 0 {
		return nil, fmt.Errorf("creating %s: Wiki.js did not say which page it made", st.plan.Target)
	}
	// The receipt is over the text as Wiki.js stored it, read back, so its own normalising cannot make the undo refuse.
	stored, err := e.byID(ctx, made.Page.ID, "id content")
	if err != nil || stored == nil {
		return nil, fmt.Errorf("created page %d at %s but could not read it back for its receipt: %w", made.Page.ID, st.plan.Target, err)
	}
	return &pluginsdk.ToolResult{
		Target: st.plan.Target, TargetKind: kindPage,
		Summary: "Created the page at " + st.plan.Target,
		After:   mustJSON(map[string]any{"page_id": made.Page.ID, "url": e.config.pageURL(locale, path)}),
		Undo: &pluginsdk.ToolRequest{Tool: toolDeleteCreatedPage, Params: map[string]any{
			"page_id": made.Page.ID, "receipt": e.receipt(made.Page.ID, stored.text()),
		}},
	}, nil
}

func (e *engine) delete(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	var resp struct {
		Pages struct {
			Delete struct {
				Result response `json:"responseResult"`
			} `json:"delete"`
		} `json:"pages"`
	}
	if err := e.client.mutate(ctx, `mutation($id: Int!) { pages { delete(id: $id) { responseResult { succeeded errorCode message } } } }`, map[string]any{"id": st.page.ID}, &resp); err != nil {
		return nil, fmt.Errorf("deleting %s: %w", st.plan.Target, err)
	}
	if err := resp.Pages.Delete.Result.err(); err != nil {
		return nil, fmt.Errorf("deleting %s: %w", st.plan.Target, err)
	}
	return &pluginsdk.ToolResult{
		Target: st.plan.Target, TargetKind: kindPage,
		Summary: "Deleted the page at " + st.plan.Target,
		Before:  st.plan.Before,
	}, nil
}

func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	locale, path, err := cleanParamPath(req)
	if err != nil {
		return nil, err
	}
	if !e.readable(path) {
		return nil, fmt.Errorf("%w: %s is not under the pipeline's tools.paths setting", ErrOutOfScope, pageTarget(locale, path))
	}
	p, err := e.byPath(ctx, locale, path, pageFields(false, true))
	if err != nil {
		return nil, err
	}
	if p == nil || e.limited(&p.page) {
		return nil, status.Error(codes.NotFound, "no page "+pageTarget(locale, path))
	}
	if err := e.visible(&p.page); err != nil {
		return nil, err
	}
	text := stripControl(p.text())
	return &pluginsdk.ToolResult{
		Target: pageTarget(locale, path), TargetKind: kindPage,
		Summary: "Text of " + capText(oneLine(p.Title), 80),
		Output: mustJSON(map[string]any{
			"page_id": p.ID, "locale": p.Locale, "path": p.Path, "title": oneLine(p.Title), "description": oneLine(p.Description),
			"tags": p.tagNames(), "content_type": p.ContentType, "updated_at": p.UpdatedAt, "url": e.config.pageURL(p.Locale, p.Path),
			"content": capText(text, maxReadText), "truncated": len(text) > maxReadText,
		}),
		Untrusted: true,
	}, nil
}

type searchHit struct {
	PageID      int64  `json:"page_id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Locale      string `json:"locale"`
	Path        string `json:"path"`
	URL         string `json:"url"`
}

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if len(e.config.Tools.Paths) == 0 {
		return nil, fmt.Errorf("%w: tools.paths is empty, so no page may be searched", ErrOutOfScope)
	}
	query := oneLine(req.StringParam("query"))
	if query == "" {
		return nil, fmt.Errorf("%w: the query is empty", ErrBadInput)
	}
	vars := map[string]any{"query": query}
	q := `query($query: String!) { pages { search(query: $query) { results { id title description path locale } } } }`
	if l := strings.TrimSpace(req.StringParam("locale")); l != "" {
		vars["locale"] = l
		q = `query($query: String!, $locale: String) { pages { search(query: $query, locale: $locale) { results { id title description path locale } } } }`
	}
	var resp struct {
		Pages struct {
			Search struct {
				Results []struct {
					ID          string `json:"id"`
					Title       string `json:"title"`
					Description string `json:"description"`
					Path        string `json:"path"`
					Locale      string `json:"locale"`
				} `json:"results"`
			} `json:"search"`
		} `json:"pages"`
	}
	if err := e.client.query(ctx, q, vars, &resp); err != nil {
		return nil, fmt.Errorf("searching: %w", err)
	}
	var ids []int64
	for _, r := range resp.Pages.Search.Results {
		id, err := strconv.ParseInt(r.ID, 10, 64)
		if err == nil && e.readable(r.Path) && len(ids) < maxSearchHits*2 {
			ids = append(ids, id)
		}
	}
	// Each hit is read again, so a private, limited or unpublished page, or one that moved out of the allowed paths, is left out.
	pages, err := readPages(ctx, e.client, ids, "id path locale title description isPublished isPrivate tags { tag }")
	if err != nil {
		return nil, err
	}
	hits := []searchHit{}
	for i := range pages {
		p := &pages[i]
		if len(hits) == maxSearchHits || e.visible(p) != nil || e.limited(p) || !e.readable(p.Path) {
			continue
		}
		hits = append(hits, searchHit{PageID: p.ID, Title: oneLine(p.Title), Description: capText(oneLine(p.Description), maxSnippet), Locale: p.Locale, Path: p.Path, URL: e.config.pageURL(p.Locale, p.Path)})
	}
	return &pluginsdk.ToolResult{
		Target: "search", TargetKind: kindPage,
		Summary:   fmt.Sprintf("Found %d pages", len(hits)),
		Output:    mustJSON(map[string]any{"pages": hits}),
		Untrusted: true,
	}, nil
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
