package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// rowsOf is a query_data result a test wrote, as rows.
func rowsOf(text string) *queryResult {
	q, _ := readResult(text)
	return q
}

func TestAQueryResultBecomesACard(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Query result: 7 row(s), truncated at the row limit\n\n| name | note |\n| --- | --- |\n")
	for i := range 7 {
		fmt.Fprintf(&b, "| cart%d | a \\| b |\n", i)
	}
	b.WriteString("\n## What the catalog says about the tables read\n\n- **carts** (Table)\n")
	q, ok := readResult(b.String())
	if !ok {
		t.Fatal("not read")
	}
	card := q.card("shop", "SELECT name, note FROM carts")
	if card.RowCount != 7 || !card.Truncated || card.Source != "shop" || len(card.Rows) != cardRows {
		t.Fatalf("card = %+v", card)
	}
	if strings.Join(card.Columns, ",") != "name,note" || card.Rows[0][0] != "cart0" || card.Rows[0][1] != "a | b" {
		t.Errorf("cells = %q %q", card.Columns, card.Rows[0])
	}
	if _, ok := readResult("Access denied: you may not read carts"); ok {
		t.Error("a refusal was read as a result")
	}
	if q, ok := readResult("# Query result: 0 row(s)\n\n| n |\n| --- |\n"); !ok || q.card("shop", "x").RowCount != 0 || len(q.card("shop", "x").Rows) != 0 {
		t.Errorf("empty = %+v %v", q, ok)
	}
}

// The local model ran its count before it answered, and the card came first: it now follows the sentence that reads it.
func TestAQueryCardFollowsTheAnswer(t *testing.T) {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "# Query result: 1 row(s)\n\n| closed_carts |\n| --- |\n| 75 |\n"}}}, nil, nil
		})
	h := newHarness(t, PlanLimits{},
		calls(call("c1", "query_data", queryIn{Source: "shop", Statement: "SELECT count(*) AS closed_carts FROM carts WHERE status = 'closed'"})),
		answer("There are **75** closed carts."),
	)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "How many closed carts are there?", nil, e); err != nil {
		t.Fatal(err)
	}
	var roles []string
	for i, name := range e.list {
		if m, ok := e.data[i].(*Message); ok && name == "message" && m.Role != "step" {
			roles = append(roles, m.Role)
		}
	}
	if strings.Join(roles, ",") != "user,assistant,query" {
		t.Fatalf("roles = %v", roles)
	}
}

// The model may say how a single value is shown, such as money in USD; anything the card does not know is dropped, and the catalog never sees either field.
func TestTheModelSaysHowTheFigureIsShown(t *testing.T) {
	for _, c := range []struct {
		input, format, unit string
	}{
		{`{"statement":"x","format":"currency","unit":"USD"}`, "currency", "USD"},
		{`{"statement":"x","format":"percent"}`, "percent", ""},
		{`{"statement":"x","format":"duration","unit":"ms"}`, "duration", "ms"},
		{`{"statement":"x","format":"number","unit":"%"}`, "number", "%"},
		{`{"statement":"x","format":"sparkles","unit":"USD"}`, "", "USD"},
		{`{"statement":"x","format":"Currency"}`, "", ""},
		{`{"statement":"x","format":7,"unit":["USD"]}`, "", ""},
		{`{"statement":"x","format":"currency","unit":"<b>USD</b>"}`, "currency", ""},
		{`{"statement":"x","format":"currency","unit":"US dollars"}`, "currency", ""},
		{`{"statement":"x"}`, "", ""},
		{`not json`, "", ""},
	} {
		if f, u := cardFormat(json.RawMessage(c.input)); f != c.format || u != c.unit {
			t.Errorf("%s: format %q unit %q, want %q %q", c.input, f, u, c.format, c.unit)
		}
	}

	got := string(withoutCardFormat(json.RawMessage(`{"source":"s","statement":"x","format":"currency","unit":"USD"}`)))
	if got != `{"source":"s","statement":"x"}` {
		t.Errorf("catalog input = %s", got)
	}
	if got := string(withoutCardFormat(json.RawMessage(`{"statement":"x"}`))); got != `{"statement":"x"}` {
		t.Errorf("unchanged input = %s", got)
	}

	cat := &catalog{tools: []*mcpsdk.Tool{
		{Name: "query_data", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"statement": map[string]any{"type": "string"}}}},
		{Name: "search", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}},
	}}
	defs := catalogDefs(cat)
	if defs[0].Schema["format"] == nil || defs[0].Schema["unit"] == nil || defs[0].Schema["statement"] == nil {
		t.Errorf("query_data schema = %v", defs[0].Schema)
	}
	if defs[1].Schema["format"] != nil {
		t.Errorf("search schema = %v", defs[1].Schema)
	}
}

