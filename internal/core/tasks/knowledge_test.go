package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/sourcetext"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/core/user"
)

type fakeKnowledge struct {
	list    []knowledge.Summary
	filters []knowledge.ListFilter
	about   []knowledge.AboutItem
	entry   *knowledge.Entry
}

func (f *fakeKnowledge) Get(context.Context, string) (*knowledge.Entry, error) { return f.entry, nil }

// List matches on every word, as the service does, unless AnyWord is set.
func (f *fakeKnowledge) List(_ context.Context, filter knowledge.ListFilter) ([]knowledge.Summary, int, error) {
	f.filters = append(f.filters, filter)
	if len(strings.Fields(filter.Query)) > 1 && !filter.AnyWord {
		return nil, 0, nil
	}
	return f.list, len(f.list), nil
}

// Held says that the entry held is held back.
func (f *fakeKnowledge) Held(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		if id == "held" {
			out[id] = "orders no longer has the column total."
		}
	}
	return out, nil
}

func (f *fakeKnowledge) About(context.Context, string, knowledge.AboutFilter) (*knowledge.AboutPage, error) {
	return &knowledge.AboutPage{Entries: f.about, Total: len(f.about)}, nil
}

type fakeDocs struct{ tree *docs.PageTree }

func (f fakeDocs) GetPageTree(context.Context, docs.EntityType, string) (*docs.PageTree, error) {
	return f.tree, nil
}

// mrnCatalog answers GetByMRN from a fixed set of assets.
type mrnCatalog struct {
	fakeCatalog
	assets map[string]*asset.Asset
}

func (c *mrnCatalog) GetByMRN(_ context.Context, mrn string) (*asset.Asset, error) {
	if a, ok := c.assets[mrn]; ok {
		return a, nil
	}
	return nil, asset.ErrAssetNotFound
}

func ptr(s string) *string { return &s }

const (
	revenueMRN = "mrn://knowledge/fact/revenue"
	ordersMRN  = "mrn://postgresql/table/shop.public.orders"
)

func knowledgeRun(t *testing.T, perms []string, know *fakeKnowledge, tree *docs.PageTree) *governed {
	t.Helper()
	alice := &user.User{ID: "6f1c1c1e-0000-4000-8000-000000000001", Username: "alice", Active: true}
	svc := NewService(Config{}, Deps{
		Catalog: &mrnCatalog{assets: map[string]*asset.Asset{
			revenueMRN: {ID: "e1", MRN: ptr(revenueMRN), Name: ptr("Revenue"), Type: "Fact", UserDescription: ptr("Revenue is net of refunds.")},
			ordersMRN:  {ID: "a1", MRN: ptr(ordersMRN), Name: ptr("orders"), Type: "Table"},
		}},
		Access:    newFakeAccess(&fakeUsers{byID: map[string]*user.User{alice.ID: alice}}, &fakeAccounts{}, perms...),
		Knowledge: know,
		Docs:      fakeDocs{tree: tree},
	})
	return &governed{svc: svc, runAs: RunAs{Type: RunAsUser, ID: alice.ID, Name: "alice"}}
}

