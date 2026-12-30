package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const (
	depotsSQL = "SELECT depot_name FROM depots"
	statesSQL = "SELECT state, count(*) AS n FROM orders GROUP BY state"
	depotsAt  = "mrn://asset/table/postgresql/shop.public.depots"
)

func readRows() map[string]string {
	return map[string]string{
		depotsSQL: resultOf("| depot_name |", "| --- |", "| Canary Wharf |", "| Hartle |", "| Dunmoor |"),
		statesSQL: resultOf("| state | n |", "| --- | --- |", "| open | 4 |", "| sent | 9 |", "| lost | 2 |"),
	}
}

func queriesOf(ids map[string]string) *llm.Reply {
	var asked []llm.ToolCall
	for _, id := range []string{"depots", "states"} {
		if s := ids[id]; s != "" {
			asked = append(asked, call(id, "query_data", queryIn{Source: "tools", Statement: s}))
		}
	}
	return calls(asked...)
}

// readDepots is a conversation on m in which the depots and the states of orders were read, with the catalogue the gate reads. The model is outside, so it may have only what is clean.
func readDepots(t *testing.T, m *llmtest.Recorder) (*harness, shelf, string) {
	t.Helper()
	h := newHarness(t, PlanLimits{})
	h.use(m, "outside")
	gate := shopOf(t, h, readRows(), depotsSQL, statesSQL)
	h.svc.models = outside{judged{h.models, sensitivity.NewClassifier(gate)}}
	e, _, _ := ask(t, h, "", "Which depots are there, and what states do orders have?")
	return h, gate, conversationID(t, e)
}

func tagged(gate shelf) {
	marked := *gate[depotsAt]
	marked.Tags = []string{"pii"}
	gate[depotsAt] = &marked
}

func resultsIn(r llmtest.Request) map[string]string {
	out := map[string]string{}
	for _, x := range r.Past {
		for _, res := range x.Turn.Results {
			out[res.CallID] = res.Content
		}
	}
	return out
}

func TestAResultIsLeftOutOnceItsTableIsTagged(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
		queriesOf(map[string]string{"depots": depotsSQL, "states": statesSQL}),
		answer("There are three depots."), answer("Fine."), answer("Still fine."), answer("As before."))}
	h, gate, id := readDepots(t, m)

	ask(t, h, id, "Thanks. Anything else?")
	sent := m.Requests()
	before := sent[len(sent)-1]
	assert.Contains(t, resultsIn(before)["depots"], "Canary Wharf", "nothing was tagged yet")

	tagged(gate)
	ask(t, h, id, "And now?")
	sent = m.Requests()
	after := sent[len(sent)-1]
	assert.Empty(t, after.Find("Canary Wharf"))
	got := resultsIn(after)
	assert.Equal(t, notSent, got["depots"], "its call is still answered")
	assert.Contains(t, got["states"], "| sent | 9 |", "the other result stays")
	assert.Equal(t, resultsIn(before)["states"], got["states"])
	assert.NotEmpty(t, after.Find("There are three depots."), "what the model said stays")

	conv, err := h.svc.Conversation(t.Context(), h.alice.UserID, id)
	require.NoError(t, err)
	shown, err := json.Marshal(conv.Messages)
	require.NoError(t, err)
	assert.Contains(t, string(shown), "Canary Wharf", "the person still sees the rows")

	// It is gone from what is stored, so it doesn't come back
	gate[depotsAt].Tags = nil
	ask(t, h, id, "And again?")
	sent = m.Requests()
	assert.Empty(t, sent[len(sent)-1].Find("Canary Wharf"))
}

func TestWithNothingLeftOutTheHistoryIsAsItWas(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
		queriesOf(map[string]string{"depots": depotsSQL, "states": statesSQL}), answer("Three."), answer("Fine."))}
	h, _, id := readDepots(t, m)
	var stored string
	require.NoError(t, h.svc.store.db.QueryRow(t.Context(), `SELECT history::text FROM assistant_conversations WHERE id = $1`, id).Scan(&stored))
	ask(t, h, id, "Thanks.")
	last := h.models.opened[len(h.models.opened)-1]
	assert.JSONEq(t, stored, string(last.Opening.History))
	for _, p := range last.Said[0].Text {
		assert.NotEqual(t, sensitivity.Derived, p.From.Kind, "nothing is added")
	}
	sent := m.Requests()
	assert.Equal(t, resultsIn(sent[len(sent)-1])["depots"], sent[1].Turn.Results[0].Content)
}

