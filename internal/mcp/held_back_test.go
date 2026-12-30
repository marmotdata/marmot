package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/caution"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/search"
)

// heldKnowledge holds back the entry held, because of a column and a check.
type heldKnowledge struct {
	err   error
	list  []knowledge.ListFilter
	about []knowledge.AboutFilter
}

func (h *heldKnowledge) Held(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		if id == "held" {
			out[id] = "orders no longer has the column total."
		}
	}
	return out, h.err
}

func (h *heldKnowledge) Get(context.Context, string) (*knowledge.Entry, error) {
	return &knowledge.Entry{Status: "active", State: knowledge.StateCurrent, ReviewReason: "orders no longer has the column total.", Checks: []knowledge.Check{{Statement: "orders is tagged finance", State: "false"}, {Statement: "orders is there", State: "true"}}}, nil
}

func (h *heldKnowledge) List(_ context.Context, f knowledge.ListFilter) ([]knowledge.Summary, int, error) {
	h.list = append(h.list, f)
	return nil, 0, nil
}

func (h *heldKnowledge) About(_ context.Context, _ string, f knowledge.AboutFilter) (*knowledge.AboutPage, error) {
	h.about = append(h.about, f)
	return &knowledge.AboutPage{}, nil
}

func heldContext() (*ToolContext, *heldKnowledge) {
	k := &heldKnowledge{}
	entry := func(id, name, typ string) *asset.Asset {
		m := "mrn://asset/fact/marmot/" + id
		return &asset.Asset{ID: id, Name: &name, MRN: &m, Type: typ, Providers: []string{"Marmot"}}
	}
	return &ToolContext{
		principal: stubPrincipal{}, rootURL: root, knowledgeService: k, docsService: stubDocs{},
		assetService: &readAssets{assets: []*asset.Asset{entry("held", "total in pence", "Fact"), entry("good", "total in pounds", "Fact"), entry("orders", "total", "Table")}},
		searchService: &fakeSearch{results: []*search.Result{
			assetResult("held", "total in pence", "Fact", "Marmot"), assetResult("good", "total in pounds", "Fact", "Marmot"), assetResult("orders", "total", "Table", "PostgreSQL"),
		}},
	}, k
}

func TestWhatIsHeldBackIsFoundByNoSearch(t *testing.T) {
	tc, k := heldContext()
	found, out := must2[SearchOutput](t)(tc.search(t.Context(), nil, SearchInput{Query: "total"}))
	assert.NotContains(t, found, "in pence")
	assert.Contains(t, found, "in pounds")
	assert.Len(t, out.Results, 2)
	text, _ := must2[any](t)(tc.discoverData(t.Context(), nil, DiscoverDataInput{Query: "total"}))
	assert.NotContains(t, text, "in pence")
	assert.Contains(t, text, "in pounds")
	_, _ = must2[any](t)(tc.discoverData(t.Context(), nil, DiscoverDataInput{Types: []string{"Fact"}}))
	assets := tc.assetService.(*readAssets)
	assert.True(t, assets.filters[len(assets.filters)-1].NotHeld)
	_, _, err := tc.searchKnowledge(t.Context(), nil, SearchKnowledgeInput{Query: "total"})
	require.NoError(t, err)
	_, _, err = tc.searchKnowledge(t.Context(), nil, SearchKnowledgeInput{About: "mrn://asset/fact/marmot/orders"})
	require.NoError(t, err)
	assert.True(t, k.list[0].NotHeld)
	assert.True(t, k.about[0].NotHeld)

	k.err = assert.AnError
	_, out = must2[SearchOutput](t)(tc.search(t.Context(), nil, SearchInput{Query: "total"}))
	assert.Len(t, out.Results, 1, "no entry is given while it cannot be told which hold")
}

func TestAPageThatLeavesSomethingOutLosesNothingAfterIt(t *testing.T) {
	tc, _ := heldContext()
	limit := 1
	var seen []string
	in := SearchInput{Query: "total", Limit: &limit}
	for range 5 {
		_, out := must2[SearchOutput](t)(tc.search(t.Context(), nil, in))
		for _, r := range out.Results {
			seen = append(seen, r.Title)
		}
		if out.NextCursor == "" {
			break
		}
		in = SearchInput{Cursor: out.NextCursor}
	}
	assert.Equal(t, []string{"total in pounds", "total"}, seen)
}

