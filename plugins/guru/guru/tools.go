package guru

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

// The tools search and read cards in the collections tools.collections lists, verify and unverify cards in tools.verify_collections, and replace a card's content in tools.edit_collections. Each write is reversible: verifying and unverifying undo each other, and a content change is undone by putting the previous content back. Nothing archives, deletes, moves or reshares a card, and no tool reads comments, analytics or who can see a card.

// kindCard is the target kind, for policy to scope tools by what they touch.
const kindCard pluginsdk.TargetKind = "guru/card"

// Tool names.
const (
	toolSearchCards       = "search_cards"
	toolReadCard          = "read_card"
	toolVerifyCard        = "verify_card"
	toolUnverifyCard      = "unverify_card"
	toolProposeCardUpdate = "propose_card_update"
)

const (
	// maxReadText caps the text a read returns, well inside the SDK's cap on a read's output once encoded.
	maxReadText = 64 << 10
	// maxWriteContent is the most content an update takes, and so the most an undo can put back.
	maxWriteContent = pluginsdk.MaxLongStringParamLength
	maxSnippet      = 300
	// maxSearchPages and maxLookups bound the pages one search reads, and the cards it reads one by one because it was not told who can see them.
	maxSearchPages = 5
	maxLookups     = 100
	defaultHits    = 10
	maxHits        = 25
)

