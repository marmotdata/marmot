package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func testQueries() map[string]*ranQuery {
	return map[string]*ranQuery{
		"q1": {
			handle: "q1", id: "11111111-1111-1111-1111-111111111111", source: "warehouse",
			statement: "SELECT count(*) AS orders, sum(total) AS revenue FROM orders_2024",
			columns:   []string{"orders", "revenue"},
			rows:      [][]any{{int64(1284), 90211.5}},
		},
		"q2": {
			handle: "q2", id: "22222222-2222-2222-2222-222222222222", source: "warehouse",
			statement: "SELECT region, count(*) AS orders FROM orders_2024 GROUP BY region",
			columns:   []string{"region", "orders"},
			rows:      [][]any{{"emea", int64(700)}, {"amer", int64(584)}},
		},
	}
}

func submit(t *testing.T, sub map[string]any, goal string) (*Result, *rejection) {
	t.Helper()
	if _, ok := sub["outcome"]; !ok {
		sub["outcome"] = OutcomeCompleted
	}
	raw, err := json.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	queries := testQueries()
	allowed := newAllowedNumbers(goal)
	for _, q := range queries {
		allowed.addIdentifiers(q.statement)
	}
	return buildResult(raw, queries, allowed)
}

func figure(id, query string, row int, column string) map[string]any {
	return map[string]any{"id": id, "label": "a value", "query": query, "row": row, "column": column}
}

func TestBuildResultTracesEveryValue(t *testing.T) {
	res, rej := submit(t, map[string]any{
		"summary": "There were {{orders}} orders worth {{revenue}}.\n\n{{table:by_region}}",
		"figures": []any{
			figure("orders", "q1", 1, "orders"),
			map[string]any{"id": "revenue", "label": "Revenue", "query": "q1", "row": 1, "column": "REVENUE", "decimals": 0},
		},
		"tables": []any{map[string]any{"id": "by_region", "title": "Orders by region", "query": "q2"}},
	}, "Report on orders")
	if rej != nil {
		t.Fatalf("rejected: %v", rej)
	}
	if !strings.Contains(res.Summary, "There were 1284 orders worth 90212.") {
		t.Errorf("summary = %q", res.Summary)
	}
	if !strings.Contains(res.Summary, "| emea | 700 |") {
		t.Errorf("summary has no table: %q", res.Summary)
	}
	if res.Template != "There were {{orders}} orders worth {{revenue}}.\n\n{{table:by_region}}" {
		t.Errorf("template = %q", res.Template)
	}
	if len(res.Figures) != 2 || len(res.Tables) != 1 {
		t.Fatalf("figures=%d tables=%d", len(res.Figures), len(res.Tables))
	}
	rev := res.Figures[1]
	if rev.QueryID != "11111111-1111-1111-1111-111111111111" || rev.Query != "q1" || rev.Row != 1 || rev.Column != "revenue" {
		t.Errorf("figure does not point at its cell: %+v", rev)
	}
	if rev.Value != 90211.5 || rev.Display != "90212" {
		t.Errorf("value = %v, display = %q", rev.Value, rev.Display)
	}
	if len(res.Queries) != 2 || res.Queries[0].Query != "q1" || res.Queries[0].Statement == "" || res.Queries[1].QueryID != "22222222-2222-2222-2222-222222222222" {
		t.Errorf("queries = %+v", res.Queries)
	}
}

func TestBuildResultListsOnlyCitedQueries(t *testing.T) {
	res, rej := submit(t, map[string]any{
		"summary": "Orders: {{orders}}",
		"figures": []any{figure("orders", "q1", 1, "orders")},
	}, "")
	if rej != nil {
		t.Fatalf("rejected: %v", rej)
	}
	if len(res.Queries) != 1 || res.Queries[0].Query != "q1" {
		t.Errorf("queries = %+v", res.Queries)
	}
}