func TestKnowledgeSearchLeavesOutWhatIsNoLongerCurrent(t *testing.T) {
	know := &fakeKnowledge{list: []knowledge.Summary{
		{MRN: revenueMRN, Name: "Revenue", Kind: "Fact", State: knowledge.StateCurrent, Summary: "Net of refunds."},
		{MRN: "mrn://knowledge/fact/revenue-2025", Name: "Revenue (2025)", Kind: "Fact", State: knowledge.StateHistorical},
	}}
	g := knowledgeRun(t, []string{"assets:view"}, know, nil)

	page, err := g.SearchKnowledge(t.Context(), agent.KnowledgeSearch{Query: "net revenue"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || page.Entries[0].MRN != revenueMRN || page.Entries[0].Kind != "fact" {
		t.Errorf("entries: %+v", page.Entries)
	}
	// No entry holds both words, so the search widens to entries holding either.
	if len(know.filters) != 2 || !know.filters[1].AnyWord || know.filters[0].Sort != "relevance" {
		t.Errorf("filters: %+v", know.filters)
	}
}

func TestKnowledgeAboutAnAssetSaysWhyItApplies(t *testing.T) {
	know := &fakeKnowledge{about: []knowledge.AboutItem{{
		Summary: knowledge.Summary{MRN: revenueMRN, Name: "Revenue", Kind: "Fact"},
		Source:  knowledge.SourceInherited,
		Via:     &knowledge.AssetRef{Name: "shop"},
	}}}
	g := knowledgeRun(t, []string{"assets:view"}, know, nil)

	page, err := g.SearchKnowledge(t.Context(), agent.KnowledgeSearch{About: ordersMRN})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || !strings.Contains(page.Entries[0].AppliesVia, "shop") {
		t.Errorf("entries: %+v", page.Entries)
	}
	var tool *agent.ToolError
	if _, err := g.SearchKnowledge(t.Context(), agent.KnowledgeSearch{About: "mrn://nowhere"}); !errors.As(err, &tool) {
		t.Errorf("about an unknown asset: %v", err)
	}
}

func TestKnowledgeFollowsTheRunAsPrincipal(t *testing.T) {
	know := &fakeKnowledge{
		list:  []knowledge.Summary{{MRN: revenueMRN, Name: "Revenue", Kind: "Fact"}},
		entry: &knowledge.Entry{},
	}
	g := knowledgeRun(t, []string{"assets:query"}, know, nil)

	page, err := g.SearchKnowledge(t.Context(), agent.KnowledgeSearch{Query: "revenue"})
	if err != nil || len(page.Entries) != 0 {
		t.Errorf("a principal who may not view assets found knowledge: %+v %v", page, err)
	}
	var tool *agent.ToolError
	if _, err := g.ReadKnowledge(t.Context(), revenueMRN); !errors.As(err, &tool) || !strings.HasPrefix(tool.Message, "No asset") {
		t.Errorf("a hidden entry must read as missing: %v", err)
	}
}

func TestReadKnowledgeGivesTheEntryAndItsWriteup(t *testing.T) {
	know := &fakeKnowledge{entry: &knowledge.Entry{
		Status:       "accepted",
		State:        knowledge.StateHistorical,
		Fields:       map[string]any{"definition": "Gross sales minus refunds"},
		SupersededBy: []knowledge.AssetRef{{MRN: "mrn://knowledge/fact/revenue-v2"}},
	}}
	tree := &docs.PageTree{Pages: []*docs.Page{
		{Title: "Exceptions", Position: 1, Content: ptr("Gift cards count when redeemed.")},
		{Title: "Definition", Position: 0, Content: ptr(strings.Repeat("x", writeupBudget))},
	}}
	g := knowledgeRun(t, []string{"assets:view"}, know, tree)

	e, err := g.ReadKnowledge(t.Context(), revenueMRN)
	if err != nil {
		t.Fatal(err)
	}
	if e.Title != "Revenue" || e.Summary != "Revenue is net of refunds." || e.Status != "accepted (historical)" {
		t.Errorf("entry: %+v", e.KnowledgeSummary)
	}
	if len(e.SupersededBy) != 1 || e.Fields["definition"] == nil {
		t.Errorf("superseded by %v, fields %v", e.SupersededBy, e.Fields)
	}
	if !strings.HasPrefix(e.Writeup, "# Definition") || !e.WriteupCut || len([]rune(e.Writeup)) != writeupBudget {
		t.Errorf("write-up in page order and cut at the budget: cut=%v, %d runes", e.WriteupCut, len([]rune(e.Writeup)))
	}

	var tool *agent.ToolError
	if _, err := g.ReadKnowledge(t.Context(), ordersMRN); !errors.As(err, &tool) || !strings.Contains(tool.Message, "not a knowledge entry") {
		t.Errorf("reading a table as knowledge: %v", err)
	}
}

// A list drops the result for an excerpt but keeps what the answer rests on.
func TestListedRunsKeepTheKnowledgeUsed(t *testing.T) {
	r := &Run{Result: &agent.Result{Summary: "Revenue rose.", Template: "Revenue rose.", Knowledge: []agent.KnowledgeUsed{{ID: "e1", Title: "Revenue"}}}}
	withExcerptOnly(r)
	if r.Result != nil || r.Excerpt == "" || len(r.Knowledge) != 1 || r.Knowledge[0].ID != "e1" {
		t.Errorf("listed run: %+v", r)
	}
}

func TestAnExcerptIsPlainText(t *testing.T) {
	said := "Asked for `scale\\_deployment` on **checkout** \\*"
	r := &Run{Result: &agent.Result{Summary: said, Template: said}}
	withExcerptOnly(r)
	if want := "Asked for scale_deployment on checkout *"; r.Excerpt != want {
		t.Errorf("excerpt %q, want %q", r.Excerpt, want)
	}
}

func TestNoKnowledgeServiceIsSaidPlainly(t *testing.T) {
	g := knowledgeRun(t, []string{"assets:view"}, nil, nil)
	g.svc.know = nil
	var tool *agent.ToolError
	if _, err := g.SearchKnowledge(t.Context(), agent.KnowledgeSearch{Query: "revenue"}); !errors.As(err, &tool) {
		t.Errorf("search without knowledge: %v", err)
	}
}

func TestAnAgentIsToldWhyAnEntryIsHeldBack(t *testing.T) {
	know := &fakeKnowledge{entry: &knowledge.Entry{}}
	g := knowledgeRun(t, []string{"assets:view"}, know, &docs.PageTree{})
	const mrn = "mrn://knowledge/fact/held"
	catalog := g.svc.catalog.(*mrnCatalog)
	catalog.assets[mrn] = &asset.Asset{ID: "held", MRN: ptr(mrn), Name: ptr("total is in pence"), Type: "Fact"}
	for at, want := range map[string]string{mrn: "orders no longer has the column total.", revenueMRN: ""} {
		e, err := g.ReadKnowledge(t.Context(), at)
		if err != nil || e.HeldBack != want {
			t.Errorf("%s: %+v %v", at, e, err)
		}
	}
	if _, err := g.SearchKnowledge(t.Context(), agent.KnowledgeSearch{Query: "pence"}); err != nil || !know.filters[0].NotHeld {
		t.Errorf("filters: %+v %v", know.filters, err)
	}
}

type heldTexts []sourcetext.Text

func (h heldTexts) Of(context.Context, *asset.Asset) ([]sourcetext.Text, error) { return h, nil }

func TestAnAgentReadsWhatASourceHoldsOfAnEntry(t *testing.T) {
	g := knowledgeRun(t, []string{"assets:view"}, &fakeKnowledge{entry: &knowledge.Entry{}}, nil)
	g.svc.sourceTexts = heldTexts{
		{Name: "Confluence", URL: "https://wiki.example.com/7", Content: "Net of refunds. " + strings.Repeat("More. ", 4000)},
		{Name: "Markdown", Content: "In pence."},
		{Name: "Notion", Withheld: sourcetext.Limited},
	}
	e, err := g.ReadKnowledge(t.Context(), revenueMRN)
	if err != nil {
		t.Fatal(err)
	}
	got := e.SourceTexts
	if len(got) != 3 || !strings.HasPrefix(got[0].Text, "Net of refunds.") || !got[0].Cut || len(got[0].Text) > writeupBudget || got[0].URL == "" {
		t.Fatalf("source texts: %+v", got)
	}
	if got[1].Text != "In pence." || got[1].Cut || got[1].NotShown != "" {
		t.Errorf("a short one beside a long one: %+v", got[1])
	}
	if got[2].Text != "" || !strings.Contains(got[2].NotShown, "can't tell who may see it") {
		t.Errorf("a limited one: %+v", got[2])
	}
}
