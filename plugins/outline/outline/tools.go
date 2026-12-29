package outline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools read and search documents, and create, change, delete and comment on documents in the collections tools.collections lists. Nothing touches collections, groups, permissions, shares or anything outside those collections.

// Target kinds, for policy to scope tools by what they touch.
const (
	kindDocument   pluginsdk.TargetKind = "outline/document"
	kindCollection pluginsdk.TargetKind = "outline/collection"
)

// Tool names.
const (
	toolReadDocument    = "read_document"
	toolSearchDocuments = "search_documents"
	toolCreateDocument  = "create_document"
	toolUpdateDocument  = "update_document"
	toolDeleteDocument  = "delete_document"
	toolRestoreDocument = "restore_document"
	toolRestoreRevision = "restore_revision"
	toolAddComment      = "add_comment"
)

const (
	uuidChars = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	// maxReadText caps the text a read returns, well inside the SDK's cap on a read's output once encoded.
	maxReadText = 64 << 10
	// maxWriteText is the most text a write takes: what a tool parameter can carry.
	maxWriteText = 64 << 10
	// maxCommentText leaves room in Outline's 10,000 character limit for the line naming the run.
	maxCommentText = 4000
	maxContext     = 500
	defaultHits    = 10
	maxHits        = 25
)

var (
	documentParam   = pluginsdk.ToolParam{Name: "document_id", Description: "ID of the document: its UUID, or the short ID at the end of its URL", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars + `|[A-Za-z0-9]{10}`}
	collectionParam = pluginsdk.ToolParam{Name: "collection_id", Description: "ID of the collection", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
	textParam       = pluginsdk.ToolParam{Name: "text", Description: "The whole document body, in Markdown", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteText, Multiline: true}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolReadDocument, Version: 1, Title: "Read a document",
			Description:   "Returns a document's title, collection, link and Markdown text, cut at 64 KiB.",
			Targets:       []pluginsdk.TargetKind{kindDocument},
			Params:        []pluginsdk.ToolParam{documentParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolSearchDocuments, Version: 1, Title: "Search documents",
			Description: "Searches the published documents the key can read with Outline's own search, and returns each match's title, link and a snippet of the text around the match. Something may be missing: documents in private collections, or in ones the key may not look up, are left out without a word.",
			Targets:     []pluginsdk.TargetKind{kindDocument},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 1000},
				{Name: "collection_id", Description: "Only search this collection", Type: pluginsdk.ParamString, MaxLength: 36, Pattern: uuidChars},
				{Name: "limit", Description: "How many matches to return, from 1 to 25. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHits},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolCreateDocument, Version: 1, Title: "Create a document",
			Description: "Creates and publishes a document in a collection that tools may write to, at the top of the collection or nested under a document in it. Undone by deleting it.",
			Targets:     []pluginsdk.TargetKind{kindCollection},
			Params: []pluginsdk.ToolParam{collectionParam,
				{Name: "title", Description: "The document's title", Type: pluginsdk.ParamString, Required: true, MaxLength: 100},
				textParam,
				{Name: "parent_document_id", Description: "UUID of a document in the same collection to nest the new one under", Type: pluginsdk.ParamString, MaxLength: 36, Pattern: uuidChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDeleteDocument,
		},
		{
			Name: toolUpdateDocument, Version: 1, Title: "Replace a document's text",
			Description:   "Replaces the text of a document in a collection that tools may write to, only if it has not changed since the plan. Needs the current text saved as a revision, which Outline does about five minutes after a change. Undone by restoring that revision.",
			Targets:       []pluginsdk.TargetKind{kindDocument},
			Params:        []pluginsdk.ToolParam{documentParam, textParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRestoreRevision,
		},
		{
			Name: toolDeleteDocument, Version: 1, Title: "Delete a document",
			Description:   "Moves a document with no nested documents, in a collection that tools may write to, to Outline's trash, only if it has not changed since the plan. Outline empties its trash after 30 days. Undone by restoring it from the trash.",
			Targets:       []pluginsdk.TargetKind{kindDocument},
			Params:        []pluginsdk.ToolParam{documentParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRestoreDocument,
		},
		{
			Name: toolRestoreDocument, Version: 1, Title: "Restore a deleted document",
			Description:   "Brings a document back from Outline's trash into its collection, when that collection is one tools may write to. Undone by deleting it again.",
			Targets:       []pluginsdk.TargetKind{kindDocument},
			Params:        []pluginsdk.ToolParam{documentParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDeleteDocument,
		},
		{
			Name: toolRestoreRevision, Version: 1, Title: "Restore a document revision",
			Description: "Makes an earlier revision of a document, in a collection that tools may write to, its current text again, only if the document has not changed since the plan. Undone by restoring the revision holding the text it replaced; text changed in the last few minutes has none yet, and the plan says so.",
			Targets:     []pluginsdk.TargetKind{kindDocument},
			Params: []pluginsdk.ToolParam{documentParam,
				{Name: "revision_id", Description: "UUID of the revision to restore", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRestoreRevision,
		},
		{
			Name: toolAddComment, Version: 1, Title: "Comment on a document",
			Description: "Adds a plain text comment to a document in a collection that tools may write to, with a line naming the task run that sent it. Mentions and links are shown as typed and ping nobody. People subscribed to the document are notified at once, so it cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindDocument},
			Params: []pluginsdk.ToolParam{documentParam,
				{Name: "text", Description: "The comment as plain text", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentText, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a collection the tools config does not list.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotFound is returned for a document or collection the key cannot see and, in the same words, for one that discovery leaves out because only some people may see it.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Outline, the connection may lack a permission: it needs an API key with the read scope whose owner may see the collection. Marmot also leaves out what only some people may see")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(rawConfig, req)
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
	e, err := s.engine(rawConfig, req)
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

func (s *Source) engine(rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The run that asked is stamped on every call's user agent, so a change traces back to it.
	c, err := s.client(config, "marmot-plugin-outline ("+req.Origin+")")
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

// state is what a write looked at, and the plan made from it.
type state struct {
	plan *pluginsdk.ToolPlan
	doc  *document
	// revision is the saved revision holding the document's current text, where an undo goes back to.
	revision string
}

type revision struct {
	ID         string `json:"id"`
	DocumentID string `json:"documentId"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	CreatedAt  string `json:"createdAt"`
}

func (e *engine) inScope(collectionID string) error {
	if named(e.config.Tools.Collections, collectionID) {
		return nil
	}
	return fmt.Errorf("%w: collection %s is not in tools.collections", ErrOutOfScope, collectionID)
}

// absent reports whether Outline has nothing by an ID that the key can see.
func absent(err error) bool {
	s := statusOf(err)
	return s == http.StatusNotFound || s == http.StatusForbidden
}

// mayRead reports whether a tool may read what a collection holds. Only a collection no setting names is asked for.
func (e *engine) mayRead(ctx context.Context, id string) (bool, error) {
	if named(e.config.Collections, id) || named(e.config.Tools.Collections, id) {
		return true, nil
	}
	if id == "" {
		return false, nil
	}
	var c collection
	if err := e.client.call(ctx, "collections.info", map[string]any{"id": id}, &c); err != nil {
		if absent(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading who may see it: %w", err)
	}
	return e.config.mayRead(&c), nil
}

// draft says whether a document was never published, which Outline lists only to its author.
func (d *document) draft() bool { return d.PublishedAt == nil || *d.PublishedAt == "" }

// document reads a document. A draft and one in a private collection that no setting names are answered for as if they weren't there.
func (e *engine) document(ctx context.Context, id string) (*document, error) {
	var d document
	if err := e.client.call(ctx, "documents.info", map[string]any{"id": id}, &d); err != nil {
		if absent(err) {
			return nil, fmt.Errorf("document %s: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("reading document %s: %w", id, err)
	}
	ok, err := e.mayRead(ctx, d.CollectionID)
	if err != nil {
		return nil, fmt.Errorf("document %s: %w", id, err)
	}
	if !ok || d.draft() {
		return nil, fmt.Errorf("document %s: %w", id, ErrNotFound)
	}
	return &d, nil
}

// writable reads a published document and checks tools may change it.
func (e *engine) writable(ctx context.Context, id string) (*document, error) {
	d, err := e.document(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := e.inScope(d.CollectionID); err != nil {
		return nil, err
	}
	if !d.published() {
		return nil, fmt.Errorf("document %s is archived or deleted: %w", oneLine(d.Title), ErrNotReady)
	}
	return d, nil
}

// savedRevision returns the latest revision of a document when it holds the document's current title and text, so restoring it undoes a change made now, or "" when the current text is not saved yet. Outline saves a revision about five minutes after a change, so a document changed moments ago has none yet.
func (e *engine) savedRevision(ctx context.Context, d *document) (string, error) {
	var revs []revision
	if err := e.client.call(ctx, "revisions.list", map[string]any{"documentId": d.ID, "sort": "createdAt", "direction": "DESC", "limit": 1}, &revs); err != nil {
		return "", fmt.Errorf("listing the revisions of %s: %w", oneLine(d.Title), err)
	}
	if len(revs) == 0 {
		return "", nil
	}
	var latest revision
	if err := e.client.call(ctx, "revisions.info", map[string]any{"id": revs[0].ID}, &latest); err != nil {
		return "", fmt.Errorf("reading the latest revision of %s: %w", oneLine(d.Title), err)
	}
	if latest.Title != d.Title || revisionBody(latest.Text, latest.Title) != strings.TrimSpace(d.Text) {
		return "", nil
	}
	return latest.ID, nil
}

// revisionBody is a revision's text without the title heading Outline puts on top of it.
func revisionBody(text, title string) string {
	text = strings.TrimLeft(text, "\n")
	if first, rest, _ := strings.Cut(text, "\n"); first == "# "+title {
		text = rest
	}
	return strings.TrimSpace(text)
}

func docTarget(d *document) string { return "document/" + d.ID }

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	switch req.Tool {
	case toolCreateDocument:
		collectionID := strings.ToLower(req.StringParam("collection_id"))
		if err := e.inScope(collectionID); err != nil {
			return nil, err
		}
		var c collection
		if err := e.client.call(ctx, "collections.info", map[string]any{"id": collectionID}, &c); err != nil {
			return nil, fmt.Errorf("reading collection %s: %w", collectionID, err)
		}
		if c.ArchivedAt != nil && *c.ArchivedAt != "" {
			return nil, fmt.Errorf("collection %s is archived: %w", oneLine(c.Name), ErrNotReady)
		}
		title, text := oneLine(req.StringParam("title")), req.StringParam("text")
		if title == "" {
			return nil, status.Error(codes.InvalidArgument, "title is empty")
		}
		parentState := []any{}
		summary := "Create " + title + " in " + oneLine(c.Name)
		if parentID := req.StringParam("parent_document_id"); parentID != "" {
			parent, err := e.writable(ctx, parentID)
			if err != nil {
				return nil, err
			}
			if !strings.EqualFold(parent.CollectionID, c.ID) {
				return nil, fmt.Errorf("document %s is not in collection %s: %w", oneLine(parent.Title), oneLine(c.Name), ErrNotReady)
			}
			parentState = []any{parent.ID, parent.UpdatedAt, parent.Revision}
			summary = "Create " + title + " under " + oneLine(parent.Title) + " in " + oneLine(c.Name)
		}
		return &state{plan: &pluginsdk.ToolPlan{
			Target: "collection/" + c.ID, TargetKind: kindCollection,
			Summary:      summary,
			After:        mustJSON(map[string]any{"title": title, "collection": oneLine(c.Name), "bytes": len(text)}),
			Diff:         diffLines("", text),
			Precondition: fingerprint(req.Tool, c.ID, c.UpdatedAt, parentState, title, text),
			Warnings:     []string{"The document is published at once, so everyone who can read " + oneLine(c.Name) + " can read it."},
		}}, nil

	case toolUpdateDocument:
		d, err := e.writable(ctx, req.StringParam("document_id"))
		if err != nil {
			return nil, err
		}
		text := req.StringParam("text")
		if strings.TrimSpace(text) == strings.TrimSpace(d.Text) {
			return nil, fmt.Errorf("%s already has this text: %w", oneLine(d.Title), ErrNotReady)
		}
		rev, err := e.savedRevision(ctx, d)
		if err != nil {
			return nil, err
		}
		if rev == "" {
			return nil, fmt.Errorf("the current text of %s is not saved as a revision yet, so the change could not be undone; Outline saves one about five minutes after a change, so plan it again then: %w", oneLine(d.Title), ErrNotReady)
		}
		return &state{doc: d, revision: rev, plan: &pluginsdk.ToolPlan{
			Target: docTarget(d), TargetKind: kindDocument,
			Summary:      "Replace the text of " + oneLine(d.Title),
			Before:       mustJSON(map[string]any{"revision_id": rev, "bytes": len(d.Text)}),
			After:        mustJSON(map[string]any{"bytes": len(text)}),
			Diff:         diffLines(d.Text, text),
			Precondition: fingerprint(req.Tool, d.ID, d.UpdatedAt, d.Revision, rev, text),
		}}, nil

	case toolDeleteDocument:
		d, err := e.writable(ctx, req.StringParam("document_id"))
		if err != nil {
			return nil, err
		}
		var children []document
		if err := e.client.call(ctx, "documents.list", map[string]any{"parentDocumentId": d.ID, "limit": 1}, &children); err != nil {
			return nil, fmt.Errorf("listing the documents nested under %s: %w", oneLine(d.Title), err)
		}
		if len(children) > 0 {
			return nil, fmt.Errorf("%s has nested documents, which Outline would delete with it; move or delete them first: %w", oneLine(d.Title), ErrNotReady)
		}
		return &state{doc: d, plan: &pluginsdk.ToolPlan{
			Target: docTarget(d), TargetKind: kindDocument,
			Summary:      "Move " + oneLine(d.Title) + " to the trash",
			Before:       mustJSON(map[string]any{"title": oneLine(d.Title), "bytes": len(d.Text)}),
			Diff:         diffLines(d.Text, ""),
			Precondition: fingerprint(req.Tool, d.ID, d.UpdatedAt, d.Revision),
			Warnings:     []string{"Outline empties its trash after 30 days; after that the document cannot be restored."},
		}}, nil

	case toolRestoreDocument:
		d, err := e.document(ctx, req.StringParam("document_id"))
		if err != nil {
			return nil, err
		}
		if err := e.inScope(d.CollectionID); err != nil {
			return nil, err
		}
		if d.DeletedAt == nil || *d.DeletedAt == "" {
			return nil, fmt.Errorf("%s is not in the trash: %w", oneLine(d.Title), ErrNotReady)
		}
		return &state{doc: d, plan: &pluginsdk.ToolPlan{
			Target: docTarget(d), TargetKind: kindDocument,
			Summary:      "Restore " + oneLine(d.Title) + " from the trash",
			After:        mustJSON(map[string]any{"title": oneLine(d.Title)}),
			Precondition: fingerprint(req.Tool, d.ID, d.UpdatedAt, *d.DeletedAt),
		}}, nil

	case toolRestoreRevision:
		d, err := e.writable(ctx, req.StringParam("document_id"))
		if err != nil {
			return nil, err
		}
		want := strings.ToLower(req.StringParam("revision_id"))
		var target revision
		if err := e.client.call(ctx, "revisions.info", map[string]any{"id": want}, &target); err != nil {
			return nil, fmt.Errorf("reading revision %s: %w", want, err)
		}
		if target.DocumentID != d.ID {
			return nil, status.Error(codes.NotFound, "document "+d.ID+" has no revision "+want)
		}
		current, err := e.savedRevision(ctx, d)
		if err != nil {
			return nil, err
		}
		if current == target.ID {
			return nil, fmt.Errorf("revision %s already holds the current text: %w", want, ErrNotReady)
		}
		var warnings []string
		if current == "" {
			// Undoing an update lands here: the update's own text is not saved yet, and restoring the revision before it is the undo.
			warnings = append(warnings, "The current text of "+oneLine(d.Title)+" changed in the last few minutes and is not saved as a revision yet, so this restore cannot itself be undone; the text it replaces is in the diff.")
		}
		body := revisionBody(target.Text, target.Title)
		return &state{doc: d, revision: current, plan: &pluginsdk.ToolPlan{
			Target: docTarget(d), TargetKind: kindDocument,
			Summary:      "Restore the revision of " + oneLine(d.Title) + " from " + target.CreatedAt,
			Before:       mustJSON(map[string]any{"revision_id": current, "bytes": len(d.Text)}),
			After:        mustJSON(map[string]any{"restored": target.ID, "title": oneLine(target.Title)}),
			Diff:         diffLines(d.Text, body),
			Precondition: fingerprint(req.Tool, d.ID, d.UpdatedAt, d.Revision, current, target.ID),
			Warnings:     warnings,
		}}, nil

	case toolAddComment:
		d, err := e.writable(ctx, req.StringParam("document_id"))
		if err != nil {
			return nil, err
		}
		text := strings.TrimSpace(req.StringParam("text"))
		if text == "" {
			return nil, status.Error(codes.InvalidArgument, "text is empty")
		}
		body := commentBody(text, e.origin)
		return &state{doc: d, plan: &pluginsdk.ToolPlan{
			Target: docTarget(d), TargetKind: kindDocument,
			Summary:      "Comment on " + oneLine(d.Title),
			After:        mustJSON(map[string]any{"text": text}),
			Diff:         text,
			Precondition: fingerprint(req.Tool, d.ID, d.UpdatedAt, d.Revision, body),
			Warnings:     []string{"People subscribed to the document are notified at once; the notification cannot be taken back."},
		}}, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolReadDocument:
		return e.readDocument(ctx, req)
	case toolSearchDocuments:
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
	switch req.Tool {
	case toolCreateDocument:
		body := map[string]any{"collectionId": strings.ToLower(req.StringParam("collection_id")), "title": oneLine(req.StringParam("title")), "text": req.StringParam("text"), "publish": true}
		if parent := req.StringParam("parent_document_id"); parent != "" {
			body["parentDocumentId"] = strings.ToLower(parent)
		}
		var created document
		if err := e.client.call(ctx, "documents.create", body, &created); err != nil {
			return nil, fmt.Errorf("creating the document: %w", err)
		}
		result.Target = docTarget(&created)
		result.TargetKind = kindDocument
		result.Summary = "Created " + oneLine(created.Title)
		result.After = mustJSON(map[string]any{"document_id": created.ID, "url": e.webURL(created.path())})
		result.Undo = &pluginsdk.ToolRequest{Tool: toolDeleteDocument, Params: map[string]any{"document_id": created.ID}}
	case toolUpdateDocument:
		// lastRevision makes Outline refuse the write if anyone saved the document after the plan read it.
		if err := e.client.call(ctx, "documents.update", map[string]any{"id": st.doc.ID, "text": req.StringParam("text"), "lastRevision": st.doc.Revision}, nil); err != nil {
			if statusOf(err) == http.StatusConflict {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("updating the document: %w", err)
		}
		result.Summary = "Replaced the text of " + oneLine(st.doc.Title) + "; revision " + st.revision + " keeps the old text"
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRestoreRevision, Params: map[string]any{"document_id": st.doc.ID, "revision_id": st.revision}}
	case toolDeleteDocument:
		if err := e.client.call(ctx, "documents.delete", map[string]any{"id": st.doc.ID}, nil); err != nil {
			return nil, fmt.Errorf("deleting the document: %w", err)
		}
		result.Summary = "Moved " + oneLine(st.doc.Title) + " to the trash"
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRestoreDocument, Params: map[string]any{"document_id": st.doc.ID}}
	case toolRestoreDocument:
		if err := e.client.call(ctx, "documents.restore", map[string]any{"id": st.doc.ID}, nil); err != nil {
			return nil, fmt.Errorf("restoring the document: %w", err)
		}
		result.Summary = "Restored " + oneLine(st.doc.Title) + " from the trash"
		result.Undo = &pluginsdk.ToolRequest{Tool: toolDeleteDocument, Params: map[string]any{"document_id": st.doc.ID}}
	case toolRestoreRevision:
		want := strings.ToLower(req.StringParam("revision_id"))
		if err := e.client.call(ctx, "documents.restore", map[string]any{"id": st.doc.ID, "revisionId": want}, nil); err != nil {
			return nil, fmt.Errorf("restoring the revision: %w", err)
		}
		result.Summary = "Restored an earlier revision of " + oneLine(st.doc.Title)
		if st.revision != "" {
			result.Summary += "; revision " + st.revision + " keeps the text it replaced"
			result.Undo = &pluginsdk.ToolRequest{Tool: toolRestoreRevision, Params: map[string]any{"document_id": st.doc.ID, "revision_id": st.revision}}
		} else {
			result.Warnings = append(result.Warnings, st.plan.Warnings...)
		}
	case toolAddComment:
		var c struct {
			ID string `json:"id"`
		}
		if err := e.client.call(ctx, "comments.create", map[string]any{"documentId": st.doc.ID, "text": commentBody(strings.TrimSpace(req.StringParam("text")), e.origin)}, &c); err != nil {
			return nil, fmt.Errorf("adding the comment: %w", err)
		}
		result.Summary = "Commented on " + oneLine(st.doc.Title)
		result.After = mustJSON(map[string]any{"comment_id": c.ID})
	}
	return result, nil
}

func (e *engine) webURL(path string) string {
	if !strings.HasPrefix(path, "/") {
		return ""
	}
	return e.config.URL + path
}

// markdownSpecial are the characters Outline's Markdown reads as markup, mentions or links.
const markdownSpecial = "\\`*_{}[]()<>#+-.!|~@:"

// plainMarkdown escapes text so Outline shows it as typed: no markup, link or mention is read from it.
func plainMarkdown(text string) string {
	var b strings.Builder
	for _, r := range stripControl(text) {
		if strings.ContainsRune(markdownSpecial, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// askedBy words the origin: a task run in full, any other caller by its kind and id.
func askedBy(origin string) string {
	if strings.HasPrefix(origin, pluginsdk.TaskRunOrigin) {
		return "Marmot task run " + origin
	}
	return "Marmot " + origin
}

// commentBody is the Markdown a comment sends: the text escaped, with a line naming what asked for it.
func commentBody(text, origin string) string {
	return plainMarkdown(text) + "\n\n_" + plainMarkdown("Sent by "+askedBy(origin)) + "_"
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

func (e *engine) readDocument(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	d, err := e.document(ctx, req.StringParam("document_id"))
	if err != nil {
		return nil, err
	}
	text := stripControl(d.Text)
	return &pluginsdk.ToolResult{
		Target: docTarget(d), TargetKind: kindDocument,
		Summary: "Text of " + oneLine(d.Title),
		Output: mustJSON(map[string]any{
			"document_id": d.ID, "title": oneLine(d.Title), "collection_id": d.CollectionID, "url": e.webURL(d.path()),
			"updated_at": d.UpdatedAt, "text": capText(text, maxReadText), "truncated": len(text) > maxReadText,
		}),
		Untrusted: true,
	}, nil
}

// maxSearchPages bounds the pages one search reads to fill the places of matches it leaves out.
const maxSearchPages = 5

// searchPage is how many matches come at once, whatever the caller asks for, so an answer does not depend on how many are left out.
const (
	searchPage   = 100
	stoppedEarly = "The search stopped early, so there may be more. Make the query narrower to see it."
)

type hit struct {
	Context  string   `json:"context"`
	Document document `json:"document"`
}

// hits returns up to limit matches a tool may read, and whether it stopped before the last.
func (e *engine) hits(ctx context.Context, body map[string]any, collectionID string, readable map[string]bool, limit int) ([]hit, bool, error) {
	mayRead := func(id string) bool {
		// The collection searched has been checked already.
		if id != "" && strings.EqualFold(id, collectionID) || named(e.config.Collections, id) || named(e.config.Tools.Collections, id) {
			return true
		}
		return readable[strings.ToLower(id)]
	}
	var out []hit
	for page := range maxSearchPages {
		var found []hit
		body["limit"], body["offset"] = searchPage, page*searchPage
		if err := e.client.call(ctx, "documents.search", body, &found); err != nil {
			if statusOf(err) == http.StatusForbidden {
				return nil, false, status.Error(codes.PermissionDenied, "searching: Outline refused it. The connection may lack a permission: it needs an API key with the read scope, or with documents.search among its scopes")
			}
			return nil, false, fmt.Errorf("searching: %w", err)
		}
		for _, h := range found {
			if h.Document.draft() {
				continue
			}
			if mayRead(h.Document.CollectionID) {
				out = append(out, h)
			}
			if len(out) == limit {
				return out, false, nil
			}
		}
		if len(found) < searchPage {
			return out, false, nil
		}
	}
	return out, true, nil
}

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultHits
	}
	body := map[string]any{"query": req.StringParam("query")}
	collectionID := strings.ToLower(req.StringParam("collection_id"))
	if collectionID != "" {
		body["collectionId"] = collectionID
		if ok, err := e.mayRead(ctx, collectionID); err != nil {
			return nil, fmt.Errorf("collection %s: %w", collectionID, err)
		} else if !ok {
			return nil, fmt.Errorf("collection %s: %w", collectionID, ErrNotFound)
		}
	}
	var warnings []string
	var readable map[string]bool
	if collectionID == "" {
		// Read whatever the search finds, so that an answer does not tell whether a match was left out.
		all, err := list[collection](ctx, e.client, "collections.list", nil)
		if statusOf(err) == http.StatusForbidden {
			warnings = append(warnings, "Only documents in the collections the settings name can be found, because Outline refused to list the collections and so to tell who may see them. The API key needs the read scope, or collections.list among its scopes")
		} else if err != nil {
			return nil, fmt.Errorf("reading who may see the matches: %w", err)
		}
		readable = map[string]bool{}
		for i := range all {
			readable[strings.ToLower(all[i].ID)] = e.config.mayRead(&all[i])
		}
	}
	hits, early, err := e.hits(ctx, body, collectionID, readable, int(limit))
	if err != nil {
		return nil, err
	}
	type match struct {
		DocumentID   string `json:"document_id"`
		Title        string `json:"title"`
		CollectionID string `json:"collection_id,omitempty"`
		URL          string `json:"url,omitempty"`
		UpdatedAt    string `json:"updated_at,omitempty"`
		Context      string `json:"context,omitempty"`
	}
	if early {
		warnings = append(warnings, stoppedEarly)
	}
	matches := []match{}
	for _, h := range hits {
		matches = append(matches, match{
			DocumentID: h.Document.ID, Title: oneLine(h.Document.Title), CollectionID: h.Document.CollectionID,
			URL: e.webURL(h.Document.path()), UpdatedAt: h.Document.UpdatedAt, Context: capText(oneLine(h.Context), maxContext),
		})
	}
	return &pluginsdk.ToolResult{
		Target: "search", TargetKind: kindDocument,
		Summary:   fmt.Sprintf("%d matching documents", len(matches)),
		Output:    mustJSON(map[string]any{"matches": matches}),
		Warnings:  warnings,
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
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady), errors.Is(err, errConnectionNotExchanged):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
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
	case http.StatusConflict, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