// A conversation whose results were stored without where they came from goes on as it did.
func TestAResultWithNoRecordOfItsTableStays(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
		queriesOf(map[string]string{"depots": depotsSQL}), answer("Three."), answer("Fine."))}
	h, gate, id := readDepots(t, m)
	_, err := h.svc.store.db.Exec(t.Context(), `UPDATE assistant_conversations SET read_from = '[]' WHERE id = $1`, id)
	require.NoError(t, err)
	tagged(gate)
	ask(t, h, id, "Thanks.")
	sent := m.Requests()
	assert.NotEmpty(t, sent[len(sent)-1].Find("Canary Wharf"))
}

// A model that may have it keeps it, and the conversation holds it from then on, so that no other model is given what this one says of it.
func TestAModelThatMayHaveATaggedResultKeepsIt(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
		queriesOf(map[string]string{"depots": depotsSQL}), answer("Three."), answer("Fine."))}
	h, gate, id := readDepots(t, m)
	tagged(gate)
	h.svc.models = judged{h.models, sensitivity.NewClassifier(gate)}
	ask(t, h, id, "Thanks.")
	sent := m.Requests()
	assert.NotEmpty(t, sent[len(sent)-1].Find("Canary Wharf"))
	last := h.models.opened[len(h.models.opened)-1].Said[0]
	held := sensitivity.Held{Class: sensitivity.Clean}
	for _, p := range last.Text {
		held = held.With(sensitivity.NewClassifier(gate).Classify(t.Context(), p.From))
	}
	assert.Equal(t, sensitivity.Sensitive, held.Class, "the gate is told")
}

// One the model was given as text can't be left out by itself, so the model starts from what the person can see.
func TestAResultGivenAsTextIsLeftOutWithTheRestOfTheHistory(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
		queriesOf(map[string]string{"depots": depotsSQL}), answer("There are three depots."), answer("Fine."), answer("Fine too."))}
	h, gate, id := readDepots(t, m)
	_, err := h.svc.store.db.Exec(t.Context(), `UPDATE assistant_conversations SET read_from = read_from #- '{0,call}' WHERE id = $1`, id)
	require.NoError(t, err)
	tagged(gate)
	e, _, _ := ask(t, h, id, "Thanks.")
	sent := m.Requests()
	last := sent[len(sent)-1]
	assert.Empty(t, last.Find("Canary Wharf"))
	assert.Empty(t, last.Past)
	assert.NotEmpty(t, last.Find("There are three depots."))
	assert.Empty(t, messagesOf(t, e, "notice"), "no other model answers")
	ask(t, h, id, "Thanks again.")
	sent = m.Requests()
	assert.Len(t, sent[len(sent)-1].Past, 1)
}

// A turn that fails leaves the conversation as it was, and the next one judges it again.
func TestAResultIsLeftOutAfterATurnThatFailed(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
		queriesOf(map[string]string{"depots": depotsSQL}), answer("Three."), assert.AnError, answer("Fine."))}
	h, gate, id := readDepots(t, m)
	tagged(gate)
	_ = h.svc.Send(t.Context(), h.alice, id, "Thanks.", nil, &events{}) //nolint:errcheck // whether it fails is not what is tested
	ask(t, h, id, "Once more.")
	for _, r := range m.Requests()[2:] {
		assert.Empty(t, r.Find("Canary Wharf"))
		assert.Equal(t, notSent, resultsIn(r)["depots"])
	}
}

