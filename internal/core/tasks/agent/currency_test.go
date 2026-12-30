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

// The amounts are delivered as written either way: guessed is set where the result has to say that nothing names their currency.
func TestACurrencyNothingNamesIsSaidToBeAGuess(t *testing.T) {
	for _, c := range []struct {
		name, goal, statement, column string
		more                          []any
		trigger, summary              string
		guessed                       bool
	}{
		{name: "a dollar sign", summary: "The pickup was billed at ${{n}}.", guessed: true},
		{name: "in bold", summary: "Billed: **£{{n}}** so far", guessed: true},
		{name: "a code after it", summary: "It came to {{n}} EUR in all.", guessed: true},
		{name: "a code before it", summary: "It came to USD {{n}}.", guessed: true},
		{name: "a word", summary: "They owe {{n}} dollars.", guessed: true},
		{name: "further off", summary: "That is {{n}} fewer dollars than before", guessed: true},
		{name: "as a unit", summary: "Total billed (£): {{n}}", guessed: true},
		{name: "US dollars", summary: "US${{n}} is open", guessed: true},
		{name: "the model's own column", statement: "SELECT sum(billed) AS total_usd FROM pickups", column: "total_usd", summary: "${{n}} billed", guessed: true},
		{name: "a sign the statement writes", statement: "SELECT sum(billed) AS n, '$' FROM pickups", column: "n", more: []any{"$"}, summary: "${{n}} billed", guessed: true},
		{name: "another currency named", goal: "Give the bill in euros", summary: "It is ${{n}}", guessed: true},

		{name: "named by the person", goal: "Say what each client owes in pounds", summary: "£{{n}} is owed"},
		{name: "named by a sign", goal: "Tell me when a bill is over $50", summary: "${{n}} is over $50"},
		{name: "named by the column", statement: "SELECT amount_usd FROM bills", column: "amount_usd", summary: "${{n}} billed"},
		{name: "named by a column of all", statement: "SELECT * FROM bills LIMIT 1", column: "totalGbp", summary: "£{{n}} billed"},
		{name: "named by the data", more: []any{"EUR"}, summary: "€{{n}} billed"},
		{name: "named by what started it", trigger: `{"client":"Quay","currency":"GBP"}`, summary: "£{{n}} billed"},
		{name: "named by the words of a column", statement: "SELECT amount_pounds FROM bills", column: "amount_pounds", summary: "£{{n}} billed"},
		{name: "named in German", goal: "Umsatz in Dollar", summary: "{{n}} Dollar Umsatz"},
		{name: "a weight", goal: "How many pounds does each load weigh", summary: "{{n}} pounds on average"},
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
		out := runOn(context.Background(), model, billed(c.column, c.more...), &recorder{}, cfg)
		if out.Failure != nil {
			t.Errorf("%s: %v", c.name, out.Failure)
			continue
		}
		want := strings.ReplaceAll(c.summary, "{{n}}", "96.71")
		if c.guessed {
			want += "\n\n" + guessedCurrency
		}
		if out.Result.Summary != want {
			t.Errorf("%s: %q, want %q", c.name, out.Result.Summary, want)
		}
	}
}

func TestMoneyOfAGuessedCurrencyHasTwoDecimals(t *testing.T) {
	backend := &fakeBackend{queryFn: func(string, string) (*QueryData, error) {
		return &QueryData{QueryID: "00000000-0000-0000-0000-000000000001", Columns: []QueryColumn{{Name: "billed", Type: "numeric"}}, Rows: [][]any{{1577.2}}}, nil
	}}
	model := &llmtest.Scripted{Replies: []any{calls(query("c1", "SELECT billed FROM pickups")), calls(submitCall("c2", "Billed ${{n}}", figure("n", "q1", 1, "billed")))}}
	out := runOn(context.Background(), model, backend, &recorder{}, testConfig())
	if out.Failure != nil || out.Result.Summary != "Billed $1577.20\n\n"+guessedCurrency {
		t.Errorf("%+v %v", out.Result, out.Failure)
	}
}