func TestBuildResultRefuses(t *testing.T) {
	cases := []struct {
		name string
		sub  map[string]any
		goal string
		want string
	}{
		{
			name: "a summary too long to read at a glance",
			sub:  map[string]any{"summary": strings.Repeat("word ", 151)},
			want: "151 words",
		},
		{
			name: "a number the model wrote",
			sub:  map[string]any{"summary": "There were 1284 orders."},
			want: "1284",
		},
		{
			name: "a number next to a figure",
			sub: map[string]any{
				"summary": "{{orders}} orders, up 12% on last month.",
				"figures": []any{figure("orders", "q1", 1, "orders")},
			},
			want: "12",
		},
		{
			name: "a decimal number",
			sub:  map[string]any{"summary": "Revenue was 90,211.50."},
			want: "90,211.50",
		},
		{
			name: "full width digits",
			sub:  map[string]any{"summary": "There were １２８４ orders."},
			want: "１２８４",
		},
		{
			name: "a number in a figure label",
			sub: map[string]any{
				"summary": "{{orders}}",
				"figures": []any{map[string]any{"id": "orders", "label": "orders, 40 more than planned", "query": "q1", "row": 1, "column": "orders"}},
			},
			want: "label of figure orders",
		},
		{
			name: "a number in a table title",
			sub: map[string]any{
				"summary": "{{table:t}}",
				"tables":  []any{map[string]any{"id": "t", "title": "Top 5000 regions", "query": "q2"}},
			},
			want: "title of table t",
		},
		{
			name: "a number split by markup",
			sub:  map[string]any{"summary": "There were 1<b></b>2<i></i>84 orders."},
			goal: "use 1 and 2 and 84",
			want: "1284",
		},
		{
			name: "a number split by an invisible character",
			sub:  map[string]any{"summary": "There were 12\u200b84 orders."},
			goal: "use 12 and 84",
			want: "1284",
		},
		{
			name: "a query the run did not make",
			sub:  map[string]any{"summary": "{{x}}", "figures": []any{figure("x", "q9", 1, "orders")}},
			want: `cites query "q9"`,
		},
		{
			name: "a row that does not exist",
			sub:  map[string]any{"summary": "{{x}}", "figures": []any{figure("x", "q1", 2, "orders")}},
			want: "cites row 2 of q1",
		},
		{
			name: "row zero",
			sub:  map[string]any{"summary": "{{x}}", "figures": []any{figure("x", "q1", 0, "orders")}},
			want: "cites row 0",
		},
		{
			name: "a column that does not exist",
			sub:  map[string]any{"summary": "{{x}}", "figures": []any{figure("x", "q1", 1, "profit")}},
			want: `cites column "profit"`,
		},
		{
			name: "a placeholder with no figure",
			sub:  map[string]any{"summary": "Orders: {{orders}}"},
			want: "no figure has that id",
		},
		{
			// A column given by number is refused in the tool's own terms, not the decoder's
			name: "a column given by number",
			sub:  map[string]any{"summary": "{{x}}", "figures": []any{map[string]any{"id": "x", "label": "x", "query": "q1", "row": 1, "column": 2}}},
			want: `figures[0].column must be text, not number. Use the column's name`,
		},
		{
			// The id the model meant is named, so it can fix the placeholder in one more try
			name: "a placeholder with a prefix the figure does not have",
			sub:  map[string]any{"summary": "Sold {{figure_total_sales}}", "figures": []any{figure("total_sales", "q1", 1, "orders")}},
			want: "no figure has that id; your figures are: total_sales",
		},
		{
			name: "a placeholder with no table",
			sub:  map[string]any{"summary": "{{table:missing}}"},
			want: "no table has that id",
		},
		{
			name: "a malformed placeholder",
			sub:  map[string]any{"summary": "Orders: {{q1.orders}}"},
			want: "malformed placeholder",
		},
		{
			name: "an id used twice",
			sub: map[string]any{
				"summary": "{{x}}",
				"figures": []any{figure("x", "q1", 1, "orders"), figure("x", "q1", 1, "revenue")},
			},
			want: "used twice",
		},
		{
			name: "an empty summary",
			sub:  map[string]any{"summary": "   "},
			want: "summary",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, rej := submit(t, tc.sub, tc.goal)
			if rej == nil {
				t.Fatalf("accepted: %q", res.Summary)
			}
			if !strings.Contains(rej.Error(), tc.want) {
				t.Fatalf("rejection = %q, want it to contain %q", rej.Error(), tc.want)
			}
		})
	}
}