func TestTheSameCallIDTwiceIsLeftOutTwice(t *testing.T) {
	gate := shelf{depotsAt: {MRN: depotsAt, Name: "depots", Tags: []string{"pii"}}, "mrn://asset/table/postgresql/shop.public.orders": {MRN: "mrn://asset/table/postgresql/shop.public.orders", Name: "orders", Columns: []sensitivity.Column{{Name: "state"}}}}
	of := func(mrn string) label {
		return label{Kind: sensitivity.Rows, MRNs: []string{mrn}, Source: "tools", Statement: "SELECT state FROM orders", Columns: []string{"state"}}
	}
	m := &llmtest.Recorder{}
	s := &Service{models: outside{judged{connect(m), sensitivity.NewClassifier(gate)}}}
	chat, err := s.models.Open(t.Context(), modelconn.Opening{})
	require.NoError(t, err)
	stay, holds, ok := s.judgeAgain(t.Context(), chat, []readFrom{{Call: "0", From: of("mrn://asset/table/postgresql/shop.public.orders")}, {Call: "0", From: of(depotsAt)}, {Call: "1", From: of("mrn://asset/table/postgresql/shop.public.orders")}})
	assert.True(t, ok)
	assert.Equal(t, sensitivity.Clean, holds.Class)
	require.Len(t, stay, 1)
	assert.Equal(t, "1", stay[0].Call)
}

// counted is a catalogue that counts how often it is read.
type countedShelf struct {
	shelf
	reads *int
}

func (c countedShelf) Asset(ctx context.Context, mrn string) (*sensitivity.Asset, error) {
	*c.reads++
	return c.shelf.Asset(ctx, mrn)
}

func TestAHistoryIsJudgedWithOneReadOfEachTable(t *testing.T) {
	reads := 0
	gate := countedShelf{shelf{depotsAt: {MRN: depotsAt, Name: "depots", Columns: []sensitivity.Column{{Name: "depot_name"}}}}, &reads}
	from := label{Kind: sensitivity.Rows, MRNs: []string{depotsAt}, Source: "tools", Statement: depotsSQL, Columns: []string{"depot_name"}}
	s := &Service{models: outside{judged{connect(&llmtest.Recorder{}), sensitivity.NewClassifier(gate)}}}
	chat, err := s.models.Open(t.Context(), modelconn.Opening{})
	require.NoError(t, err)
	stay, _, ok := s.judgeAgain(t.Context(), chat, []readFrom{{Call: "1", From: from}, {Call: "2", From: from}, {Call: "3", From: from}})
	assert.True(t, ok)
	assert.Len(t, stay, 3)
	assert.Equal(t, 1, reads)
}

// breaking is a sink that panics at one kind of event.
type breaking struct {
	events
	at string
}

func (b *breaking) Event(name string, data any) {
	if name == b.at {
		panic("broken")
	}
	b.events.Event(name, data)
}

// A turn that breaks stores the history with where its results came from, whichever way they were given.
func TestATurnThatBreaksKeepsWhatItsResultsAreOf(t *testing.T) {
	for _, asText := range []bool{false, true} {
		for _, at := range []string{"message", "turn", "text"} {
			t.Run(fmt.Sprint(at, " ", asText), func(t *testing.T) {
				m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
					queriesOf(map[string]string{"depots": depotsSQL}), answer("Three."), answer("Fine."), answer("Fine."))}
				h, gate, id := readDepots(t, m)
				if asText {
					_, err := h.svc.store.db.Exec(t.Context(), `UPDATE assistant_conversations SET read_from = read_from #- '{0,call}' WHERE id = $1`, id)
					require.NoError(t, err)
				}
				tagged(gate)
				assert.Panics(t, func() {
					_ = h.svc.Send(t.Context(), h.alice, id, "Thanks.", nil, &breaking{at: at}) //nolint:errcheck // it breaks
				})
				ask(t, h, id, "Once more.")
				sent := m.Requests()
				assert.Empty(t, sent[len(sent)-1].Find("Canary Wharf"))
			})
		}
	}
}

