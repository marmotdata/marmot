package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const ordersAt = "mrn://asset/table/postgresql/shop.public.orders"

type cardsIn struct {
	IDs []string `json:"ids"`
}

func fetchOf(id string, mrns ...string) *llm.Reply {
	return calls(call(id, "fetch", cardsIn{IDs: mrns}))
}

// cardServer gives a card for each id, with values that Marmot counted in it.
func cardServer() http.Handler {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "fetch", Description: "Read.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in cardsIn) (*mcpsdk.CallToolResult, any, error) {
			items, text := []map[string]any{}, ""
			for _, id := range in.IDs {
				card := "# " + id + "\ncounted: Canary Wharf 40%"
				if id == ordersAt {
					card = "# " + id + "\ncounted: sent 60%"
				}
				items, text = append(items, map[string]any{"id": id, "kind": "asset", "text": card}), text+card+"\n"
			}
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, map[string]any{"items": items}, nil
		})
	return mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
}

// readCards is a conversation on m, which is outside, over the shop's cards. before may mark something first.
func readCards(t *testing.T, m *llmtest.Recorder, before func(shelf)) (*harness, shelf, string) {
	t.Helper()
	h := newHarness(t, PlanLimits{})
	h.use(m, "outside")
	gate := shopOf(t, h, nil)
	h.api.mcp = cardServer()
	if before != nil {
		before(gate)
	}
	h.svc.models = outside{judged{h.models, sensitivity.NewClassifier(gate)}}
	h.svc.SetCatalog(gate)
	e, _, _ := ask(t, h, "", "What do you know of depots and orders?")
	return h, gate, conversationID(t, e)
}

func change(gate shelf, mrn string, f func(*sensitivity.Asset)) {
	a := *gate[mrn]
	a.Columns = append([]sensitivity.Column(nil), a.Columns...)
	f(&a)
	gate[mrn] = &a
}

func TestACardIsLeftOutOnceMarmotTellsLessOfItsTable(t *testing.T) {
	column := func(name string) func(*sensitivity.Asset) {
		return func(a *sensitivity.Asset) {
			a.Marked = append(a.Marked, sensitivity.Column{Name: name, Labels: []string{"pii"}})
		}
	}
	for name, tc := range map[string]struct {
		before, after func(*sensitivity.Asset)
		goes          bool
	}{
		"nothing happened":                     {nil, nil, false},
		"a tag that marks nothing":             {nil, func(a *sensitivity.Asset) { a.Tags = []string{"gold"} }, false},
		"the table was tagged":                 {nil, func(a *sensitivity.Asset) { a.Tags = []string{"pii"} }, true},
		"a glossary term":                      {nil, func(a *sensitivity.Asset) { a.Terms = []string{"Confidential"} }, true},
		"a description":                        {nil, func(a *sensitivity.Asset) { a.Description = "Confidential" }, true},
		"a column was marked":                  {nil, column("depot_name"), true},
		"another column was marked already":    {column("id"), nil, false},
		"another column is marked as well":     {column("id"), column("depot_name"), true},
		"the same column again":                {column("id"), column("ID"), false},
		"marked already, so it told nothing":   {func(a *sensitivity.Asset) { a.Tags = []string{"pii"} }, func(a *sensitivity.Asset) { a.Terms = []string{"PII"} }, false},
		"a column was dropped":                 {nil, func(a *sensitivity.Asset) { a.Columns = a.Columns[:1] }, false},
		"the mark went, so it would tell more": {column("id"), func(a *sensitivity.Asset) { a.Marked = nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(fetchOf("d", depotsAt), fetchOf("o", ordersAt), answer("Some."), answer("Fine."))}
			h, gate, id := readCards(t, m, func(gate shelf) {
				if tc.before != nil {
					change(gate, depotsAt, tc.before)
				}
			})
			require.Contains(t, m.Requests()[1].Turn.Results[0].Content, "Canary Wharf", "a fresh card goes as it always did")
			if tc.after != nil {
				change(gate, depotsAt, tc.after)
			}
			ask(t, h, id, "Thanks.")
			sent := m.Requests()
			got := resultsIn(sent[len(sent)-1])
			if tc.goes {
				assert.Equal(t, notSent, got["d"])
				assert.Empty(t, sent[len(sent)-1].Find("Canary Wharf"))
			} else {
				assert.Contains(t, got["d"], "Canary Wharf")
				for _, p := range h.models.opened[len(h.models.opened)-1].Said[0].Text {
					assert.NotEqual(t, sensitivity.Derived, p.From.Kind, "nothing is added")
				}
			}
			assert.Contains(t, got["o"], "sent 60%", "the other table's card stays")
		})
	}
}

// Once somebody takes back that a table isn't about people, Marmot counts less in it.
func TestACardIsLeftOutOnceItsTableCountsAsAboutPeopleAgain(t *testing.T) {
	const at = "mrn://asset/table/postgresql/shop.public.customers"
	lift := func(a *sensitivity.Asset) { a.Name = "agents_customers" }
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(fetchOf("d", depotsAt), answer("Some."), answer("Fine."))}
	h, gate, id := readCards(t, m, nil)
	change(gate, depotsAt, func(a *sensitivity.Asset) { *a = *gate[at]; lift(a); a.MRN = depotsAt })
	require.True(t, gate[depotsAt].RowsHeld())
	ask(t, h, id, "Thanks.")
	sent := m.Requests()
	assert.Equal(t, notSent, resultsIn(sent[len(sent)-1])["d"])
}