func TestBuildResultRefusesInvalidJSON(t *testing.T) {
	if _, rej := buildResult(json.RawMessage(`{"summary": `), testQueries(), newAllowedNumbers()); rej == nil {
		t.Fatal("accepted invalid JSON")
	}
}

func TestBuildResultAllowsWhatTheAuthorWrote(t *testing.T) {
	cases := []struct {
		name    string
		goal    string
		summary string
	}{
		{"a number from the task", "Report orders over 500 for the last 30 days", "Orders over 500 in the last 30 days are listed below."},
		{"a number from the task written with separators", "Flag accounts above 10000", "No account is above 10,000."},
		{"a list", "", "Findings:\n1. Orders are up.\n2. Revenue is flat.\n3) Nothing else."},
		{"short identifiers", "", "Query q1 covers Q3, using the p99 column and sha256 hashes."},
		{"a table name from a statement", "", "The figures come from orders_2024."},
		{"no numbers at all", "", "The task could not be completed: the orders table is not reachable."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, rej := submit(t, map[string]any{"summary": tc.summary}, tc.goal); rej != nil {
				t.Fatalf("rejected: %v", rej)
			}
		})
	}
}

func TestBuildResultDoesNotAllowBareNumbersFromIdentifiers(t *testing.T) {
	// orders_2024 is a known identifier; that does not make 2024 a number
	// the model may write.
	if res, rej := submit(t, map[string]any{"summary": "In 2024 orders grew."}, ""); rej == nil {
		t.Fatalf("accepted: %q", res.Summary)
	}
	// A long digit run glued to letters is not an identifier anyone gave.
	if res, rej := submit(t, map[string]any{"summary": "Revenue was usd90211."}, ""); rej == nil {
		t.Fatalf("accepted: %q", res.Summary)
	}
}

func TestBuildResultTakesLinksOutOfTheModelsText(t *testing.T) {
	res, rej := submit(t, map[string]any{
		"summary": "See [the report](https://evil.example/?q={{orders}}) and ![x](https://evil.example/p.png) or https://evil.example/a?b=c or www.evil.example/x <img src=x onerror=alert()> <a href='javascript:x'>here</a>.\n\n[ref]: https://evil.example",
		"figures": []any{figure("orders", "q1", 1, "orders")},
	}, "")
	if rej != nil {
		t.Fatalf("rejected: %v", rej)
	}
	for _, bad := range []string{"evil.example", "https://", "<img", "<a ", "javascript:", "](", "onerror"} {
		if strings.Contains(res.Summary, bad) || strings.Contains(res.Template, bad) {
			t.Errorf("result still contains %q:\nsummary: %s\ntemplate: %s", bad, res.Summary, res.Template)
		}
	}
	if !strings.Contains(res.Summary, "the report") || !strings.Contains(res.Summary, "here") {
		t.Errorf("link text was lost: %q", res.Summary)
	}
}