// A note of Marmot's may repeat a value of any result before it, and can't be left out by itself.
func TestANoteDrawnFromAResultThatGoesTakesTheHistoryWithIt(t *testing.T) {
	const orders = "mrn://asset/table/postgresql/shop.public.orders"
	gate := shelf{depotsAt: {MRN: depotsAt, Name: "depots", Tags: []string{"pii"}}, orders: {MRN: orders, Name: "orders", Columns: []sensitivity.Column{{Name: "state"}}}}
	of := func(mrn string) label {
		return label{Kind: sensitivity.Rows, MRNs: []string{mrn}, Source: "tools", Statement: "SELECT state FROM orders", Columns: []string{"state"}}
	}
	s := &Service{models: outside{judged{connect(&llmtest.Recorder{}), sensitivity.NewClassifier(gate)}}}
	chat, err := s.models.Open(t.Context(), modelconn.Opening{})
	require.NoError(t, err)
	note := readFrom{From: label(byMarmot), Draws: true}
	for name, c := range map[string]struct {
		read []readFrom
		ok   bool
		stay int
	}{
		"on what goes":           {[]readFrom{{Call: "0", From: of(depotsAt)}, note}, false, 0},
		"before what goes":       {[]readFrom{{Call: "1", From: of(orders)}, note, {Call: "0", From: of(depotsAt)}}, true, 2},
		"on what stays":          {[]readFrom{{Call: "1", From: of(orders)}, note}, true, 2},
		"on a look at what goes": {[]readFrom{{Draws: true, From: label(withLooks(byMarmot, sensitivity.Origin(of(depotsAt))))}}, false, 0},
	} {
		stay, _, ok := s.judgeAgain(t.Context(), chat, c.read)
		assert.Equal(t, c.ok, ok, name)
		assert.Len(t, stay, c.stay, name)
	}
}

func TestANoteOnTheFiguresOfAnAnswerIsRecorded(t *testing.T) {
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(
		queriesOf(map[string]string{"states": statesSQL}), answer("There were 9.05 sent orders."), answer("There were 9 sent orders."), answer("Fine."))}
	h, gate, id := readDepots(t, m)
	sent := m.Requests()
	require.Contains(t, sent[len(sent)-1].Turn.Text, `(the nearest a result gives is "9")`)

	const orders = "mrn://asset/table/postgresql/shop.public.orders"
	marked := *gate[orders]
	marked.Tags = []string{"pii"}
	gate[orders] = &marked
	ask(t, h, id, "Thanks.")
	sent = m.Requests()
	last := sent[len(sent)-1]
	assert.Empty(t, last.Find("nearest a result gives"))
	assert.NotEmpty(t, last.Find("There were 9 sent orders."), "what the person saw stays")
}

// A result that waits for its model, here beside a change to decide on, is judged by itself when it goes.
func TestAResultStillOwedIsLeftOutByItself(t *testing.T) {
	reply := queriesOf(map[string]string{"depots": depotsSQL, "states": statesSQL})
	reply.Calls = append(reply.Calls, call("change", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"},
		"body": map[string]any{"user_description": "Orders placed online."}, "reason": "Describe the table."}))
	m := &llmtest.Recorder{Protocol: "a", Answer: llmtest.Script(reply, answer("Done."), answer("Fine."))}
	h := newHarness(t, PlanLimits{})
	h.use(m, "outside")
	gate := shopOf(t, h, readRows(), depotsSQL, statesSQL)
	h.svc.models = outside{judged{h.models, sensitivity.NewClassifier(gate)}}
	e := &events{}
	require.NoError(t, h.svc.Send(t.Context(), h.alice, "", "Read both and describe the table.", nil, e))
	tagged(gate)
	require.NoError(t, h.svc.Decide(t.Context(), h.alice, pendingAction(t, e).ID, true, e))
	sent := m.Requests()
	last := sent[len(sent)-1]
	assert.Empty(t, last.Find("Canary Wharf"))
	got := map[string]string{}
	for _, r := range last.Turn.Results {
		got[r.CallID] = r.Content
	}
	assert.Len(t, got, 3)
	assert.Equal(t, notSent, got["depots"])
	assert.Contains(t, got["states"], "| sent | 9 |")
	assert.Empty(t, messagesOf(t, e, "error"))
}
