package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// billed answers every query with one amount and what else a case has beside it.
func billed(column string, more ...any) *fakeBackend {
	return &fakeBackend{queryFn: func(string, string) (*QueryData, error) {
		data := &QueryData{QueryID: "00000000-0000-0000-0000-000000000001", Columns: []QueryColumn{{Name: column, Type: "numeric"}}, Rows: [][]any{{96.71}}}
		for range more {
			data.Columns = append(data.Columns, QueryColumn{Name: "note", Type: "text"})
		}
		data.Rows[0] = append(data.Rows[0], more...)
		return data, nil
	}}
}

func TestACurrencyNothingNamesIsNotDelivered(t *testing.T) {
	for _, c := range []struct {
		name, goal, statement, column string
		more                          []any
		trigger, summary, want        string
	}{
		{name: "a dollar sign", summary: "The pickup was billed at ${{n}}.", want: "The pickup was billed at 96.71."},
		{name: "in bold", summary: "Billed: **£{{n}}** so far", want: "Billed: **96.71** so far"},
		{name: "a code after it", summary: "It came to {{n}} EUR in all.", want: "It came to 96.71 in all."},
		{name: "a code before it", summary: "It came to USD {{n}}.", want: "It came to 96.71."},
		{name: "a word", summary: "They owe {{n}} dollars.", want: "They owe 96.71."},
		{name: "further off", summary: "That is {{n}} fewer dollars than before", want: "That is 96.71 fewer than before"},
		{name: "as a unit", summary: "Total billed (£): {{n}}", want: "Total billed: 96.71"},
		{name: "US dollars", summary: "US${{n}} is open", want: "96.71 is open"},
		{name: "the model's own column", statement: "SELECT sum(billed) AS total_usd FROM pickups", column: "total_usd", summary: "${{n}} billed", want: "96.71 billed"},
		{name: "a sign the statement writes", statement: "SELECT sum(billed) AS n, '$' FROM pickups", column: "n", more: []any{"$"}, summary: "${{n}} billed", want: "96.71 billed"},
		{name: "another currency named", goal: "Give the bill in euros", summary: "It is ${{n}}", want: "It is 96.71"},

		{name: "named by the person", goal: "Say what each client owes in pounds", summary: "£{{n}} is owed", want: "£96.71 is owed"},
		{name: "named by a sign", goal: "Tell me when a bill is over $50", summary: "${{n}} is over $50", want: "$96.71 is over $50"},
		{name: "named by the column", statement: "SELECT amount_usd FROM bills", column: "amount_usd", summary: "${{n}} billed", want: "$96.71 billed"},
		{name: "named by a column of all", statement: "SELECT * FROM bills LIMIT 1", column: "totalGbp", summary: "£{{n}} billed", want: "£96.71 billed"},
		{name: "named by the data", more: []any{"EUR"}, summary: "€{{n}} billed", want: "€96.71 billed"},
		{name: "named by what started it", trigger: `{"client":"Quay","currency":"GBP"}`, summary: "£{{n}} billed", want: "£96.71 billed"},
		{name: "a weight", goal: "How many pounds does each load weigh", summary: "{{n}} pounds on average", want: "96.71 pounds on average"},
	} {
		cfg := testConfig()
		if c.goal != "" {
			cfg.Goal = c.goal
		}
		cfg.TriggerContext = c.trigger
		if c.statement == "" {
			c.statement, c.column = "SELECT billed FROM pickups", "billed"
		}
		model := &llmtest.Scripted{Replies: []any{
			calls(query("c1", c.statement)),
			calls(submitCall("c2", c.summary, figure("n", "q1", 1, c.column))),
		}}
		out := Run(context.Background(), model, billed(c.column, c.more...), &recorder{}, cfg)
		if out.Failure != nil {
			t.Errorf("%s: %v", c.name, out.Failure)
			continue
		}
		if out.Result.Summary != c.want {
			t.Errorf("%s: %q, want %q", c.name, out.Result.Summary, c.want)
		}
		if got := PlainText(out.Result, 0); strings.ReplaceAll(c.want, "**", "") != strings.ReplaceAll(got, "**", "") {
			t.Errorf("%s: the excerpt differs: %q", c.name, got)
		}
	}
}

func TestMoneyKeepsItsTwoDecimalsWithoutItsSign(t *testing.T) {
	backend := &fakeBackend{queryFn: func(string, string) (*QueryData, error) {
		return &QueryData{QueryID: "00000000-0000-0000-0000-000000000001", Columns: []QueryColumn{{Name: "billed", Type: "numeric"}}, Rows: [][]any{{1577.2}}}, nil
	}}
	model := &llmtest.Scripted{Replies: []any{calls(query("c1", "SELECT billed FROM pickups")), calls(submitCall("c2", "Billed ${{n}}", figure("n", "q1", 1, "billed")))}}
	out := Run(context.Background(), model, backend, &recorder{}, testConfig())
	if out.Failure != nil || out.Result.Summary != "Billed 1577.20" {
		t.Errorf("%+v %v", out.Result, out.Failure)
	}
}