func TestDataValuesAreInertInTheSummary(t *testing.T) {
	queries := map[string]*ranQuery{
		"q1": {
			handle: "q1", id: "id-1", source: "s", statement: "SELECT note FROM t",
			columns: []string{"note"},
			rows: [][]any{
				{"[click](https://evil.example/x) ![i](https://evil.example/i.png) <script>alert()</script> **bold** {{orders}} | cell"},
			},
		},
	}
	raw := `{"outcome":"completed","summary":"Note: {{note}}\n\n{{table:t}}","figures":[{"id":"note","label":"note","query":"q1","row":1,"column":"note"}],"tables":[{"id":"t","query":"q1"}]}`
	res, rej := buildResult(json.RawMessage(raw), queries, newAllowedNumbers())
	if rej != nil {
		t.Fatalf("rejected: %v", rej)
	}
	for _, bad := range []string{"](https://", "<script>", "https://evil", " **bold**"} {
		if strings.Contains(res.Summary, bad) {
			t.Errorf("summary carries live markup %q: %s", bad, res.Summary)
		}
	}
	// The value is kept as data, untouched, for the reader to inspect.
	if got := res.Figures[0].Value.(string); !strings.Contains(got, "https://evil.example/x") {
		t.Errorf("figure value was altered: %q", got)
	}
	// A placeholder inside a data value is not filled in.
	if strings.Count(res.Summary, "orders") != 2 {
		t.Errorf("placeholder in data was expanded or lost: %s", res.Summary)
	}
}

func TestBuildResultBoundsTables(t *testing.T) {
	q := &ranQuery{handle: "q1", id: "id-1", columns: []string{"n"}}
	for i := 0; i < maxTableRows+10; i++ {
		q.rows = append(q.rows, []any{int64(i)})
	}
	res, rej := buildResult(json.RawMessage(`{"outcome":"completed","summary":"{{table:t}}","tables":[{"id":"t","query":"q1"}]}`), map[string]*ranQuery{"q1": q}, newAllowedNumbers())
	if rej != nil {
		t.Fatalf("rejected: %v", rej)
	}
	if len(res.Tables[0].Rows) != maxTableRows || !res.Tables[0].Truncated {
		t.Errorf("rows = %d, truncated = %v", len(res.Tables[0].Rows), res.Tables[0].Truncated)
	}
}

