package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

const (
	keptQuery   = "SELECT sum(deposit) AS total FROM loans WHERE condition <> 'written-off'"
	valuesQuery = "SELECT condition, count(*) FROM loans GROUP BY condition"
	rightQuery  = "SELECT sum(deposit) AS total FROM loans WHERE condition <> 'written_off'"
)

func resultOf(header, separator string, rows ...string) string {
	return "# Query result: " + map[bool]string{true: "1", false: "3"}[len(rows) == 1] + " row(s)\n\n" + header + "\n" + separator + "\n" + strings.Join(rows, "\n") + "\n"
}

// lastCards are the query cards the person was left with.
func lastCards(e *events) []*QueryCard {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []*QueryCard
	for i, name := range e.list {
		m, ok := e.data[i].(*Message)
		if name != "message" || !ok || m.Role != "query" {
			continue
		}
		var c QueryCard
		if json.Unmarshal(m.Body, &c) == nil {
			out = append(out, &c)
		}
	}
	return out
}

// The model answers from a query that left out nothing, looks at the column when told, runs it again and answers: the person reads only the last.
func TestAnAnswerFromADoubtfulQueryIsPutRightBeforeItIsRead(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "tools", Statement: keptQuery})),
		answer("The deposits come to **910.5**."),
		calls(call("q2", "query_data", queryIn{Source: "tools", Statement: valuesQuery})),
		calls(call("q3", "query_data", queryIn{Source: "tools", Statement: rightQuery})),
		answer("The deposits come to **870.5**."),
	)
	h.api.mcp = queryServer(
		resultOf("| total |", "| --- |", "| 910.5 |"),
		resultOf("| condition | count |", "| --- | --- |", "| worn | 31 |", "| as_new | 40 |", "| written_off | 7 |"),
		resultOf("| total |", "| --- |", "| 870.5 |"),
	)
	e, _, replies := ask(t, h, "", "What do the deposits come to, leaving out loans that were written off?")
	if !slices.Equal(replies, []string{"The deposits come to **870.5**."}) {
		t.Fatalf("replies = %q", replies)
	}
	if back := h.model.Turns[2].Text; !strings.Contains(back, "has not seen your answer") || !strings.Contains(back, valuesQuery) {
		t.Errorf("sent back with %q", back)
	}
	if note := h.model.Turns[3].Results[0].Content; !strings.Contains(note, "never holds 'written-off'") {
		t.Errorf("the look at the column says %q", note)
	}
	cards := lastCards(e)
	if n := len(cards); n == 0 || cards[n-1].Basis != "Covers only rows where condition is not written_off." || cards[n-1].Superseded {
		t.Errorf("cards = %+v", cards)
	}
}

// A model that stands by its query is taken at its word after being asked, and the card says what the query covers.
func TestAModelThatStandsByItsQueryIsAskedOnce(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "tools", Statement: "SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-01' AND lent_on <= '2026-09-01'"})),
		answer("There were **120** loans in August."),
		answer("There were **120** loans in August."),
	)
	h.api.mcp = queryServer(resultOf("| n |", "| --- |", "| 120 |"))
	e, _, replies := ask(t, h, "", "How many loans were made in August 2026?")
	if len(replies) != 1 || len(h.model.Turns) != 3 {
		t.Fatalf("replies = %q after %d turns", replies, len(h.model.Turns))
	}
	if cards := lastCards(e); len(cards) != 1 || cards[0].Basis != "Covers only rows where lent_on is from 1 August 2026 to 1 September 2026." {
		t.Errorf("cards = %+v", cards)
	}
}

// A word of the question that no condition names is remarked on beside the rows, and an answer that leaves it at that is shown.
func TestAWordNoConditionNamesIsRemarkedOnOnlyBesideTheRows(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "tools", Statement: "SELECT avg(deposit) AS a FROM loans"})),
		answer("The average deposit is **20.4**."),
	)
	h.api.mcp = queryServer(resultOf("| a |", "| --- |", "| 20.4 |"))
	h.api.get = map[string]string{
		"/api/v1/query/sources/tools/tables": `[{"asset_id":"l1","name":"loans","schema":"public"}]`,
		"/api/v1/assets/l1":                  assetJSON(t, "l1", "loans", "", "", []map[string]any{{"column_name": "deposit", "data_type": "numeric"}, {"column_name": "condition", "data_type": "text"}}),
	}
	_, _, replies := ask(t, h, "", "What is the average deposit of a worn loan?")
	if !slices.Equal(replies, []string{"The average deposit is **20.4**."}) || len(h.model.Turns) != 2 {
		t.Errorf("replies = %q after %d turns", replies, len(h.model.Turns))
	}
	if note := h.model.Turns[1].Results[0].Content; !strings.Contains(note, "## Check the query before you answer") || !strings.Contains(note, "'worn'") {
		t.Errorf("the result says %q", note)
	}
}

