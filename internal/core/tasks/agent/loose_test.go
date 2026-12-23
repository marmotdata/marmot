package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// Three refusals in a row for a label's length and empty fields lost a result whose count was right.
func TestAResultIsNotRefusedForItsForm(t *testing.T) {
	long := strings.Repeat("orders of the shop ", 20)
	for name, raw := range map[string]string{
		"a label too long":       `{"outcome":"completed","summary":"{{n}} orders","figures":[{"id":"n","label":"` + long + `","query":"q1","row":1,"column":"orders"}]}`,
		"no label":               `{"outcome":"completed","summary":"{{n}} orders","figures":[{"id":"n","query":"q1","row":1,"column":"orders"}]}`,
		"empty optional fields":  `{"outcome":"Completed","summary":"{{n}} orders","figures":[{"id":"n","label":"","query":"q1","row":1,"column":"orders","decimals":""}],"tables":null}`,
		"an entry left empty":    `{"outcome":"completed","summary":"{{n}} orders","figures":[{"id":"n","label":"n","query":"q1","row":1,"column":"orders"},{"id":"owner","label":"Owner","query":"","row":0,"column":""}],"tables":[{"id":"t","query":""}]}`,
		"a row in quotes":        `{"outcome":"completed","summary":"{{n}} orders","figures":[{"id":"n","label":"n","query":"q1","row":"1","column":"orders"}]}`,
		"one figure, no list":    `{"outcome":"completed","summary":"{{n}} orders","figures":{"id":"n","label":"n","query":"q1","row":1,"column":"orders"}}`,
		"figures by id":          `{"outcome":"completed","summary":"{{n}} orders","figures":{"n":{"label":"n","query":"q1","row":1,"column":"orders"}}}`,
		"figures as text":        `{"outcome":"completed","summary":"{{n}} orders","figures":"[{\"id\":\"n\",\"label\":\"n\",\"query\":\"q1\",\"row\":1,\"column\":\"orders\"}]"}`,
		"an id with other signs": `{"outcome":"completed","summary":"{{Order-Count}} orders","figures":[{"id":"Order-Count","label":"n","query":"q1","row":1,"column":"orders"}]}`,
		"decimals out of range":  `{"outcome":"completed","summary":"{{n}} orders","figures":[{"id":"n","label":"n","query":"q1","row":1,"column":"orders","decimals":9}]}`,
	} {
		res, rej := buildResult(json.RawMessage(raw), testQueries(), newAllowedNumbers())
		if rej != nil {
			t.Errorf("%s: %v", name, rej)
			continue
		}
		if res.Summary != "1284 orders" || len(res.Figures) != 1 || res.Figures[0].Label == "" || len(res.Tables) != 0 {
			t.Errorf("%s: %+v", name, res)
		}
	}
}

// What a figure points at is not form: nothing here is filled in, however plain the answer looks.
func TestAFigureThatPointsNowhereIsStillRefused(t *testing.T) {
	for name, fig := range map[string]string{
		"no query":  `{"id":"n","label":"n","row":1,"column":"orders"}`,
		"no row":    `{"id":"n","label":"n","query":"q1","column":"orders"}`,
		"no column": `{"id":"n","label":"n","query":"q1","row":1}`,
		"nothing":   `{"id":"n","label":"n","query":"","row":0,"column":""}`,
	} {
		if _, rej := buildResult(json.RawMessage(`{"outcome":"completed","summary":"{{n}} orders","figures":[`+fig+`]}`), testQueries(), newAllowedNumbers()); rej == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, rej := buildResult(json.RawMessage(`{"outcome":"completed","summary":"{{n}} orders","figures":[{"id":"n","label":"`+strings.Repeat("x ", 70)+`400 rows","query":"q1","row":1,"column":"orders"}]}`), testQueries(), newAllowedNumbers()); rej == nil {
		t.Error("a number in a long label was accepted")
	}
}

func TestARefusalNamesEveryFaultAtOnceAndTheRightShape(t *testing.T) {
	model := &llmtest.Scripted{Replies: []any{
		calls(call("c1", toolRunQuery, map[string]any{"source": "warehouse", "statement": "SELECT 1"})),
		calls(call("c2", toolSubmitResult, map[string]any{"outcome": "done", "summary": "{{a}} of {{b}}, 77 in all", "figures": []any{
			map[string]any{"id": "a", "label": "a", "query": "q1", "row": 9, "column": "nope"}, map[string]any{"id": "b", "label": "b", "query": "q7", "row": 1, "column": "x"},
		}})),
		calls(submitCall("c3", "Nothing to say.")),
	}}
	if out := runOn(t.Context(), model, &fakeBackend{}, &recorder{}, testConfig()); out.Failure != nil {
		t.Fatal(out.Failure)
	}
	got := resultText(model.Turns[2], 0)
	for _, want := range []string{"outcome must be", "row 9 of q1", `column "nope"`, `query "q7"`, "(77)", "The queries to cite are q1 with", `"query":"q1","row":1`} {
		if !strings.Contains(got, want) {
			t.Errorf("the refusal does not say %q: %s", want, got)
		}
	}
}

// A model that writes its result out rather than handing it in still made one, and it is checked like any other.
func TestAResultWrittenAsTextIsRead(t *testing.T) {
	text := func(s string) *llm.Reply { return &llm.Reply{Text: s, Stop: llm.StopEnd} }
	model := &llmtest.Scripted{Replies: []any{
		text(`{"outcome":"completed","summary":"There are 99 orders."}`),
		text("```json\n{\"outcome\":\"completed\",\"summary\":\"There are orders.\"}\n```"),
	}}
	out := runOn(t.Context(), model, &fakeBackend{}, &recorder{}, testConfig())
	if out.Failure != nil || out.Result.Summary != "There are orders." {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(model.Turns[1].Text, "(99)") {
		t.Errorf("the refusal comes back as text: %+v", model.Turns[1])
	}
}