func TestReadByItsIDItSaysWhyItIsHeldBack(t *testing.T) {
	tc, _ := heldContext()
	text, _ := must2[any](t)(tc.readKnowledge(t.Context(), nil, ReadKnowledgeInput{ID: "mrn://asset/fact/marmot/held"}))
	assert.Contains(t, text, "Do not rely on this: it has to be looked at again. orders no longer has the column total.")
	assert.Contains(t, text, "no longer so: orders is tagged finance")
	assert.NotContains(t, text, "orders is there")
	text, _ = must2[any](t)(tc.discoverData(t.Context(), nil, DiscoverDataInput{ID: "mrn://asset/fact/marmot/held"}))
	assert.Contains(t, text, "Caution: do not rely on it. orders no longer has the column total.")
}

// The assistant's model takes an answer's text for data, so what it must be warned of goes beside it too, by id. Other clients read it in the text alone.
func TestTheAssistantIsWarnedBesideTheAnswer(t *testing.T) {
	tc, _ := heldContext()
	read := func(ctx context.Context) *mcpsdk.CallToolResult {
		t.Helper()
		answered, err := withCautions(func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
			res, _, err := tc.readKnowledge(ctx, nil, ReadKnowledgeInput{ID: "mrn://asset/fact/marmot/held"})
			if err != nil {
				return nil, err
			}
			_, _, err = tc.discoverData(ctx, nil, DiscoverDataInput{ID: "mrn://asset/fact/marmot/held"})
			return res, err
		})(ctx, "tools/call", nil)
		require.NoError(t, err)
		res, ok := answered.(*mcpsdk.CallToolResult)
		require.True(t, ok)
		return res
	}
	assert.Nil(t, read(t.Context()).Meta)
	all, ok := read(origin.WithAssistant(t.Context())).Meta[caution.Key].([]caution.Caution)
	require.True(t, ok)
	require.Len(t, all, 1, "said once, however often it was found")
	assert.Equal(t, caution.Held, all[0].Kind)
	assert.NotEmpty(t, all[0].ID)
}

// Anyone who may write entries can name one in force as the one theirs replaces, and until theirs is agreed it replaces nothing.
func TestOnlyAnAgreedEntryReplacesAnother(t *testing.T) {
	const id = "6f1c1b7e-0f3c-4c55-9d0c-0d7a5b0f7a11"
	by := func(status string) []knowledge.AssetRef {
		return []knowledge.AssetRef{{ID: "newer", Name: "Newer", Type: "Decision", Status: status}}
	}
	for name, tc := range map[string]struct {
		state knowledge.State
		by    []knowledge.AssetRef
		want  []caution.Kind
	}{
		"in force, a draft names it":           {knowledge.StateCurrent, by("proposed"), nil},
		"in force, a rejected one names it":    {knowledge.StateCurrent, by("rejected"), nil},
		"in force, an agreed one names it":     {knowledge.StateCurrent, by("accepted"), nil},
		"replaced":                             {knowledge.StateHistorical, by("accepted"), []caution.Kind{caution.Replaced}},
		"replaced by one replaced in turn":     {knowledge.StateHistorical, by("superseded"), []caution.Kind{caution.Replaced}},
		"no longer in force, a draft names it": {knowledge.StateHistorical, by("proposed"), []caution.Kind{caution.History}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := caution.Collect(t.Context())
			var b strings.Builder
			writeWarnings(ctx, &b, id, &knowledge.Entry{State: tc.state, SupersededBy: tc.by})
			var got []caution.Kind
			for _, c := range caution.Of(ctx) {
				got = append(got, c.Kind)
			}
			assert.Equal(t, tc.want, got)
			assert.Equal(t, slices.Contains(tc.want, caution.Replaced), strings.Contains(b.String(), "Replaced by Newer (id newer)"))
		})
	}
}