// A query_data call with a format reaches the catalog without it, whose schema refuses fields it does not know, and the card carries it.
func TestAQueryCardCarriesTheFormat(t *testing.T) {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "# Query result: 1 row(s)\n\n| usage_usd |\n| --- |\n| 1841.9391 |\n"}}}, nil, nil
		})
	type formattedIn struct {
		Source    string `json:"source"`
		Statement string `json:"statement"`
		Format    string `json:"format"`
		Unit      string `json:"unit"`
	}
	h := newHarness(t, PlanLimits{},
		calls(call("c1", "query_data", formattedIn{Source: "costs", Statement: "SELECT sum(amount_usd) AS usage_usd FROM aws_daily", Format: "currency", Unit: "USD"})),
		answer("AWS usage came to **$1,841.94**."),
	)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "What's our AWS spend?", nil, e); err != nil {
		t.Fatal(err)
	}
	var card *QueryCard
	for i, name := range e.list {
		if m, ok := e.data[i].(*Message); ok && name == "message" && m.Role == "query" {
			if err := json.Unmarshal(m.Body, &card); err != nil {
				t.Fatal(err)
			}
		}
	}
	if card == nil || card.Format != "currency" || card.Unit != "USD" || card.Rows[0][0] != "1841.9391" {
		t.Fatalf("card = %+v", card)
	}
}