var cardParam = pluginsdk.ToolParam{Name: "card_id", Description: "ID of the Guru card", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars}

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSearchCards, Version: 1, Title: "Search cards",
			Description: "Searches the cards of the collections that tools may read with Guru's own search, and returns each match's title, collection, verification state, link and the start of its text. Something may be missing: private cards, cards Guru does not say who can see and collections that only some may see are left out without a word.",
			Targets:     []pluginsdk.TargetKind{kindCard},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 512},
				{Name: "collection_id", Description: "Only search this collection, which tools must be allowed to read", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: idChars},
				{Name: "limit", Description: "How many matches to return, from 1 to 25. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHits},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolReadCard, Version: 1, Title: "Read a card",
			Description:   "Returns a card's title, tags, verification state, link and text as Markdown, cut at 64 KiB, from a collection that tools may read.",
			Targets:       []pluginsdk.TargetKind{kindCard},
			Params:        []pluginsdk.ToolParam{cardParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolVerifyCard, Version: 1, Title: "Verify a card",
			Description:   "Marks a card that needs verification as trusted, in a collection where tools may verify cards, only if the card has not changed since the plan. The token's user must be one of the card's verifiers. Undone by unverifying it.",
			Targets:       []pluginsdk.TargetKind{kindCard},
			Params:        []pluginsdk.ToolParam{cardParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolUnverifyCard,
		},
		{
			Name: toolUnverifyCard, Version: 1, Title: "Unverify a card",
			Description:   "Marks a trusted card as needing verification, in a collection where tools may verify cards, only if the card has not changed since the plan. Its verifiers are asked to verify it again. Undone by verifying it.",
			Targets:       []pluginsdk.TargetKind{kindCard},
			Params:        []pluginsdk.ToolParam{cardParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolVerifyCard,
		},
		{
			Name: toolProposeCardUpdate, Version: 1, Title: "Update a card's content",
			Description: "Replaces a card's content with new HTML or Markdown, in a collection where tools may edit cards, only if the card has not changed since the plan. Its title, tags, verifiers and sharing stay as they are, and Guru asks the verifiers to verify the change. Undone by putting the previous content back.",
			Targets:     []pluginsdk.TargetKind{kindCard},
			Params: []pluginsdk.ToolParam{cardParam,
				{Name: "content", Description: "The card's whole new content, as HTML or Markdown", Type: pluginsdk.ParamString, Required: true, MaxLength: maxWriteContent, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolProposeCardUpdate,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a collection the tools config does not list.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotFound is returned for a card that Guru does not return and, in the same words, for one that only some may see.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Guru, the connection may lack a permission: it needs a token that may read the collection. Marmot also leaves out what only some people may see")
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
	limits *limits
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The run that asked is stamped on every call's user agent, so a change traces back to it.
	c := s.client(ctx, config, "marmot-plugin-guru ("+req.Origin+")")
	return &engine{config: config, client: c, limits: &limits{client: c, off: config.IncludeLimited}}, nil
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func allowed(list []string, collection, field string) error {
	if collection != "" && slices.Contains(list, collection) {
		return nil
	}
	return fmt.Errorf("%w: the card's collection %s is not in tools.%s", ErrOutOfScope, collection, field)
}

// toolCard is a card as a tool reads it, with the raw answer kept so an update can send every other field back unchanged.
type toolCard struct {
	card
	raw json.RawMessage
}

func (c *toolCard) collectionID() string {
	if c.Collection == nil {
		return ""
	}
	return c.Collection.ID
}

func (e *engine) card(ctx context.Context, id string) (*toolCard, error) {
	var raw json.RawMessage
	missing := fmt.Errorf("card %s: %w", id, ErrNotFound)
	if err := e.client.get(ctx, "/cards/"+pathID(id)+"/extended", nil, &raw); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
			return nil, missing
		}
		return nil, fmt.Errorf("reading card %s: %w", id, err)
	}
	c := &toolCard{raw: raw}
	if err := json.Unmarshal(raw, &c.card); err != nil {
		return nil, fmt.Errorf("decoding card %s: %w", id, err)
	}
	if (c.ID != "" && c.ID != id) || !c.shared() {
		return nil, missing
	}
	if hidden, err := e.limits.limited(ctx, c.collectionID()); err != nil {
		return nil, err
	} else if hidden {
		return nil, missing
	}
	c.ID = id
	if c.Archived {
		return nil, fmt.Errorf("card %s is archived: %w", id, ErrNotReady)
	}
	return c, nil
}

func specNamed(name string) pluginsdk.ToolSpec {
	specs := ToolSpecs()
	return specs[slices.IndexFunc(specs, func(s pluginsdk.ToolSpec) bool { return s.Name == name })]
}

func cardTarget(id string) string { return "card/" + id }

// state is what a write looked at, and the plan made from it.
type state struct {
	plan *pluginsdk.ToolPlan
	card *toolCard
}

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	id := req.StringParam("card_id")
	switch req.Tool {
	case toolVerifyCard, toolUnverifyCard:
		c, err := e.card(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := allowed(e.config.Tools.VerifyCollections, c.collectionID(), "verify_collections"); err != nil {
			return nil, err
		}
		trusted := c.VerificationState == "TRUSTED"
		plan := &pluginsdk.ToolPlan{
			Target: cardTarget(id), TargetKind: kindCard,
			Before:       mustJSON(map[string]any{"verification_state": strings.ToLower(c.VerificationState)}),
			Precondition: fingerprint(req.Tool, id, c.LastModified, c.Version, c.VerificationState, c.LastVerified),
		}
		if req.Tool == toolVerifyCard {
			if trusted {
				return nil, fmt.Errorf("%s is already trusted: %w", titleOr(c.Title), ErrNotReady)
			}
			plan.Summary = "Verify " + titleOr(c.Title)
			plan.After = mustJSON(map[string]any{"verification_state": "trusted"})
		} else {
			if !trusted {
				return nil, fmt.Errorf("%s is %s, not trusted: %w", titleOr(c.Title), strings.ToLower(c.VerificationState), ErrNotReady)
			}
			plan.Summary = "Unverify " + titleOr(c.Title)
			plan.After = mustJSON(map[string]any{"verification_state": "needs_verification"})
			plan.Warnings = []string{"Guru asks the card's verifiers to verify it again."}
		}
		return &state{card: c, plan: plan}, nil

	case toolProposeCardUpdate:
		content := req.StringParam("content")
		if strings.TrimSpace(content) == "" {
			return nil, status.Error(codes.InvalidArgument, "content is empty")
		}
		c, err := e.card(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := allowed(e.config.Tools.EditCollections, c.collectionID(), "edit_collections"); err != nil {
			return nil, err
		}
		if c.Content == content {
			return nil, fmt.Errorf("%s already has this content: %w", titleOr(c.Title), ErrNotReady)
		}
		// The undo puts the previous content back through this same tool, so a card whose content the tool could not take back is not changed.
		spec := specNamed(toolProposeCardUpdate)
		if err := pluginsdk.ValidateParams(spec, map[string]any{"card_id": id, "content": c.Content}); err != nil || strings.TrimSpace(c.Content) == "" {
			return nil, fmt.Errorf("%s's current content could not be put back by an undo: %w", titleOr(c.Title), ErrNotReady)
		}
		before, _ := htmlToMarkdown(c.Content)
		after, _ := htmlToMarkdown(content)
		return &state{card: c, plan: &pluginsdk.ToolPlan{
			Target: cardTarget(id), TargetKind: kindCard,
			Summary:      "Replace the content of " + titleOr(c.Title),
			Before:       mustJSON(map[string]any{"version": c.Version, "bytes": len(c.Content)}),
			After:        mustJSON(map[string]any{"bytes": len(content)}),
			Diff:         diffLines(before, after),
			Precondition: fingerprint(req.Tool, id, c.LastModified, c.Version, fingerprint(c.Content), content),
			Warnings:     []string{"Readers see the new content at once, and Guru asks the card's verifiers to verify the change."},
		}}, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolReadCard:
		return e.readCard(ctx, req)
	case toolSearchCards:
		return e.search(ctx, req)
	}
	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if st.plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	id := req.StringParam("card_id")
	result := &pluginsdk.ToolResult{Target: st.plan.Target, TargetKind: st.plan.TargetKind, Before: st.plan.Before, After: st.plan.After}
	switch req.Tool {
	case toolVerifyCard:
		if err := e.send(ctx, http.MethodPut, "/cards/"+pathID(id)+"/verify", nil); err != nil {
			return nil, fmt.Errorf("verifying the card: %w", err)
		}
		result.Summary = "Verified " + titleOr(st.card.Title)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolUnverifyCard, Params: map[string]any{"card_id": id}}
	case toolUnverifyCard:
		if err := e.send(ctx, http.MethodPost, "/cards/"+pathID(id)+"/unverify", nil); err != nil {
			return nil, fmt.Errorf("unverifying the card: %w", err)
		}
		result.Summary = "Unverified " + titleOr(st.card.Title)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolVerifyCard, Params: map[string]any{"card_id": id}}
	case toolProposeCardUpdate:
		var body map[string]any
		if err := json.Unmarshal(st.card.raw, &body); err != nil || body == nil {
			return nil, fmt.Errorf("decoding card %s to update it", id)
		}
		body["content"] = req.StringParam("content")
		var updated struct {
			Version int64 `json:"version"`
		}
		if err := e.client.write(ctx, http.MethodPut, "/cards/"+pathID(id)+"/extended", body, &updated); err != nil {
			if s := statusOf(err); s == http.StatusConflict || s == http.StatusPreconditionFailed {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("updating the card: %w", err)
		}
		result.Summary = "Replaced the content of " + titleOr(st.card.Title)
		result.After = mustJSON(map[string]any{"version": updated.Version, "bytes": len(req.StringParam("content"))})
		result.Undo = &pluginsdk.ToolRequest{Tool: toolProposeCardUpdate, Params: map[string]any{"card_id": id, "content": st.card.Content}}
	}
	return result, nil
}

func (e *engine) send(ctx context.Context, method, path string, body any) error {
	err := e.client.write(ctx, method, path, body, nil)
	if s := statusOf(err); s == http.StatusConflict || s == http.StatusPreconditionFailed {
		return ErrStale
	}
	return err
}

func (e *engine) readCard(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	id := req.StringParam("card_id")
	c, err := e.card(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := allowed(e.config.Tools.Collections, c.collectionID(), "collections"); err != nil {
		return nil, err
	}
	text, _ := htmlToMarkdown(c.Content)
	tags := []string{}
	for _, t := range c.Tags {
		if v := oneLine(t.Value); v != "" {
			tags = append(tags, v)
		}
	}
	return &pluginsdk.ToolResult{
		Target: cardTarget(id), TargetKind: kindCard,
		Summary: "Text of " + titleOr(c.Title),
		Output: mustJSON(map[string]any{
			"card_id": id, "collection_id": c.collectionID(), "title": titleOr(c.Title), "tags": tags, "url": appURL("card", c.Slug),
			"verification_state": strings.ToLower(c.VerificationState), "last_verified": c.LastVerified, "updated_at": c.LastModified,
			"text": capText(text, maxReadText), "truncated": len(text) > maxReadText,
		}),
		Untrusted: true,
	}, nil
}

// shareStatus reads who can see a card, and is empty when Guru does not say. A card Guru does not return counts as private.
func (e *engine) shareStatus(ctx context.Context, id string) (string, error) {
	var c card
	if err := e.client.get(ctx, "/cards/"+pathID(id)+"/extended", nil, &c); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
			return "PRIVATE", nil
		}
		return "", fmt.Errorf("reading who can see a card: %w", err)
	}
	return c.ShareStatus, nil
}

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	only := req.StringParam("collection_id")
	if only != "" {
		if err := allowed(e.config.Tools.Collections, only, "collections"); err != nil {
			return nil, err
		}
	} else if len(e.config.Tools.Collections) == 0 {
		return nil, fmt.Errorf("%w: tools.collections is empty", ErrOutOfScope)
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultHits
	}
	// Matches outside the allowed collections are dropped before they leave the plugin.
	q := url.Values{"searchTerms": {req.StringParam("query")}, "showArchived": {"false"}, "maxResults": {"50"}}
	type match struct {
		CardID            string `json:"card_id"`
		CollectionID      string `json:"collection_id"`
		Title             string `json:"title"`
		VerificationState string `json:"verification_state,omitempty"`
		URL               string `json:"url,omitempty"`
		Snippet           string `json:"snippet,omitempty"`
	}
	matches := []match{}
	add := func(c *card) {
		text, _ := htmlToMarkdown(c.Content)
		matches = append(matches, match{
			CardID: c.ID, CollectionID: c.Collection.ID, Title: titleOr(c.Title), VerificationState: strings.ToLower(c.VerificationState),
			URL: appURL("card", c.Slug), Snippet: capText(oneLine(text), maxSnippet),
		})
	}
	var warnings []string
	lookups, untold := 0, 0
	u := e.client.endpoint("/search/query", q)
	for page := 1; int64(len(matches)) < limit; page++ {
		var cards []card
		resp, err := e.client.do(ctx, http.MethodGet, u, nil, &cards)
		if err != nil {
			return nil, fmt.Errorf("searching: %w", err)
		}
		stopped := false
		for i := range cards {
			c := &cards[i]
			if int64(len(matches)) >= limit {
				break
			}
			if c.Archived || !idPattern.MatchString(c.ID) || c.Collection == nil || !slices.Contains(e.config.Tools.Collections, c.Collection.ID) || (only != "" && c.Collection.ID != only) {
				continue
			}
			if hidden, err := e.limits.limited(ctx, c.Collection.ID); err != nil {
				return nil, err
			} else if hidden {
				continue
			}
			if c.ShareStatus == "" {
				if lookups++; lookups > maxLookups {
					stopped = true
					break
				}
				if c.ShareStatus, err = e.shareStatus(ctx, c.ID); err != nil {
					return nil, err
				}
				if c.ShareStatus == "" {
					untold++
				}
			}
			if c.shared() {
				add(c)
			}
		}
		if int64(len(matches)) >= limit {
			break
		}
		next, err := e.client.nextPage(resp.link)
		if err != nil {
			log.Warn().Err(err).Msg("Could not follow a Guru search to its next page")
		}
		if stopped || err != nil || next != nil && page == maxSearchPages {
			warnings = append(warnings, "The search stopped early, so there may be more. Make the query narrower to see it.")
			break
		}
		if next == nil || len(cards) == 0 {
			break
		}
		u = next
	}
	if untold > 0 {
		// The answer does not say so, since that would tell of a match that is left out.
		log.Warn().Int("cards", untold).Msg("A search left out cards, because Guru did not send who can see them (shareStatus)")
	}
	return &pluginsdk.ToolResult{
		Target: "search", TargetKind: kindCard,
		Summary:   strconv.Itoa(len(matches)) + " matching cards",
		Output:    mustJSON(map[string]any{"matches": matches}),
		Warnings:  warnings,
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
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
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
	case http.StatusConflict, http.StatusBadRequest, http.StatusPreconditionFailed:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
