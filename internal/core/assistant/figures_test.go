package assistant

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A figure given to the cent, or with a k or M after it, must be a number read, at the precision it is written to; a rounder figure, a percentage or a count is not held to it.
func TestUngroundedFigures(t *testing.T) {
	read := numbersIn("| EC2 - Other | 8.59 |\n| S3 | 0.00 |\nThe total, 1064.82, and the largest, 470.14. It folds the 14 smallest into one bar, of 290.59 in all.")
	for _, c := range []struct {
		answer string
		want   []string
	}{
		{"Spend was **$8.59 K**, led by EC2 - Other at $8.59 K.", []string{"$8.59 K", "$8.59 K"}},
		{"Spend was **$1,064.82**, led by EC2 at **$470.14**; the rest came to $290.59.", nil},
		{"The rest came to $236.00.", []string{"$236.00"}},
		{"About $1.1k in all, EC2 near $470, 44% of it, over 23 services.", nil},
		{"It ranged from 33.2 K to 52 K.", []string{"33.2 K", "52 K"}},
		{"It rose from **$8.59\u202fM** to $1,064.82\u00a0K.", []string{"$8.59\u202fM", "$1,064.82\u00a0K"}},
		{"Spend was 8.59 USD.", nil},
		{"Spend was 8.60 USD.", []string{"8.60 USD"}},
		// Worked out from two figures the answer gives that are read
		{"It rose from $470.14 to $1,064.82, by $594.68.", nil},
		{"It rose from $470.14 to $1,064.82, by $594.69.", []string{"$594.69"}},
		// A currency the cards do not show
		{"Spend was **£1,064.82**, about €470.", []string{"£1,064.82", "€470"}},
	} {
		if got := (&evidence{numbers: read}).invented(c.answer, false, []string{"USD"}); !slices.Equal(got, c.want) {
			t.Errorf("%q: ungrounded = %q, want %q", c.answer, got, c.want)
		}
	}
}

// Seen in use: gpt-oss read days of $33 to $52 and wrote that spend "ranged from $33.2 K to $52 K". An answer from the data whose figures no result holds is asked for again once, what streamed of it goes, and only the second answer is kept.
func TestAnAnswerWithFiguresNothingHoldsIsAskedForAgain(t *testing.T) {
	text := "# Query result: 2 row(s)\n\n| service | spend_usd |\n| --- | --- |\n| EC2 - Other | 8.590000123 |\n| S3 | 1.265e-07 |\n"
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil, nil
		})
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "costs", Statement: "SELECT service, sum(amount_usd) AS spend_usd FROM aws_daily GROUP BY service"})),
		answer("Spend this month is **$8.59 K**, led by EC2 - Other."),
		answer("Spend this month is **$8.59**, led by EC2 - Other."),
	)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "What's our AWS spend this month, by service?", nil, e); err != nil {
		t.Fatal(err)
	}
	if len(h.model.Turns) != 3 || !strings.Contains(h.model.Turns[2].Text, "$8.59 K") {
		t.Fatalf("turns = %+v", h.model.Turns)
	}
	if got := replies(t, h, e); !slices.Equal(got, []string{"Spend this month is **$8.59**, led by EC2 - Other."}) {
		t.Errorf("replies = %q", got)
	}
	if !slices.Contains(e.list, "retract") {
		t.Errorf("the streamed answer was not dropped: %v", e.list)
	}
}

// A tag written out beside the answer once let a wrong figure past: gpt-oss read 3570.44 and gave it as 4 570.44.
func TestAWrongFigureBesideMarkupIsAskedForAgain(t *testing.T) {
	const table = "# Query result: 1 row(s)\n\n**amount_gbp**: 3570.44\n\n| amount_gbp |\n| --- |\n| 3570.44 |\n"
	const tag = "\n\n<show_items items=[{\"kind\":\"asset\",\"id\":\"mrn://asset/table/postgres/bills\"}] />"
	for name, last := range map[string]string{"put right": "", "with the tag again": tag} {
		h := readsHarness(t, "", table, "",
			calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT amount_gbp FROM works"})),
			answer("The second quarter billed **£4 570.44 less** than the first."+tag),
			answer("The second quarter billed **£3,570.44 less** than the first."+last),
		)
		_, _, got := ask(t, h, "", "How much less did we bill in the second quarter than in the first?")
		if len(h.model.Turns) != 3 || !strings.Contains(h.model.Turns[2].Text, "4 570.44") {
			t.Fatalf("%s: turns = %+v", name, h.model.Turns)
		}
		if want := "The second quarter billed **£3,570.44 less** than the first."; !slices.Equal(got, []string{want}) {
			t.Errorf("%s: replies = %q", name, got)
		}
	}
}

// Without cards that name a currency, any sign stands
func TestAnyCurrencyStandsWhenTheCardsNameNone(t *testing.T) {
	if got := (&evidence{numbers: []float64{8.59}}).invented("Spend was £8.59.", false, nil); got != nil {
		t.Errorf("ungrounded = %q", got)
	}
	card := &QueryCard{Columns: []string{"service", "total"}, Unit: "gbp"}
	// Seen in use: a sum of amount_usd named daily_spend, shown plainly, which gpt-oss gave as £26.71
	summed := &QueryCard{Columns: []string{"date", "daily_spend"}, Statement: "SELECT date, sum(amount_usd) AS daily_spend FROM costs GROUP BY date"}
	allUsers := &QueryCard{Columns: []string{"n"}, Statement: "SELECT count() AS n FROM all_users"}
	if card.currency() != "GBP" || (&QueryCard{Columns: []string{"spend_usd"}}).currency() != "USD" || (&QueryCard{Columns: []string{"total"}}).currency() != "" ||
		summed.currency() != "USD" || allUsers.currency() != "" {
		t.Error("currency")
	}
}

// The model is told the figure a result gives nearest one it got wrong, as the total it summed rows for
func TestAskedAgainWithTheNearestFigure(t *testing.T) {
	got := figuresAgain([]string{"$338.30 USD", "$8.59 K"}, []float64{338.31, 152.71, 8.59}).under("")
	if !strings.Contains(got, `"$338.30 USD" (the nearest a result gives is "338.31")`) || strings.Contains(got, `K" (the nearest`) {
		t.Errorf("figuresAgain = %q", got)
	}
}