// gpt-oss said that no table holds medicine sales, with the table that has them among those it had listed: it is given every table with its columns beside the search that found nothing. An answer that still says so is shown and not sent back: that never put one right.
func TestAModelThatFindsNoTableIsGivenThemAll(t *testing.T) {
	h := dataHarness(t,
		calls(call("s1", "search", filteredSearchIn{Query: "tool income"})),
		answer("No table in the catalogue holds that."),
		answer("I looked again and found none."),
	)
	h.api.get = map[string]string{
		"/api/v1/query/sources":              `{"sources":[{"name":"tools"}],"total":1}`,
		"/api/v1/query/sources/tools/tables": `[{"asset_id":"l1","name":"loans","schema":"public"}]`,
		"/api/v1/assets/l1":                  assetJSON(t, "l1", "loans", "", "", []map[string]any{{"column_name": "deposit", "data_type": "numeric"}}),
	}
	_, _, replies := ask(t, h, "", "How much income did we take from tools last year?")
	if !slices.Equal(replies, []string{"No table in the catalogue holds that.", "I looked again and found none."}) || h.model.Turns[2].Text != queryFirst {
		t.Fatalf("replies = %q after %d turns", replies, len(h.model.Turns))
	}
	if told := h.model.Turns[1].Results[0].Content; !strings.Contains(told, "- public.loans in source tools: ") || !strings.Contains(told, "deposit") {
		t.Errorf("told %q", told)
	}
}

func TestAnMRNWrittenOutAloneIsRead(t *testing.T) {
	id := map[string]any{"id": map[string]any{"type": "string"}}
	c := newCallChecker([]llm.ToolDef{{Name: "fetch", Schema: id, Required: []string{"id"}}, {Name: "get_lineage", Schema: id, Required: []string{"id"}}})
	if got, valid, _ := c.writtenCall(`{"id":"mrn://asset/table/postgresql/tools.public.loans"}`, "search"); !valid || got.Name != "fetch" {
		t.Errorf("ran %q, %v", got.Name, valid)
	}
	if _, valid, written := c.writtenCall(`{"id":"loans"}`, "search"); valid || !written {
		t.Error("an id that is not an MRN is not clearly a fetch")
	}
}

// An answer sent back for its query and given again reads as it was first written, to the person, however the model answers the check. One that changed is read as it is now.
func TestAnAnswerStoodByReadsAsItWasFirstWritten(t *testing.T) {
	const augustQuery = "SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-01' AND lent_on <= '2026-09-01'"
	const wide = "How many loans were made in August 2026?"
	for name, tc := range map[string]struct{ first, second, want string }{
		"it says the query was right": {"There were **120** loans in August.", "I checked and the statement is correct. The count is **120**.", "There were **120** loans in August."},
		"it argues with the check":    {"August had 120 loans.", "Nothing needs changing: the filter already ends where it should, so the answer remains 120.", "August had 120 loans."},
		"it adds what is counted too": {"There were **120** loans in August.", "There were **120** loans, and that takes in the 1st of September.", "There were **120** loans, and that takes in the 1st of September."},
		"it takes the figure back":    {"There were **120** loans in August.", "I could not tell August from 1 September here.", "I could not tell August from 1 September here."},
		"it keeps only part of it":    {"There were **120** loans in **August**.", "120, though that includes 1 September.", "120, though that includes 1 September."},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{},
				calls(call("q1", "query_data", queryIn{Source: "tools", Statement: augustQuery})), answer(tc.first), answer(tc.second))
			h.api.mcp = queryServer(resultOf("| n |", "| --- |", "| 120 |"))
			e, _, replies := ask(t, h, "", wide)
			if !slices.Equal(replies, []string{tc.want}) {
				t.Fatalf("replies = %q", replies)
			}
			var streamed string
			for i, n := range e.list {
				if m, ok := e.data[i].(map[string]string); ok && n == "text" {
					streamed += m["text"]
				} else if n == "retract" {
					streamed = ""
				}
			}
			if streamed != tc.want {
				t.Errorf("streamed %q", streamed)
			}
		})
	}
}

// What a model writes beside a change stays, except its own working with an id in it.
func TestWorkingWithAnIDBesideAChangeIsNotShown(t *testing.T) {
	const id = "0c5a0b0e-8f0a-4d5e-9b61-2f6f0d0c7a11"
	for name, tc := range map[string]struct {
		asked, text string
		shown       bool
	}{
		"an id to use":            {"Mark invoices as finance", "OK the asset is " + id + ", now call the tag operation.", false},
		"an MRN to use":           {"Mark invoices as finance", "Resolved mrn://asset/postgres/table/invoices so go ahead.", false},
		"an id the person gave":   {"Mark " + id + " as finance", "This tags " + id + " as finance.", true},
		"an answer to the person": {"Who owns invoices? And mark it as finance", "**Ana** owns invoices.", true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, &llm.Reply{Text: tc.text, Stop: llm.StopToolUse, Calls: []llm.ToolCall{
				call("c1", toolCallAPI, map[string]any{"operation": "postAssetsTagsID", "path_params": map[string]string{"id": id}, "body": map[string]string{"tag": "finance"}})}})
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, "", tc.asked, nil, e); err != nil {
				t.Fatal(err)
			}
			pendingAction(t, e)
			if got := replies(t, h, e); (len(got) == 1) != tc.shown {
				t.Errorf("replies = %q", got)
			}
		})
	}
}
