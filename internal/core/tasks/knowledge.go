package tasks

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// writeupBudget bounds the write-up one read hands the model, about 3,000 tokens: enough for a definition or a rule, without a long runbook eating the run's token limit.
const writeupBudget = 12000

var errNoKnowledge = &agent.ToolError{From: agent.FromCatalog, Message: "This instance has no knowledge entries to read. Work from the catalog and the data."}

// SearchKnowledge lists the knowledge entries matching words, or applying to one asset, that the run-as principal may see. Entries are catalog assets, so each one passes the same decision to view it that a catalog search makes.
func (g *governed) SearchKnowledge(ctx context.Context, in agent.KnowledgeSearch) (*agent.KnowledgePage, error) {
	if g.svc.know == nil {
		return nil, errNoKnowledge
	}
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	// A principal that may see no asset at all may see no entry, and is spared the search
	if !id.NarrowSearch(&asset.SearchFilter{}) {
		return &agent.KnowledgePage{}, nil
	}
	limit := in.Limit
	if limit <= 0 || limit > 20 {
		limit = 8
	}

	var found []agent.KnowledgeSummary
	if in.About != "" {
		target, err := g.visibleAsset(ctx, id, in.About)
		if err != nil {
			return nil, err
		}
		// Twice the limit, since some of them may be hidden from this principal
		page, err := g.svc.know.About(ctx, target.ID, knowledge.AboutFilter{
			Kinds:  in.Kinds,
			States: []knowledge.State{knowledge.StateCurrent},
			// What has to be looked at again is no guide for an agent
			NotHeld: true,
			Limit:   limit * 2,
		})
		if err != nil {
			return nil, fmt.Errorf("reading knowledge about an asset: %w", err)
		}
		for _, it := range page.Entries {
			s := knowledgeSummary(it.Summary)
			s.AppliesVia = appliesVia(it)
			found = append(found, s)
		}
	} else {
		f := knowledge.ListFilter{Kinds: in.Kinds, Query: in.Query, NotHeld: true, Limit: limit * 3}
		if f.Query != "" {
			f.Sort = "relevance"
		}
		items, _, err := g.svc.know.List(ctx, f)
		if err != nil {
			return nil, fmt.Errorf("searching knowledge: %w", err)
		}
		// Words a person chose rarely all appear in one entry, so fall back to entries holding most of them
		if len(items) == 0 && len(strings.Fields(f.Query)) > 1 {
			f.AnyWord = true
			if items, _, err = g.svc.know.List(ctx, f); err != nil {
				return nil, fmt.Errorf("searching knowledge: %w", err)
			}
		}
		for _, it := range items {
			// What was replaced or retired is no guide to how to count today
			if it.State != knowledge.StateHistorical {
				found = append(found, knowledgeSummary(it))
			}
		}
	}

	page := &agent.KnowledgePage{Entries: make([]agent.KnowledgeSummary, 0, limit)}
	for _, s := range found {
		if len(page.Entries) == limit {
			break
		}
		ok, err := g.mayView(ctx, id, s.MRN)
		if err != nil {
			return nil, err
		}
		if ok {
			page.Entries = append(page.Entries, s)
		}
	}
	page.Total = len(page.Entries)
	mrns := make([]string, 0, len(page.Entries))
	for _, e := range page.Entries {
		mrns = append(mrns, e.MRN)
	}
	g.recordEntrySummaries(mrns)
	return page, nil
}

// ReadKnowledge reads one entry in full, with its write-up, when the run-as principal may see it.
func (g *governed) ReadKnowledge(ctx context.Context, mrn string) (*agent.KnowledgeEntry, error) {
	if g.svc.know == nil {
		return nil, errNoKnowledge
	}
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	a, err := g.visibleAsset(ctx, id, mrn)
	if err != nil {
		return nil, err
	}
	kind, isEntry := knowledge.KindOfType(a.Type)
	if !isEntry {
		return nil, &agent.ToolError{From: agent.FromCatalog, Message: fmt.Sprintf("%q is a %s, not a knowledge entry. Read it with get_asset.", mrn, a.Type)}
	}
	e, err := g.svc.know.Get(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("reading knowledge entry: %w", err)
	}
	out := &agent.KnowledgeEntry{
		KnowledgeSummary: agent.KnowledgeSummary{ID: a.ID, MRN: mrn, Title: deref(a.Name), Kind: kind.ID, Status: statusOf(e.Status, e.State), ReviewBy: deref(e.ReviewBy)},
		Fields:           e.Fields,
	}
	if a.UserDescription != nil {
		out.Summary = *a.UserDescription
	}
	if out.HeldBack, err = g.heldBack(ctx, a); err != nil {
		return nil, err
	}
	for _, r := range e.SupersededBy {
		out.SupersededBy = append(out.SupersededBy, r.MRN)
	}
	if g.svc.docs != nil {
		tree, err := g.svc.docs.GetPageTree(ctx, docs.EntityTypeAsset, mrn)
		if err != nil {
			return nil, fmt.Errorf("reading the write-up: %w", err)
		}
		out.Writeup, out.WriteupCut = writeup(tree)
	}
	if out.SourceTexts, err = g.sourceTexts(ctx, a, writeupBudget-len(out.Writeup)); err != nil {
		return nil, err
	}
	g.recordRead(runRead{From: &sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{mrn}}})
	return out, nil
}

