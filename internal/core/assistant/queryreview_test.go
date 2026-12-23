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

// gpt-oss said that no table holds medicine sales, with the table that has them among those it had listed: it is given every table with its columns, beside the search that found nothing and again if it still says so.
func TestAModelThatFindsNoTableIsGivenThemAll(t *testing.T) {
	h := dataHarness(t,
		calls(call("s1", "search", filteredSearchIn{Query: "tool income"})),
		answer("No table in the catalogue holds that."),
		answer("No table in the catalogue holds that."),
	)
	h.api.get = map[string]string{
		"/api/v1/query/sources":              `{"sources":[{"name":"tools"}],"total":1}`,
		"/api/v1/query/sources/tools/tables": `[{"asset_id":"l1","name":"loans","schema":"public"}]`,
		"/api/v1/assets/l1":                  assetJSON(t, "l1", "loans", "", "", []map[string]any{{"column_name": "deposit", "data_type": "numeric"}}),
	}
	_, _, replies := ask(t, h, "", "How much income did we take from tools last year?")
	if len(replies) != 1 || len(h.model.Turns) != 4 {
		t.Fatalf("replies = %q after %d turns", replies, len(h.model.Turns))
	}
	for i, told := range []string{h.model.Turns[1].Results[0].Content, h.model.Turns[2].Text} {
		if !strings.Contains(told, "- public.loans in source tools: ") || !strings.Contains(told, "deposit") {
			t.Errorf("told %d: %q", i, told)
		}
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