func TestCardsReadTogetherGoTogether(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(fetchOf("both", depotsAt, ordersAt), answer("Some."), answer("Fine."), fetchOf("again", ordersAt), answer("There."))}
	h, gate, id := readCards(t, m, nil)
	tagged(gate)
	ask(t, h, id, "Thanks.")
	sent := m.Requests()
	assert.Equal(t, notSent, resultsIn(sent[len(sent)-1])["both"])
	ask(t, h, id, "Read orders again.")
	sent = m.Requests()
	assert.NotEmpty(t, sent[len(sent)-1].Find("sent 60%"), "the model can fetch it again")
}

// The model that may have what is marked keeps the card, as it keeps rows.
func TestAModelThatMayHaveItKeepsACard(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(fetchOf("d", depotsAt), answer("Some."), answer("Fine."))}
	h, gate, id := readCards(t, m, nil)
	h.svc.models = judged{h.models, sensitivity.NewClassifier(gate)}
	tagged(gate)
	ask(t, h, id, "Thanks.")
	sent := m.Requests()
	assert.Contains(t, resultsIn(sent[len(sent)-1])["d"], "Canary Wharf")
}

func TestWhichAnswersOfTheAPITellMoreThanNames(t *testing.T) {
	api := map[string]string{"/api/v1/assets/a1": `{"id":"a1","mrn":"` + depotsAt + `","name":"depots"}`}
	h := newHarness(t, PlanLimits{})
	h.api.get = api
	tr := h.svc.transport(h.alice)
	for body, want := range map[string][]string{
		`{"id":"a1","mrn":"` + depotsAt + `","column_facts":[{"column":"x"}]}`:                               {depotsAt},
		`{"id":"a1","mrn":"` + depotsAt + `","field_annotations":[{"path":"x","description":"One of two"}]}`: {depotsAt},
		`{"annotations":[{"path":"x","description":"One of two"}]}`:                                          {depotsAt},
		`{"column_facts":[{"column":"x"}],"joins":[]}`:                                                       {depotsAt},
		`{"assets":[{"id":"a1","mrn":"` + depotsAt + `","schema":{"columns":"[]"}}]}`:                        nil,
		`{"annotations":[]}`: nil,
	} {
		var v any
		require.NoError(t, json.Unmarshal([]byte(body), &v))
		assert.Equal(t, want, assetsToldOf(t.Context(), tr, "a1", v), body)
	}
}

func TestTheNoticeOfAnotherModelSaysWhatWasLeftOut(t *testing.T) {
	assert.Contains(t, movedNotice("Two", false, false), "is sent everything in it so far, including what Marmot looked up.")
	for _, tag := range []bool{false, true} {
		m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(fetchOf("d", depotsAt), answer("Some."), answer("Fine."), answer("Fine."))}
		h, gate, id := readCards(t, m, nil)
		if tag {
			tagged(gate)
			// Left out for the first model, and still missing for the next
			ask(t, h, id, "Thanks.")
		}
		_, err := h.svc.store.db.Exec(t.Context(), `UPDATE assistant_turns SET connection_id = 'before' WHERE conversation_id = $1`, id)
		require.NoError(t, err)
		e, _, _ := ask(t, h, id, "And now?")
		got := messagesOf(t, e, "notice")
		require.Len(t, got, 1)
		assert.Contains(t, got[0]["text"], movedNotice("outside", false, tag)[len("This conversation now continues on outside"):])
	}
}

// A card with an address in it goes without the address, as it does with no card in the conversation.
func TestACardWithAnAddressWaitsWhole(t *testing.T) {
	gate := shelf{depotsAt: {MRN: depotsAt, Name: "depots", Columns: []sensitivity.Column{{Name: "depot_name"}}}}
	s := &Service{store: newHarness(t, PlanLimits{}).svc.store, models: outside{judged{connect(&llmtest.Recorder{}), sensitivity.NewClassifier(gate)}}}
	s.SetCatalog(gate)
	const card = "Owners: ann@example.com\ncounted: Canary Wharf 40%"
	from := s.withCards(t.Context(), withAddresses(t.Context(), ofCatalog, card), depotsAt)
	waits := []modelconn.Result{toolResult(llm.ToolCall{ID: "d"}, "", ownWords(card), false, from)}
	chat, err := s.models.Open(t.Context(), modelconn.Opening{})
	require.NoError(t, err)

	got := s.owed(t.Context(), chat, waits, nil)
	assert.Equal(t, card, got[0].Content, "only the address is left out, when it is sent")
	kept := withheldFrom(t.Context(), chat, waits)
	assert.Contains(t, kept[0].Content, "Canary Wharf")
	assert.NotContains(t, kept[0].Content, "ann@example.com")
	assert.True(t, s.hasGaps(t.Context(), "", chat, got), "this model doesn't get the address")
	inside := &Service{store: s.store}
	inside.models = judged{connect(&llmtest.Recorder{}), sensitivity.NewClassifier(gate)}
	assert.False(t, inside.hasGaps(t.Context(), "", chat, got), "a model that may have the address gets everything")

	tagged(gate)
	assert.Equal(t, notSent, s.owed(t.Context(), chat, waits, nil)[0].Content)
	assert.Equal(t, notSent, withheldFrom(t.Context(), chat, waits)[0].Content)
}

func TestTheNoticeKnowsOfAQueryThatWasWithheld(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(answer("Hello."))}
	h, _, id := readCards(t, m, nil)
	found, err := h.svc.store.hasWithheld(t.Context(), id)
	require.NoError(t, err)
	assert.False(t, found)
	_, err = h.svc.store.db.Exec(t.Context(), `INSERT INTO assistant_messages (conversation_id, role, body) VALUES ($1, 'query', '{"withheld": true}')`, id)
	require.NoError(t, err)
	found, err = h.svc.store.hasWithheld(t.Context(), id)
	require.NoError(t, err)
	assert.True(t, found)
}