// sourceTexts is what sources hold of an entry, in left characters together. A short one stays readable beside a long write-up.
func (g *governed) sourceTexts(ctx context.Context, a *asset.Asset, left int) ([]agent.SourceText, error) {
	if g.svc.sourceTexts == nil {
		return nil, nil
	}
	found, err := g.svc.sourceTexts.Of(ctx, a)
	if err != nil {
		return nil, err
	}
	var out []agent.SourceText
	for _, t := range found {
		text := agent.SourceText{From: t.Name, URL: t.URL, NotShown: t.NotShown()}
		if t.Withheld == "" {
			most := max(left, 1000)
			text.Text = truncate(t.Content, most)
			text.Cut = text.Text != t.Content
			left -= len(text.Text)
		}
		out = append(out, text)
	}
	return out, nil
}

// heldBack says why an asset that is a knowledge entry should not be relied on, or nothing.
func (g *governed) heldBack(ctx context.Context, a *asset.Asset) (string, error) {
	if _, isEntry := knowledge.KindOfType(a.Type); !isEntry || g.svc.know == nil {
		return "", nil
	}
	held, err := g.svc.know.Held(ctx, []string{a.ID})
	if err != nil {
		return "", fmt.Errorf("reading what is held back: %w", err)
	}
	return held[a.ID], nil
}

// visibleAsset reads an asset by MRN, answering "not found" for one the principal may not see, as get_asset does.
func (g *governed) visibleAsset(ctx context.Context, id Identity, mrn string) (*asset.Asset, error) {
	notFound := &agent.ToolError{From: agent.FromCatalog, Message: fmt.Sprintf("No asset %q.", mrn)}
	ok, err := g.mayView(ctx, id, mrn)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, notFound
	}
	a, err := g.svc.catalog.GetByMRN(ctx, mrn)
	if errors.Is(err, asset.ErrAssetNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading asset: %w", err)
	}
	return a, nil
}

func (g *governed) mayView(ctx context.Context, id Identity, mrn string) (bool, error) {
	if id.SeesEveryAsset("view") {
		return true, nil
	}
	if mrn == "" {
		return false, nil
	}
	ok, err := id.SeesAsset(ctx, "view", mrn)
	if err != nil {
		return false, fmt.Errorf("checking access: %w", err)
	}
	return ok, nil
}

func knowledgeSummary(s knowledge.Summary) agent.KnowledgeSummary {
	out := agent.KnowledgeSummary{ID: s.AssetID, MRN: s.MRN, Title: s.Name, Kind: kindID(s.Kind), Status: statusOf(s.Status, s.State), Summary: s.Summary, ReviewBy: deref(s.ReviewBy)}
	for _, o := range ownership.ToAsk(s.Owners, func(o knowledge.Owner) bool { return o.Closed }) {
		out.Owners = append(out.Owners, sensitivity.NoAddress(o.Name))
	}
	return out
}

// kindID turns an entry's kind, which lists carry as the asset type, into the id the tool's kinds filter takes.
func kindID(kind string) string {
	if k, ok := knowledge.KindOfType(kind); ok {
		return k.ID
	}
	return kind
}

// statusOf says what the model needs to weigh an entry: its status and, when it is not simply current, what that means.
func statusOf(status string, state knowledge.State) string {
	if state == "" || state == knowledge.StateCurrent {
		return status
	}
	if status == "" {
		return string(state)
	}
	return status + " (" + string(state) + ")"
}

func appliesVia(it knowledge.AboutItem) string {
	switch it.Source {
	case knowledge.SourceInherited:
		if it.Via != nil {
			return fmt.Sprintf("linked to %s, which contains this asset", it.Via.Name)
		}
	case knowledge.SourceRule:
		if it.Rule != nil {
			return fmt.Sprintf("a rule covering every asset with %s %q", it.Rule.SelectorType, it.Rule.SelectorValue)
		}
	}
	return "linked to this asset"
}

// writeup joins an entry's pages in order, cut at writeupBudget.
func writeup(tree *docs.PageTree) (string, bool) {
	if tree == nil {
		return "", false
	}
	var b strings.Builder
	var walk func(pages []*docs.Page)
	walk = func(pages []*docs.Page) {
		sort.SliceStable(pages, func(i, j int) bool { return pages[i].Position < pages[j].Position })
		for _, p := range pages {
			if len(tree.Pages) > 1 || p.ParentID != nil {
				fmt.Fprintf(&b, "\n# %s\n\n", p.Title)
			}
			b.WriteString(strings.TrimSpace(deref(p.Content)) + "\n")
			walk(p.Children)
		}
	}
	walk(tree.Pages)
	text := strings.TrimSpace(b.String())
	if len(text) <= writeupBudget {
		return text, false
	}
	return truncate(text, writeupBudget), true
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