func TestDisplayValue(t *testing.T) {
	two := 2
	zero := 0
	cases := []struct {
		in       any
		decimals *int
		want     string
	}{
		{nil, nil, "null"},
		{int64(42), nil, "42"},
		{1234567.0, nil, "1234567"},
		{0.1 + 0.2, &two, "0.30"},
		{2.5e10, nil, "25000000000"},
		{"12.345", &two, "12.35"},
		{"not a number", &two, "not a number"},
		{json.Number("17"), nil, "17"},
		{true, nil, "true"},
		{[]byte("abc"), nil, "abc"},
		{99.6, &zero, "100"},
	}
	for _, tc := range cases {
		if got := displayValue(tc.in, tc.decimals); got != tc.want {
			t.Errorf("displayValue(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestChatAndPlainText(t *testing.T) {
	queries := map[string]*ranQuery{
		"q1": {
			handle: "q1", id: "id-1", columns: []string{"name", "n"},
			rows: [][]any{{"<!channel> `x` https://evil.example", int64(3)}, {"b", int64(4)}},
		},
	}
	raw := `{"outcome":"completed","summary":"Top: {{top}}\n\n{{table:t}}\n\nDone.","figures":[{"id":"top","label":"top","query":"q1","row":1,"column":"name"}],"tables":[{"id":"t","title":"Names","query":"q1"}]}`
	res, rej := buildResult(json.RawMessage(raw), queries, newAllowedNumbers())
	if rej != nil {
		t.Fatalf("rejected: %v", rej)
	}

	chat := ChatText(res, 0)
	if !strings.Contains(chat, "Top: `<!channel> 'x' https://evil.example`") {
		t.Errorf("figure is not a code span: %s", chat)
	}
	if strings.Count(chat, "```") != 2 || !strings.Contains(chat, "name | n\n") || !strings.Contains(chat, "b | 4\n") {
		t.Errorf("table is not a code block: %s", chat)
	}

	plain := PlainText(res, 0)
	if strings.Contains(plain, "evil.example") || strings.Contains(plain, "\n") || !strings.Contains(plain, "(table: Names)") {
		t.Errorf("plain text = %q", plain)
	}

	one := &Result{Template: "Best seller: {{table:top}} this week.", Tables: []Table{{ID: "top", Columns: []string{"name", "units"}, Rows: [][]any{{"Yirgacheffe", 1305}}}}}
	if got := PlainText(one, 0); got != "Best seller: Yirgacheffe, 1305 this week." {
		t.Errorf("a one-row table in a sentence: %q", got)
	}
	untitled := &Result{Template: "Here: {{table:all}}", Tables: []Table{{ID: "all", Rows: [][]any{{1}, {2}}}}}
	if got := PlainText(untitled, 0); strings.Contains(got, "(table)") {
		t.Errorf("an untitled table: %q", got)
	}
	if cut := PlainText(res, 12); !strings.HasSuffix(cut, "\u2026") || len([]rune(cut)) > 12 {
		t.Errorf("excerpt cut = %q", cut)
	}

	short := ChatText(res, 90)
	if n := len([]rune(short)); n > 90 {
		t.Errorf("shortened text has %d runes", n)
	}
	if strings.Count(short, "`")%2 != 0 {
		t.Errorf("shortened text leaves code open: %q", short)
	}
}

func TestBuildResultNeedsAnOutcome(t *testing.T) {
	if _, rej := submit(t, map[string]any{"outcome": "", "summary": "Done."}, ""); rej == nil {
		t.Error("a result without an outcome was accepted")
	}
	if _, rej := submit(t, map[string]any{"outcome": "great", "summary": "Done."}, ""); rej == nil {
		t.Error("an unknown outcome was accepted")
	}
	res, rej := submit(t, map[string]any{"outcome": OutcomeDeclined, "summary": "I will not do that."}, "")
	if rej != nil || res.Outcome != OutcomeDeclined {
		t.Errorf("declined: %+v %v", res, rej)
	}
}

func TestUnescapeBreaks(t *testing.T) {
	if got := unescapeBreaks(`Sold out.\n\nThe rest is fine.`); got != "Sold out.\n\nThe rest is fine." {
		t.Errorf("one-line summary: %q", got)
	}
	if got := unescapeBreaks("Laid out\nwith a literal \\n kept"); got != "Laid out\nwith a literal \\n kept" {
		t.Errorf("laid-out summary changed: %q", got)
	}
}

// A runbook's numbers are traced to the entry that was read, so an answer that follows it can repeat them without a figure. Found when a task following a crash-loop runbook was refused for "wait 15 minutes" and ran a pointless query to have something to cite.
func TestBuildResultAllowsNumbersFromKnowledgeThatWasRead(t *testing.T) {
	summary := `{"outcome":"completed","summary":"Wait 15 minutes, then read the last 50 log lines. Never scale above 5 replicas."}`
	allowed := newAllowedNumbers()
	if _, rej := buildResult(json.RawMessage(summary), testQueries(), allowed); rej == nil {
		t.Fatal("numbers from nowhere were accepted")
	}
	allowed.addTrusted(`{"title":"Payments deployment is crash-looping","writeup":"Under 15 minutes, wait. Read the last 50 log lines. Never scale above 5 replicas."}`)
	if _, rej := buildResult(json.RawMessage(summary), testQueries(), allowed); rej != nil {
		t.Fatalf("numbers the runbook gives were refused: %v", rej.problems)
	}
	if _, rej := buildResult(json.RawMessage(`{"outcome":"completed","summary":"Wait 20 minutes."}`), testQueries(), allowed); rej == nil {
		t.Error("a number the runbook does not give was accepted")
	}
}

// A figure refused for its own problem is not reported a second time as undefined, which read as a contradiction ("needs a label" and "you defined no figures").
func TestBuildResultDoesNotReportARefusedFigureAsUndefined(t *testing.T) {
	raw := `{"outcome":"completed","summary":"Wait {{wait}}.","figures":[{"id":"wait","query":"q1","row":0,"column":"total"}]}`
	_, rej := buildResult(json.RawMessage(raw), testQueries(), newAllowedNumbers())
	if rej == nil {
		t.Fatal("a figure with no label was accepted")
	}
	for _, p := range rej.problems {
		if strings.Contains(p, "no figure has that id") {
			t.Errorf("refused figure also reported as undefined: %v", rej.problems)
		}
	}
}
