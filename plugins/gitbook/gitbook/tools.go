package gitbook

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
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools search and read pages in the spaces tools.spaces lists, and propose a page's new text as a change request in the spaces tools.propose_spaces lists, which a person reviews and merges in GitBook. A change request can be closed and reopened again. Nothing merges, publishes, deletes or touches permissions, and no tool reads a change request's content or comments.

// Target kinds, for policy to scope tools by what they touch.
const (
	kindPage          pluginsdk.TargetKind = "gitbook/page"
	kindSpace         pluginsdk.TargetKind = "gitbook/space"
	kindChangeRequest pluginsdk.TargetKind = "gitbook/changerequest"
)

// Tool names.
const (
	toolSearchPages         = "search_pages"
	toolReadPage            = "read_page"
	toolProposePageChange   = "propose_page_change"
	toolCloseChangeRequest  = "close_change_request"
	toolReopenChangeRequest = "reopen_change_request"
)

const (
	// maxReadText caps the text a read returns, well inside the SDK's cap on a read's output once encoded.
	maxReadText = 64 << 10
	// maxWriteText is the most Markdown a proposal takes.
	maxWriteText = 64 << 10
	maxSnippet   = 500
	defaultHits  = 10
	maxHits      = 25
)

var (
	spaceParam         = pluginsdk.ToolParam{Name: "space_id", Description: "ID of the GitBook space", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars}
	pageParam          = pluginsdk.ToolParam{Name: "page_id", Description: "ID of the page in the space", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars}
	changeRequestParam = pluginsdk.ToolParam{Name: "change_request_id", Description: "ID of the change request", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSearchPages, Version: 1, Title: "Search pages",
			Description: "Searches the pages of a space that tools may read with GitBook's own search, and returns each match's title, path, link and the text of the matching section.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{spaceParam,
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 512},
				{Name: "limit", Description: "How many matches to return, from 1 to 25. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHits},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolReadPage, Version: 1, Title: "Read a page",
			Description:   "Returns a page's title, path, link and text as Markdown, cut at 64 KiB, from a space that tools may read.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{spaceParam, pageParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolProposePageChange, Version: 1, Title: "Propose a page change",
			Description: "Opens a change request that replaces a page's text with new Markdown, in a space where tools may propose changes, only if the page has not changed since the plan. The space's content stays as it is until someone merges the change request in GitBook. Undone by closing the change request.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{spaceParam, pageParam,
				{Name: "subject", Description: "Subject of the change request", Type: pluginsdk.ParamString, Required: true, MaxLength: 100},
				{Name: "markdown", Description: "The page's whole new text, in Markdown, without front matter", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteText, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolCloseChangeRequest,
		},
		{
			Name: toolCloseChangeRequest, Version: 1, Title: "Close a change request",
			Description:   "Archives an open or draft change request in a space where tools may propose changes, only if it has not changed since the plan. Undone by reopening it.",
			Targets:       []pluginsdk.TargetKind{kindChangeRequest},
			Params:        []pluginsdk.ToolParam{spaceParam, changeRequestParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolReopenChangeRequest,
		},
		{
			Name: toolReopenChangeRequest, Version: 1, Title: "Reopen a change request",
			Description: "Brings an archived change request in a space where tools may propose changes back as open or draft. Undone by closing it again.",
			Targets:     []pluginsdk.TargetKind{kindChangeRequest},
			Params: []pluginsdk.ToolParam{spaceParam, changeRequestParam,
				{Name: "status", Description: "Status to reopen it with: open or draft. Defaults to open", Type: pluginsdk.ParamEnum, Enum: []string{"open", "draft"}},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolCloseChangeRequest,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a space the tools config does not list.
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
	origin string
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The run that asked is stamped on every call's user agent, so a change traces back to it.
	c, err := s.client(ctx, config, "marmot-plugin-gitbook ("+req.Origin+")")
	if err != nil {
		return nil, err
	}
	return &engine{config: config, client: c, origin: req.Origin}, nil
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (e *engine) canRead(spaceID string) error {
	if slices.Contains(e.config.Tools.Spaces, spaceID) {
		return nil
	}
	return fmt.Errorf("%w: space %s is not in tools.spaces", ErrOutOfScope, spaceID)
}

func (e *engine) canPropose(spaceID string) error {
	if slices.Contains(e.config.Tools.ProposeSpaces, spaceID) {
		return nil
	}
	return fmt.Errorf("%w: space %s is not in tools.propose_spaces", ErrOutOfScope, spaceID)
}

// toolSpace is what the tools read of a space.
type toolSpace struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Revision string `json:"revision"`
	EditMode string `json:"editMode"`
}

// changeRequest is what the tools read of a change request: never its subject, description, author or content.
type changeRequest struct {
	ID        string `json:"id"`
	Number    int    `json:"number"`
	Status    string `json:"status"`
	Space     string `json:"space"`
	UpdatedAt string `json:"updatedAt"`
	URLs      struct {
		App string `json:"app"`
	} `json:"urls"`
}

func (e *engine) space(ctx context.Context, id string) (*toolSpace, error) {
	var s toolSpace
	if err := e.client.get(ctx, "/spaces/"+pathID(id), nil, &s); err != nil {
		return nil, fmt.Errorf("reading space %s: %w", id, err)
	}
	return &s, nil
}

func (e *engine) page(ctx context.Context, spaceID, pageID string) (*revisionPage, error) {
	var p revisionPage
	if err := e.client.get(ctx, "/spaces/"+pathID(spaceID)+"/content/page/"+pathID(pageID), url.Values{"format": {"document"}}, &p); err != nil {
		return nil, fmt.Errorf("reading page %s: %w", pageID, err)
	}
	if p.Type != "" && p.Type != "document" {
		return nil, fmt.Errorf("page %s is a %s page, which holds no text: %w", oneLine(p.Title), p.Type, ErrNotReady)
	}
	return &p, nil
}

func (e *engine) changeRequest(ctx context.Context, spaceID, id string) (*changeRequest, error) {
	var cr changeRequest
	if err := e.client.get(ctx, "/spaces/"+pathID(spaceID)+"/change-requests/"+pathID(id), nil, &cr); err != nil {
		return nil, fmt.Errorf("reading change request %s: %w", id, err)
	}
	if cr.Space != "" && cr.Space != spaceID {
		return nil, status.Error(codes.NotFound, "space "+spaceID+" has no change request "+id)
	}
	return &cr, nil
}

// pageText renders a page as Markdown. Links to other pages keep their text only, since a tool reads one page at a time.
func pageText(p *revisionPage) string {
	text, _ := markdown(p.Document, nil)
	return stripControl(text)
}

// state is what a write looked at, and the plan made from it.
type state struct {
	plan  *pluginsdk.ToolPlan
	space *toolSpace
	page  *revisionPage
	cr    *changeRequest
}

func crTarget(spaceID, id string) string { return "space/" + spaceID + "/change-request/" + id }

func pageTarget(spaceID, id string) string { return "space/" + spaceID + "/page/" + id }

func crName(cr *changeRequest) string {
	if cr.Number > 0 {
		return "change request #" + strconv.Itoa(cr.Number)
	}
	return "change request " + cr.ID
}

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	spaceID := req.StringParam("space_id")
	switch req.Tool {
	case toolProposePageChange:
		if err := e.canPropose(spaceID); err != nil {
			return nil, err
		}
		subject := oneLine(req.StringParam("subject"))
		text := req.StringParam("markdown")
		if subject == "" {
			return nil, status.Error(codes.InvalidArgument, "subject is empty")
		}
		if strings.TrimSpace(text) == "" {
			return nil, status.Error(codes.InvalidArgument, "markdown is empty")
		}
		// GitBook reads front matter in Markdown as page settings, such as its tags, so a proposal carries text only.
		if strings.HasPrefix(strings.TrimLeft(text, " \n\t"), "---") {
			return nil, status.Error(codes.InvalidArgument, "markdown starts with front matter or a rule; a proposal changes the page's text only")
		}
		sp, err := e.space(ctx, spaceID)
		if err != nil {
			return nil, err
		}
		if sp.EditMode == "locked" {
			return nil, fmt.Errorf("space %s is locked for editing: %w", oneLine(sp.Title), ErrNotReady)
		}
		p, err := e.page(ctx, spaceID, req.StringParam("page_id"))
		if err != nil {
			return nil, err
		}
		current := pageText(p)
		if strings.TrimSpace(current) == strings.TrimSpace(text) {
			return nil, fmt.Errorf("%s already has this text: %w", pageTitle(p.Title), ErrNotReady)
		}
		return &state{space: sp, page: p, plan: &pluginsdk.ToolPlan{
			Target: pageTarget(sp.ID, p.ID), TargetKind: kindPage,
			Summary:      "Open a change request in " + oneLine(sp.Title) + " that replaces the text of " + pageTitle(p.Title),
			Before:       mustJSON(map[string]any{"revision": sp.Revision, "bytes": len(current)}),
			After:        mustJSON(map[string]any{"subject": subject, "bytes": len(text)}),
			Diff:         diffLines(current, text),
			Precondition: fingerprint(req.Tool, sp.ID, sp.Revision, p.ID, p.UpdatedAt, subject, text),
			Warnings:     []string{"People who review the space's change requests can see it at once; the space's content changes only when someone merges it."},
		}}, nil

	case toolCloseChangeRequest, toolReopenChangeRequest:
		if err := e.canPropose(spaceID); err != nil {
			return nil, err
		}
		cr, err := e.changeRequest(ctx, spaceID, req.StringParam("change_request_id"))
		if err != nil {
			return nil, err
		}
		plan := &pluginsdk.ToolPlan{Target: crTarget(spaceID, cr.ID), TargetKind: kindChangeRequest, Before: mustJSON(map[string]any{"status": cr.Status})}
		if req.Tool == toolCloseChangeRequest {
			if cr.Status != "open" && cr.Status != "draft" {
				return nil, fmt.Errorf("%s is %s, not open or draft: %w", crName(cr), cr.Status, ErrNotReady)
			}
			plan.Summary = "Close " + crName(cr)
			plan.After = mustJSON(map[string]any{"status": "archived"})
			plan.Precondition = fingerprint(req.Tool, cr.ID, cr.Status, cr.UpdatedAt)
		} else {
			if cr.Status != "archived" {
				return nil, fmt.Errorf("%s is %s, not archived: %w", crName(cr), cr.Status, ErrNotReady)
			}
			to := reopenStatus(req)
			plan.Summary = "Reopen " + crName(cr) + " as " + to
			plan.After = mustJSON(map[string]any{"status": to})
			plan.Precondition = fingerprint(req.Tool, cr.ID, cr.Status, cr.UpdatedAt, to)
		}
		return &state{cr: cr, plan: plan}, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func reopenStatus(req pluginsdk.ToolRequest) string {
	if s := req.StringParam("status"); s == "draft" {
		return s
	}
	return "open"
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolReadPage:
		return e.readPage(ctx, req)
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
	spaceID := req.StringParam("space_id")
	result := &pluginsdk.ToolResult{Target: st.plan.Target, TargetKind: st.plan.TargetKind, Before: st.plan.Before, After: st.plan.After}
	switch req.Tool {
	case toolProposePageChange:
		cr, err := e.propose(ctx, st, oneLine(req.StringParam("subject")), req.StringParam("markdown"))
		if err != nil {
			return nil, err
		}
		result.Target = crTarget(spaceID, cr.ID)
		result.TargetKind = kindChangeRequest
		result.Summary = "Opened " + crName(cr) + " to change " + pageTitle(st.page.Title)
		result.After = mustJSON(map[string]any{"change_request_id": cr.ID, "number": cr.Number, "url": cleanURL(cr.URLs.App)})
		result.Undo = &pluginsdk.ToolRequest{Tool: toolCloseChangeRequest, Params: map[string]any{"space_id": spaceID, "change_request_id": cr.ID}}
	case toolCloseChangeRequest:
		if err := e.setStatus(ctx, spaceID, st.cr.ID, "archived"); err != nil {
			return nil, err
		}
		result.Summary = "Closed " + crName(st.cr)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolReopenChangeRequest, Params: map[string]any{"space_id": spaceID, "change_request_id": st.cr.ID, "status": st.cr.Status}}
	case toolReopenChangeRequest:
		to := reopenStatus(req)
		if err := e.setStatus(ctx, spaceID, st.cr.ID, to); err != nil {
			return nil, err
		}
		result.Summary = "Reopened " + crName(st.cr) + " as " + to
		result.Undo = &pluginsdk.ToolRequest{Tool: toolCloseChangeRequest, Params: map[string]any{"space_id": spaceID, "change_request_id": st.cr.ID}}
	}
	return result, nil
}

// askedBy words the origin: a task run in full, any other caller by its kind and id.
func askedBy(origin string) string {
	if strings.HasPrefix(origin, pluginsdk.TaskRunOrigin) {
		return "Marmot task run " + origin
	}
	return "Marmot " + origin
}

// propose opens a change request and puts the page's new text in it. If the text cannot be put in, the empty change request is closed again.
func (e *engine) propose(ctx context.Context, st *state, subject, text string) (*changeRequest, error) {
	base := "/spaces/" + pathID(st.space.ID) + "/change-requests"
	var cr changeRequest
	if err := e.client.write(ctx, http.MethodPost, base, map[string]any{"subject": subject, "description": paragraphDocument("Proposed by " + askedBy(e.origin))}, &cr); err != nil {
		return nil, fmt.Errorf("opening the change request: %w", err)
	}
	if !idPattern.MatchString(cr.ID) {
		return nil, fmt.Errorf("opening the change request: GitBook answered without a valid ID")
	}
	change := map[string]any{"operation": "update_page", "page": st.page.ID, "document": map[string]any{"markdown": text}}
	if err := e.client.write(ctx, http.MethodPost, base+"/"+pathID(cr.ID)+"/content", map[string]any{"changes": []any{change}}, nil); err != nil {
		if cerr := e.setStatus(ctx, st.space.ID, cr.ID, "archived"); cerr != nil {
			log.Warn().Err(cerr).Str("change_request", cr.ID).Msg("Could not close the change request a failed proposal left")
		}
		return nil, fmt.Errorf("putting the new text in the change request: %w", err)
	}
	return &cr, nil
}

func (e *engine) setStatus(ctx context.Context, spaceID, id, to string) error {
	if err := e.client.write(ctx, http.MethodPatch, "/spaces/"+pathID(spaceID)+"/change-requests/"+pathID(id), map[string]any{"status": to}, nil); err != nil {
		if statusOf(err) == http.StatusConflict || statusOf(err) == http.StatusPreconditionFailed {
			return ErrStale
		}
		return fmt.Errorf("setting the change request to %s: %w", to, err)
	}
	return nil
}

// paragraphDocument is a GitBook JSON document holding one paragraph of plain text.
func paragraphDocument(text string) map[string]any {
	return map[string]any{
		"object": "document", "data": map[string]any{},
		"nodes": []any{map[string]any{
			"object": "block", "type": "paragraph",
			"nodes": []any{map[string]any{"object": "text", "leaves": []any{map[string]any{"object": "leaf", "text": oneLine(text), "marks": []any{}}}}},
		}},
	}
}

func (e *engine) readPage(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spaceID := req.StringParam("space_id")
	if err := e.canRead(spaceID); err != nil {
		return nil, err
	}
	p, err := e.page(ctx, spaceID, req.StringParam("page_id"))
	if err != nil {
		return nil, err
	}
	text := pageText(p)
	return &pluginsdk.ToolResult{
		Target: pageTarget(spaceID, p.ID), TargetKind: kindPage,
		Summary: "Text of " + pageTitle(p.Title),
		Output: mustJSON(map[string]any{
			"space_id": spaceID, "page_id": p.ID, "title": pageTitle(p.Title), "path": p.Path, "url": cleanURL(p.URLs.App),
			"description": capText(oneLine(p.Description), maxSnippet), "updated_at": p.UpdatedAt,
			"text": capText(text, maxReadText), "truncated": len(text) > maxReadText,
		}),
		Untrusted: true,
	}, nil
}

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spaceID := req.StringParam("space_id")
	if err := e.canRead(spaceID); err != nil {
		return nil, err
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultHits
	}
	var out struct {
		Items []struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Path        string `json:"path"`
			URLs        struct {
				App string `json:"app"`
			} `json:"urls"`
			Sections []struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"sections"`
		} `json:"items"`
	}
	q := url.Values{"query": {req.StringParam("query")}, "limit": {strconv.FormatInt(limit, 10)}}
	if err := e.client.get(ctx, "/spaces/"+pathID(spaceID)+"/search", q, &out); err != nil {
		return nil, fmt.Errorf("searching: %w", err)
	}
	type match struct {
		PageID      string `json:"page_id"`
		Title       string `json:"title"`
		Path        string `json:"path,omitempty"`
		URL         string `json:"url,omitempty"`
		Description string `json:"description,omitempty"`
		Section     string `json:"section,omitempty"`
		Snippet     string `json:"snippet,omitempty"`
	}
	matches := []match{}
	for _, h := range out.Items {
		if int64(len(matches)) >= limit {
			break
		}
		m := match{PageID: h.ID, Title: pageTitle(h.Title), Path: h.Path, URL: cleanURL(h.URLs.App), Description: capText(oneLine(h.Description), maxSnippet)}
		if len(h.Sections) > 0 {
			m.Section = capText(oneLine(h.Sections[0].Title), maxSnippet)
			m.Snippet = capText(oneLine(h.Sections[0].Body), maxSnippet)
		}
		matches = append(matches, m)
	}
	return &pluginsdk.ToolResult{
		Target: "space/" + spaceID, TargetKind: kindPage,
		Summary:   fmt.Sprintf("%d matching pages", len(matches)),
		Output:    mustJSON(map[string]any{"matches": matches}),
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

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady), errors.Is(err, errConnectionNotExchanged):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	var ve pluginsdk.ValidationErrors
	if errors.As(err, &ve) {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusBadRequest, http.StatusPreconditionFailed:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