// gpt-oss told the person their spend was 929.3999999999999 USD, as the query result had it. A column named as money reads to the cent, as the card shows it.
func TestFiguresReachTheModelAsTheirValues(t *testing.T) {
	in := "# Query result: 3 row(s)\n\n| service | spend | noise | big | id |\n| --- | --- | --- | --- | --- |\n" +
		"| EC2 | 929.3999999999999 | 1.9984014443252818e-14 | 1.5e+06 | 123e4567 |\n" +
		"| S3 | 34.199999999999996 | -6.748300058201373e-06 | 2026-11-30 | 77 |\n" +
		"| RDS \\| Aurora | 0.86 | 0.123456789012345 | 12.5 | v1.2.3 |\n" +
		"\n## What the catalog says about the tables read\n\n- **aws_daily**: rounds 0.1234567891 · `mrn://table/clickhouse/costs.aws_daily`\n"
	want := "# Query result: 3 row(s)\n\n| service | spend | noise | big | id |\n| --- | --- | --- | --- | --- |\n" +
		"| EC2 | 929.40 | 0 | 1500000 | 123e4567 |\n" +
		"| S3 | 34.20 | -0.0000067483 | 2026-11-30 | 77 |\n" +
		"| RDS \\| Aurora | 0.86 | 0.123457 | 12.5 | v1.2.3 |\n" +
		"\n## What the catalog says about the tables read\n\n- **aws_daily**: rounds 0.1234567891 · `mrn://table/clickhouse/costs.aws_daily`\n"
	if got := rowsOf(in).text(cardDisplay{}); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

// Credits netted off against usage leave a residue that is noise beside the rest of its column, though not under 1e-9 itself; a single value is judged against itself, and whole numbers stay exact.
func TestNoiseIsJudgedAgainstItsColumn(t *testing.T) {
	in := "# Query result: 2 row(s)\n\n| service | total | id |\n| --- | --- | --- |\n" +
		"| EC2 | 184900.25 | 12345678901234567890 |\n" +
		"| S3 | -0.0000671 | 3 |\n"
	want := "# Query result: 2 row(s)\n\n| service | total | id |\n| --- | --- | --- |\n" +
		"| EC2 | 184900.25 | 12345678901234567890 |\n" +
		"| S3 | 0 | 3 |\n"
	if got := rowsOf(in).text(cardDisplay{}); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
	single := "# Query result: 1 row(s)\n\n**daily_spend**: 30.979999999999997\n\n| daily_spend |\n| --- |\n| 30.979999999999997 |\n"
	if got := rowsOf(single).text(cardDisplay{}); got != "# Query result: 1 row(s)\n\n**daily_spend**: 30.98\n\n| daily_spend |\n| --- |\n| 30.98 |\n" {
		t.Errorf("text = %q", got)
	}
}

// The model and the card round a figure by one rule, held by the cases both test against.
func TestFiguresRoundAsTheCardRoundsThem(t *testing.T) {
	raw, err := os.ReadFile("testdata/figures.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Cases []struct {
			Raw   string  `json:"raw"`
			Scale float64 `json:"scale"`
			Value string  `json:"value"`
		} `json:"cases"`
		Money []struct {
			Raw   string `json:"raw"`
			Value string `json:"value"`
		} `json:"money"`
		Currencies []string `json:"currencies"`
		Units      []struct {
			Unit     string `json:"unit"`
			Currency bool   `json:"currency"`
		} `json:"units"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range spec.Cases {
		if got := figure(c.Raw, c.Scale); got != c.Value {
			t.Errorf("figure(%q, %g) = %q, want %q", c.Raw, c.Scale, got, c.Value)
		}
	}
	if len(spec.Money) == 0 || len(spec.Units) == 0 {
		t.Fatal("no money or units cases")
	}
	for _, c := range spec.Money {
		if got := moneyFigure(c.Raw); got != c.Value {
			t.Errorf("moneyFigure(%q) = %q, want %q", c.Raw, got, c.Value)
		}
	}
	if !slices.Equal(currencies, spec.Currencies) {
		t.Errorf("currencies = %v, want %v", currencies, spec.Currencies)
	}
	for _, c := range spec.Units {
		if got := isCurrency(c.Unit); got != c.Currency {
			t.Errorf("isCurrency(%q) = %v", c.Unit, got)
		}
	}
}

// Seen in use: a chart of spend with unit USD read "405.682 USD", and a card showed $141.34 where the model, reading 141.345, told $141.35. The value column is money when the model says currency, or gives a currency as its unit, and the model reads it to the cent.
func TestMoneyReachesTheModelToTheCent(t *testing.T) {
	result := "# Query result: 2 row(s)\n\n| service | total | n |\n| --- | --- | --- |\n| EC2 | 141.3449999 | 3 |\n| S3 | -9.69e-08 | 4 |\n"
	for _, d := range []cardDisplay{{value: "total", format: "currency"}, {value: "total", unit: "USD"}, {value: "total", format: "number", unit: "gbp"}} {
		want := "| EC2 | 141.34 | 3 |\n| S3 | 0.00 | 4 |\n"
		if got := rowsOf(result).text(d); !strings.HasSuffix(got, want) {
			t.Errorf("%+v: text = %q", d, got)
		}
	}
	// A measure is not money, nor is a value the model said is something else, nor a column the format is not for
	for _, d := range []cardDisplay{{value: "total", format: "number", unit: "min"}, {value: "total", format: "percent", unit: "USD"}, {value: "service", format: "currency"}} {
		if got := rowsOf(result).text(d); !strings.HasSuffix(got, "| EC2 | 141.345 | 3 |\n| S3 | 0 | 4 |\n") {
			t.Errorf("%+v: text = %q", d, got)
		}
	}
	single := "# Query result: 1 row(s)\n\n**total**: 405.682\n\n| total |\n| --- |\n| 405.682 |\n"
	if got := rowsOf(single).text((&QueryCard{Columns: []string{"total"}, Unit: "USD"}).display()); got != "# Query result: 1 row(s)\n\n**total**: 405.68\n\n| total |\n| --- |\n| 405.68 |\n" {
		t.Errorf("text = %q", got)
	}
}

// A query runs as the model wrote it, whatever its table is called or what it counts or averages: a count of every row of a history table, a distinct count of a daily one and an average over daily rows are each the right query for some catalogue, and the table's description, not its name, says which.
func TestCountsAndAveragesRunAsWritten(t *testing.T) {
	for question, statement := range map[string]string{
		"How many orders have we ever taken?":                       "SELECT count(*) FROM shop.order_history",
		"How many users does Acme Cloud have?":                      "SELECT count(DISTINCT user_id) FROM product.users_daily",
		"What is the average daily session length of active users?": "SELECT avg(session_minutes) FROM product.daily_active_users",
		"What was the average daily LLM cost?":                      "SELECT avg(cost_usd) FROM costs.llm_daily",
	} {
		var ran []string
		server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
		mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
			func(_ context.Context, _ *mcpsdk.CallToolRequest, in queryIn) (*mcpsdk.CallToolResult, any, error) {
				ran = append(ran, in.Statement)
				return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "# Query result: 1 row(s)\n\n| n |\n| --- |\n| 42 |\n"}}}, nil, nil
			})
		h := newHarness(t, PlanLimits{}, calls(call("q1", "query_data", queryIn{Source: "db", Statement: statement})), answer("It is **42**."))
		h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
		if err := h.svc.Send(t.Context(), h.alice, "", question, nil, &events{}); err != nil {
			t.Fatal(err)
		}
		if len(ran) != 1 || ran[0] != statement || len(h.model.Turns) != 2 || h.model.Turns[1].Results[0].IsError {
			t.Errorf("%q: ran %q, turns %+v", statement, ran, h.model.Turns)
		}
	}
}

// A query that found nothing is hidden only under a later one that found rows: alone, or after them, it is the answer
func TestAnEmptyCardIsHiddenUnderALaterAnswer(t *testing.T) {
	empty := &QueryCard{Statement: "today"}
	latest := &QueryCard{Statement: "latest", RowCount: 1}
	again := &QueryCard{Statement: "again"}
	for _, tc := range []struct {
		in, want []*QueryCard
	}{
		{[]*QueryCard{empty, latest}, []*QueryCard{latest}},
		{[]*QueryCard{empty}, []*QueryCard{empty}},
		{[]*QueryCard{latest, again}, []*QueryCard{latest, again}},
		{[]*QueryCard{empty, again, latest}, []*QueryCard{latest}},
	} {
		if got := shownCards(tc.in, ""); !slices.Equal(got, tc.want) || slices.ContainsFunc(got, func(c *QueryCard) bool { return c.Superseded }) {
			t.Errorf("shownCards(%v) = %v", statements(tc.in), statements(got))
		}
	}
}

func statements(cards []*QueryCard) []string {
	var out []string
	for _, c := range cards {
		out = append(out, c.Statement)
	}
	return out
}

// Seen in use: a turn ran a query over every record type, then again over Usage alone, and drew its chart from the first while its answer read the second. The card the answer rests on is the one whose figures it gives, or the last; an earlier one it gives nothing of folds, and one it also gives figures of stays.
func TestTheCardTheAnswerRestsOnIsShownAndTheRestFold(t *testing.T) {
	all := &QueryCard{Statement: "all types", RowCount: 30, read: []float64{-9.69e-08, 0, 1.265e-07}}
	usage := &QueryCard{Statement: "usage", RowCount: 30, read: []float64{33.21, 51.93, 1064.82}}
	check := &QueryCard{Statement: "latest day", RowCount: 1, read: []float64{2026, 12, 10}}
	folded := func(cards []*QueryCard) []string {
		var out []string
		for _, c := range cards {
			if c.Superseded {
				out = append(out, c.Statement)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		cards  []*QueryCard
		answer string
		want   []string
	}{
		{"run again with a filter", []*QueryCard{all, usage}, "Daily spend ranged from **$33.21** to **$51.93**.", []string{"all types"}},
		{"the answer reads the first", []*QueryCard{usage, check}, "Spend came to **$1,064.82** up to 10 December 2026.", []string{"latest day"}},
		{"no figures, the last", []*QueryCard{usage, all}, "Spend rose through the month.", []string{"usage"}},
		{"both read", []*QueryCard{usage, &QueryCard{Statement: "last month", RowCount: 1, read: []float64{934.83}}}, "**$1,064.82**, up from $934.83.", nil},
		// Qwen: a figure both hold, such as $0.00 for a small service, keeps no earlier card
		{"a figure both hold", []*QueryCard{&QueryCard{Statement: "all types, zero", RowCount: 23, read: []float64{0, 7.78}}, &QueryCard{Statement: "usage, zero", RowCount: 23, read: []float64{473.07, 211.22, 0}}}, "Spend was **$473.07**, with several at $0.00.", []string{"all types, zero"}},
	} {
		for _, c := range tc.cards {
			c.Superseded = false
		}
		if got := folded(shownCards(tc.cards, tc.answer)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: folded %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAColumnOfDaysIsWrittenAsDays(t *testing.T) {
	table := func(rows ...string) string {
		return "# Query result: 2 row(s)\n\n| week | n |\n| --- | --- |\n" + strings.Join(rows, "\n") + "\n\n## Notes\n\n2026-09-28T01:00:00+01:00 stays."
	}
	for name, c := range map[string]struct{ in, want string }{
		"weeks from UTC, read in summer and winter": {
			table("| 2026-09-28T01:00:00+01:00 | 37 |", "| 2026-10-26T00:00:00Z | 65 |"),
			table("| 2026-09-28 | 37 |", "| 2026-10-26 | 65 |"),
		},
		"one of them a time": {
			table("| 2026-09-28T01:00:00+01:00 | 37 |", "| 2026-10-26T09:30:00Z | 65 |"),
			table("| 2026-09-28T01:00:00+01:00 | 37 |", "| 2026-10-26T09:30:00Z | 65 |"),
		},
		"already midnight as written": {
			table("| 2026-11-02T00:00:00Z | 65 |", "| 2026-11-09T00:00:00Z | 65 |"),
			table("| 2026-11-02T00:00:00Z | 65 |", "| 2026-11-09T00:00:00Z | 65 |"),
		},
		"the same moment in a column of times": {
			table("| 2026-09-28T01:00:00+01:00 | 2026-09-28T01:00:00+01:00 |", "| 2026-10-26T09:30:00Z | 2026-10-26T00:00:00Z |"),
			table("| 2026-09-28T01:00:00+01:00 | 2026-09-28 |", "| 2026-10-26T09:30:00Z | 2026-10-26 |"),
		},
		"no rows": {table(), table()},
	} {
		q := rowsOf(c.in)
		q.wholeDays()
		if got := q.text(cardDisplay{}); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}
