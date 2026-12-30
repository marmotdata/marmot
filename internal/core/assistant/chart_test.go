package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// chartNow is the day the tests ask on: 11 December 2026, in the afternoon.
var chartNow = time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)

// result is a query_data result with the given header and rows.
func result(header string, rows ...string) string {
	cols := strings.Split(header, ",")
	var b strings.Builder
	fmt.Fprintf(&b, "# Query result: %d row(s)\n\n| %s |\n|%s\n", len(rows), strings.Join(cols, " | "), strings.Repeat(" --- |", len(cols)))
	for _, r := range rows {
		b.WriteString("| " + strings.Join(strings.Split(r, ","), " | ") + " |\n")
	}
	b.WriteString("\n## What the catalog says about the tables read\n\n- **aws_daily** (Table)\n")
	return b.String()
}

// days is a daily result of n days to and including the last, with a value for each.
func days(last time.Time, n int, layout string) []string {
	var rows []string
	for i := n - 1; i >= 0; i-- {
		rows = append(rows, fmt.Sprintf("%s,%d.25", last.AddDate(0, 0, -i).Format(layout), 40+i%5*7))
	}
	return rows
}

func services(n int, value func(i int) float64) []string {
	var rows []string
	for i := range n {
		rows = append(rows, fmt.Sprintf("Service %02d,%g", i, value(i)))
	}
	return rows
}

func TestTheChartFollowsTheShapeOfTheRows(t *testing.T) {
	heat := []string{}
	for _, d := range []string{"Mon", "Tue", "Wed"} {
		for h := range 24 {
			heat = append(heat, fmt.Sprintf("%s,%d,%d", d, h, h*3))
		}
	}
	multiples := []string{}
	for _, svc := range []string{"S3", "EC2", "RDS"} {
		for _, row := range days(chartNow.AddDate(0, 0, -1), 6, "2006-01-02") {
			multiples = append(multiples, strings.Replace(row, ",", ","+svc+",", 1))
		}
	}
	for _, c := range []struct {
		name, result, kind string
	}{
		{"dates and a number", result("day,usage_usd", days(chartNow.AddDate(0, 0, -1), 10, "2006-01-02")...), ChartLine},
		{"timestamps as Go writes them", result("day,usage_usd", days(chartNow.AddDate(0, 0, -1), 10, "2006-01-02 15:04:05 -0700 MST")...), ChartLine},
		{"months", result("month,usage_usd", "2026-08-01,10", "2026-09-01,12", "2026-10-01,9", "2026-11-01,14"), ChartLine},
		{"a ranking", result("service,usage_usd", services(5, func(i int) float64 { return float64(i * 10) })...), ChartBar},
		{"a ranking of 11, folded", result("service,usage_usd", services(11, func(i int) float64 { return float64(100 - i) })...), ChartBar},
		{"a long ranking with a short tail", result("service,usage_usd", services(20, func(i int) float64 { return float64(int(1000) >> min(i, 10)) })...), ChartBar},
		{"parts of a whole", result("tier,share", "Hot,0.6", "Warm,0.3", "Cold,0.1"), ChartStacked},
		{"a date, a category and a number", result("day,service,usage_usd", multiples...), ChartMultiples},
		{"day by hour", result("weekday,hour,queries", heat...), ChartHeatmap},

		{"one figure", result("usage_usd", "1841.93"), ""},
		{"one row", result("service,usage_usd", "EC2,12"), ""},
		{"text alone", result("name,owner", "orders,Jane", "carts,Sam"), ""},
		{"three points", result("day,usage_usd", days(chartNow.AddDate(0, 0, -1), 3, "2006-01-02")...), ""},
		{"too many categories with a long tail", result("service,usage_usd", services(20, func(int) float64 { return 5 })...), ""},
		{"negative bars", result("service,delta", "EC2,-4", "S3,3"), ""},
		{"a date repeated", result("day,usage_usd", "2026-12-01,1", "2026-12-01,2", "2026-12-02,3", "2026-12-03,4", "2026-12-04,5"), ""},
		{"four columns", result("day,service,region,usage_usd", "2026-12-01,EC2,eu,1", "2026-12-02,EC2,eu,1"), ""},
		{"nine series, folded", result("day,service,usage_usd", func() []string {
			var rows []string
			for s := range 9 {
				for d := 1; d <= 4; d++ {
					rows = append(rows, fmt.Sprintf("2026-12-0%d,svc%d,%d", d, s, d))
				}
			}
			return rows
		}()...), ChartMultiples},
		{"a refusal", "Access denied", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			chart := cardChart(json.RawMessage(`{"statement":"x"}`), rowsOf(c.result), chartNow)
			switch {
			case c.kind == "" && chart != nil:
				t.Errorf("chart = %+v, want none", chart)
			case c.kind != "" && (chart == nil || chart.Kind != c.kind):
				t.Errorf("chart = %+v, want %s", chart, c.kind)
			}
		})
	}
}

// A result cut at the row limit, or with rows left out to stay readable, draws no line: its last points are missing.
func TestAnIncompleteResultDrawsNoLine(t *testing.T) {
	full := result("day,usage_usd", days(chartNow.AddDate(0, 0, -1), 10, "2006-01-02")...)
	cut := strings.Replace(full, "row(s)", "row(s), truncated at the row limit", 1)
	if c := cardChart(nil, rowsOf(cut), chartNow); c != nil {
		t.Errorf("truncated: %+v", c)
	}
	short := strings.Replace(full, "10 row(s)", "12 row(s)", 1)
	if c := cardChart(nil, rowsOf(short), chartNow); c != nil {
		t.Errorf("rows missing: %+v", c)
	}
	hidden := strings.Replace(full, "\n## What", "\n[2 more rows not shown to keep this answer readable. Aggregate in SQL.]\n\n## What", 1)
	if c := cardChart(nil, rowsOf(hidden), chartNow); c != nil {
		t.Errorf("rows not shown: %+v", c)
	}
}

// Today is not over, so a daily line leaves it out and says so; yesterday's last point stays.
func TestALineLeavesOutTheDayNotOver(t *testing.T) {
	rows := days(chartNow, 8, "2006-01-02")
	// newest first, as a query ordered by day descending gives them
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	c := cardChart(nil, rowsOf(result("day,usage_usd", rows...)), chartNow)
	if c == nil || c.Kind != ChartLine || c.Partial != "2026-12-11" || len(c.Rows) != 7 {
		t.Fatalf("chart = %+v", c)
	}
	if c.Rows[0][0] != "2026-12-04" || c.Rows[6][0] != "2026-12-10" {
		t.Errorf("not in time order: %v", c.Rows)
	}
	if !strings.Contains(whole(chartNote(c, cardDisplay{})), "leaves out 2026-12-11") {
		t.Errorf("note = %s", whole(chartNote(c, cardDisplay{})))
	}

	month := result("month,usage_usd", "2026-09-01,10", "2026-10-01,12", "2026-11-01,9", "2026-12-01,3")
	if c := cardChart(nil, rowsOf(month), chartNow); c != nil {
		t.Errorf("three whole months drew a line: %+v", c)
	}
	month = result("month,usage_usd", "2026-08-01,10", "2026-09-01,10", "2026-10-01,12", "2026-11-01,9", "2026-12-01,3")
	if c := cardChart(nil, rowsOf(month), chartNow); c == nil || c.Partial != "2026-12-01" || len(c.Rows) != 4 {
		t.Errorf("month = %+v", c)
	}
	done := cardChart(nil, rowsOf(result("day,usage_usd", days(chartNow.AddDate(0, 0, -1), 8, "2006-01-02")...)), chartNow)
	if done == nil || done.Partial != "" || len(done.Rows) != 8 {
		t.Errorf("finished days = %+v", done)
	}
}

// A ranking is sorted largest first; past eight bars, the smallest fold into one bar whose value is their sum.
func TestARankingFoldsItsSmallestBars(t *testing.T) {
	c := cardChart(nil, rowsOf(result("service,usage_usd", "S3,12.5", "EC2,929.4", "RDS,80")), chartNow)
	if c == nil || c.Rows[0][0] != "EC2" || c.Rows[2][0] != "S3" || c.Other != nil {
		t.Fatalf("chart = %+v", c)
	}
	c = cardChart(nil, rowsOf(result("service,usage_usd", services(11, func(i int) float64 { return float64(11-i) + 0.1 })...)), chartNow)
	if c == nil || len(c.Rows) != foldAfter || c.Other == nil || c.Other.Count != 4 || c.Other.Value != "10.4" {
		t.Fatalf("folded = %+v %+v", c, c.Other)
	}
}

// The model's suggestion is kept when the rows fit it, and anything else falls back to the shape of the rows.
func TestTheModelsChartIsCheckedAgainstTheRows(t *testing.T) {
	ranking := result("service,usage_usd,usage_qty", "EC2,929.4,12", "S3,34.2,400", "RDS,0.86,3")
	line := result("day,usage_usd", days(chartNow.AddDate(0, 0, -1), 6, "2006-01-02")...)
	for _, c := range []struct {
		name, input, result, kind, y string
	}{
		{"fits", `{"chart":{"kind":"bar","x":"service","y":"usage_qty"}}`, ranking, ChartBar, "usage_qty"},
		{"in another case", `{"chart":{"kind":"bar","x":"Service","y":"USAGE_USD"}}`, ranking, ChartBar, "usage_usd"},
		{"no such column", `{"chart":{"kind":"bar","x":"service","y":"cost"}}`, ranking, "", ""},
		{"a line over categories", `{"chart":{"kind":"line","x":"service","y":"usage_usd"}}`, ranking, "", ""},
		{"a heatmap without a second axis", `{"chart":{"kind":"heatmap","x":"day","y":"usage_usd"}}`, line, ChartLine, "usage_usd"},
		{"a bar over dates", `{"chart":{"kind":"bar","x":"day","y":"usage_usd"}}`, line, ChartLine, "usage_usd"},
		{"three parts as stacked", `{"chart":{"kind":"stacked","x":"service","y":"usage_usd"}}`, ranking, ChartStacked, "usage_usd"},
		{"an unknown kind", `{"chart":{"kind":"pie","x":"day","y":"usage_usd"}}`, line, ChartLine, "usage_usd"},
		{"the same column twice", `{"chart":{"kind":"bar","x":"usage_usd","y":"usage_usd"}}`, line, ChartLine, "usage_usd"},
		{"not an object", `{"chart":"line"}`, line, ChartLine, "usage_usd"},
		{"none, which a series of days fits", `{"chart":{"kind":"none"}}`, line, ChartLine, "usage_usd"},
	} {
		t.Run(c.name, func(t *testing.T) {
			chart := cardChart(json.RawMessage(c.input), rowsOf(c.result), chartNow)
			switch {
			case c.kind == "" && chart != nil:
				t.Errorf("chart = %+v, want none", chart)
			case c.kind != "" && (chart == nil || chart.Kind != c.kind || chart.Y != c.y):
				t.Errorf("chart = %+v, want %s of %s", chart, c.kind, c.y)
			}
		})
	}

	got := string(withoutCardFormat(json.RawMessage(`{"source":"s","statement":"x","chart":{"kind":"bar"}}`)))
	if got != `{"source":"s","statement":"x"}` {
		t.Errorf("catalog input = %s", got)
	}
	defs := catalogDefs(&catalog{tools: []*mcpsdk.Tool{{Name: "query_data", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"statement": map[string]any{"type": "string"}}}}}})
	if defs[0].Schema["chart"] == nil {
		t.Errorf("query_data schema = %v", defs[0].Schema)
	}
}

// The chart is drawn from every row the query returned, not only those the card lists, and is stored with the card, so a reload draws it again.
func TestTheChartIsStoredWithTheCard(t *testing.T) {
	text := result("day,usage_usd", days(time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC), 12, "2006-01-02")...)
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil, nil
		})
	type chartIn struct {
		Source    string    `json:"source"`
		Statement string    `json:"statement"`
		Chart     chartHint `json:"chart"`
	}
	h := newHarness(t, PlanLimits{},
		calls(call("c1", "query_data", chartIn{Source: "costs", Statement: "SELECT day, sum(amount_usd) AS usage_usd FROM aws_daily GROUP BY day", Chart: chartHint{Kind: "line", X: "day", Y: "usage_usd"}})),
		answer("Spend rose through the fortnight."),
	)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "How has our daily AWS spend changed?", nil, e); err != nil {
		t.Fatal(err)
	}
	detail, err := h.svc.Conversation(t.Context(), h.alice.UserID, conversationID(t, e))
	if err != nil {
		t.Fatal(err)
	}
	var card *QueryCard
	for _, m := range detail.Messages {
		if m.Role == "query" {
			if err := json.Unmarshal(m.Body, &card); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The harness's clock stands on 2 March at 9:00, so that day is left out
	if card == nil || card.Chart == nil || card.Chart.Kind != ChartLine || len(card.Chart.Rows) != 11 || len(card.Rows) != cardRows || card.Chart.Partial != "2026-03-02" {
		t.Fatalf("card = %+v, chart = %+v", card, card.Chart)
	}
	if card.Chart.Rows[10][0] != "2026-03-01" {
		t.Errorf("last point = %v", card.Chart.Rows[10])
	}
	if sent := h.model.Turns[1].Results[0].Content; !strings.Contains(sent, "draws these rows as a line chart of usage_usd by day") {
		t.Errorf("the model was not told of the chart: %s", sent)
	}
}

// The note asks for the answer in words beside the chart, and for a ranking gives the total the card shows and the largest, as the result rounds them
func TestTheChartNoteAsksForTheAnswerInWords(t *testing.T) {
	c := cardChart(nil, rowsOf(result("service,usage_usd", "Amazon S3,12.50", "Amazon Elastic Compute Cloud - Compute,190.2500000001", "Amazon RDS,80.2")), chartNow)
	note := whole(chartNote(c, cardDisplay{value: "usage_usd", format: "currency"}))
	for _, want := range []string{"never only that it is in the chart", "The total, which the card shows over the chart, is 282.95", "The largest is Amazon Elastic Compute Cloud - Compute at 190.25", "Do not list the rows again."} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q: %s", want, note)
		}
	}
	if note := whole(chartNote(cardChart(nil, rowsOf(result("service,avg_latency_ms", "a,12", "b,30")), chartNow), cardDisplay{})); strings.Contains(note, "total") || !strings.Contains(note, "The largest is b at 30") {
		t.Errorf("an average has no total: %s", note)
	}
	if note := whole(chartNote(cardChart(nil, rowsOf(result("service,share", "a,0.5", "b,0.5")), chartNow), cardDisplay{value: "share", format: "percent"})); strings.Contains(note, "total") {
		t.Errorf("a percentage has no total: %s", note)
	}
	var rows []string
	for i := range 4 {
		day := chartNow.AddDate(0, 0, -4+i).Format("2006-01-02")
		rows = append(rows, day+",EC2,"+[]string{"18.1", "18.2", "17.9", "18.0000000001"}[i], day+",S3,1.1")
	}
	multiples := whole(chartNote(cardChart(nil, rowsOf(result("day,service,usage_usd", rows...)), chartNow), cardDisplay{value: "usage_usd", format: "currency"}))
	if !strings.Contains(multiples, "Each service's total over the span the chart draws, largest first: EC2 72.20, S3 4.40.") {
		t.Errorf("multiples note = %s", multiples)
	}
	line := whole(chartNote(cardChart(nil, rowsOf(result("day,usage_usd", days(chartNow.AddDate(0, 0, -1), 8, "2006-01-02")...)), chartNow), cardDisplay{}))
	if !strings.Contains(line, "never only that it is in the chart") || strings.Contains(line, "largest") {
		t.Errorf("line note = %s", line)
	}
}

// Seen in use: a day's sums of every record type, credits against usage, were residues of about 1e-7, and the line drew them on an axis that read -9.69E-8 USD. Values that all read as zero draw no chart, as money to the cent or as anything else; one that is not zero draws.
func TestValuesThatAllReadAsZeroDrawNoChart(t *testing.T) {
	noise := []string{"-9.69e-08", "-1.389e-07", "1.265e-07", "3e-08", "-2e-07"}
	var rows []string
	for i, v := range noise {
		rows = append(rows, chartNow.AddDate(0, 0, -6+i).Format("2006-01-02")+","+v)
	}
	for _, in := range []string{`{"unit":"USD"}`, `{"format":"number"}`, `{"format":"currency","chart":{"kind":"line","x":"day","y":"total"}}`} {
		if c := cardChart(json.RawMessage(in), rowsOf(result("day,total", rows...)), chartNow); c != nil {
			t.Errorf("%s: a chart of noise: %+v", in, c)
		}
	}
	// Under half a cent is zero only for money
	var small []string
	for i, v := range []string{"0.004", "0.003", "0.004", "0.002", "0.004"} {
		small = append(small, chartNow.AddDate(0, 0, -6+i).Format("2006-01-02")+","+v)
	}
	if c := cardChart(json.RawMessage(`{"unit":"USD"}`), rowsOf(result("day,total", small...)), chartNow); c != nil {
		t.Errorf("money under half a cent drew %+v", c)
	}
	if c := cardChart(json.RawMessage(`{"format":"number"}`), rowsOf(result("day,total", small...)), chartNow); c == nil {
		t.Error("figures that are not money and not noise drew no chart")
	}
	rows[2] = chartNow.AddDate(0, 0, -4).Format("2006-01-02") + ",8.59"
	if c := cardChart(json.RawMessage(`{"unit":"USD"}`), rowsOf(result("day,total", rows...)), chartNow); c == nil {
		t.Error("a line with one real value drew no chart")
	}
}

// A long result is cut to fit what the model reads, but what it is told of the result is not: a 232-row result once lost the note on its chart and the totals in it, and the model added up what it could see, in thousands.
func TestTheNotesOutliveALongResult(t *testing.T) {
	var rows []string
	for d := range 60 {
		for s := range 8 {
			rows = append(rows, fmt.Sprintf("%s,Amazon Elastic Compute Cloud - Compute %d,%d.123456789", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, d).Format("2006-01-02"), s, 30+d%7+s))
		}
	}
	text := result("day,service,usage_usd", rows...)
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil, nil
		})
	h := newHarness(t, PlanLimits{}, calls(call("c1", "query_data", queryIn{Source: "costs", Statement: "SELECT day, service, sum(amount_usd) AS usage_usd FROM aws_daily GROUP BY day, service"})), answer("Spend held steady."))
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	if err := h.svc.Send(t.Context(), h.alice, "", "How has daily spend changed?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	sent := h.model.Turns[1].Results[0].Content
	if len([]rune(sent)) > maxResultRunes+100 {
		t.Errorf("the result was not cut: %d runes", len([]rune(sent)))
	}
	for _, want := range []string{"draws these rows as a small multiples line chart", "Amazon Elastic Compute Cloud - Compute 0 1981.41.", "Do not add up the rows shown"} {
		if !strings.Contains(sent, want) {
			t.Errorf("the model was not told %q: %s", want, sent[len(sent)-600:])
		}
	}
}

// Seen in use: daily spend per service had 23 services, past what small multiples drew, and the card fell back to a table of 232 rows. The seven largest by total keep a panel each, and the rest fold into one, last, of their sum on each day.
func TestSmallMultiplesFoldTheSmallestSeries(t *testing.T) {
	var rows []string
	for d := range 14 {
		day := chartNow.AddDate(0, 0, -14+d).Format("2006-01-02")
		for s := range 23 {
			// service 00 costs most; a few days lack the smallest services
			if s > 20 && d%3 == 0 {
				continue
			}
			rows = append(rows, fmt.Sprintf("%s,service %02d,%g", day, s, float64(23-s)+float64(d)/100))
		}
	}
	c := cardChart(json.RawMessage(`{"unit":"USD"}`), rowsOf(result("day,service,usage_usd", rows...)), chartNow)
	if c == nil || c.Kind != ChartMultiples || c.Other == nil || c.Other.Count != 16 {
		t.Fatalf("chart = %+v", c)
	}
	var series []string
	folded := map[string]string{}
	for _, row := range c.Rows {
		if !slices.Contains(series, row[1]) {
			series = append(series, row[1])
		}
		if row[1] == "" {
			folded[row[0]] = row[2]
		}
	}
	if len(series) != maxMultiples || series[0] != "service 00" || series[6] != "service 06" || series[7] != "" {
		t.Errorf("series = %q", series)
	}
	// service 07 to 22 on the first day: 16 down to 1, less the three missing that day
	first := chartNow.AddDate(0, 0, -14).Format("2006-01-02")
	if v, _ := cellNumber(folded[first]); v != 136-3 || len(folded) != 14 {
		t.Errorf("folded = %v", folded)
	}
	note := whole(chartNote(c, cardDisplay{value: "usage_usd", unit: "USD"}))
	for _, want := range []string{"It folds the 16 smallest into one panel, of", "service 00 322.91", "the 16 others "} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q: %s", want, note)
		}
	}
}

// A bar or a shade stands for how much. An id, a code or a year says which, and a grid whose axes never cross is a list.
func TestNothingIsDrawnOfNumbersThatOnlyName(t *testing.T) {
	names := []string{"Ash", "Birch", "Cedar", "Elm", "Fir", "Holly"}
	rows := func(row func(i int, name string) string) []string {
		var out []string
		for i, n := range names {
			out = append(out, row(i, n))
		}
		return out
	}
	id := rows(func(i int, n string) string { return fmt.Sprintf("%s,%d", n, 101+i*7) })
	three := rows(func(i int, n string) string { return fmt.Sprintf("%d,%s,%d", 101+i*7, n, 9-i) })
	for name, tc := range map[string]struct{ input, result, kind, x, y string }{
		"trees and their ids":                {`{}`, result("tree,tree_id", id...), "", "", ""},
		"ids the model asks to be drawn":     {`{"chart":{"kind":"bar","x":"tree","y":"treeId"}}`, result("tree,treeId", id...), "", "", ""},
		"the code of each":                   {`{}`, result("tree,Site Code", id...), "", "", ""},
		"the year each was planted":          {`{}`, result("tree,planted_year", id...), "", "", ""},
		"what was paid for each":             {`{}`, result("tree,paid", id...), ChartBar, "tree", "paid"},
		"how many bids each had":             {`{}`, result("tree,bids", id...), ChartBar, "tree", "bids"},
		"an id, a name and a count":          {`{}`, result("tree_id,tree,visits", three...), ChartBar, "tree", "visits"},
		"the same, asked for as a heatmap":   {`{"chart":{"kind":"heatmap","x":"tree_id","series":"tree","y":"visits"}}`, result("tree_id,tree,visits", three...), ChartBar, "tree", "visits"},
		"a count before the id":              {`{}`, result("tree,visits,tree_id", rows(func(i int, n string) string { return fmt.Sprintf("%s,%d,%d", n, 9-i, 101+i*7) })...), ChartBar, "tree", "visits"},
		"things that share one name":         {`{}`, result("tree_id,tree,visits", rows(func(i int, _ string) string { return fmt.Sprintf("%d,Oak,%d", 101+i, 9-i) })...), "", "", ""},
		"each in one of two woods":           {`{}`, result("tree,wood,visits", rows(func(i int, n string) string { return fmt.Sprintf("%s,Wood %d,%d", n, i%2, 9-i) })...), ChartBar, "tree", "visits"},
		"pairs that hardly meet":             {`{}`, result("a,b,visits", "P,1,4", "P,2,5", "Q,3,1", "Q,4,7", "R,5,2", "R,6,1", "S,1,3", "S,6,3"), "", "", ""},
		"every wood in every season, by day": {`{}`, result("wood,season,visits", "N,dry,4", "N,wet,5", "S,dry,1", "S,wet,7", "E,dry,2"), ChartHeatmap, "wood", "visits"},
	} {
		t.Run(name, func(t *testing.T) {
			c := cardChart(json.RawMessage(tc.input), rowsOf(tc.result), chartNow)
			if tc.kind == "" {
				if c != nil {
					t.Fatalf("chart = %+v, want none", c)
				}
				return
			}
			if c == nil || c.Kind != tc.kind || c.X != tc.x || c.Y != tc.y {
				t.Fatalf("chart = %+v, want %s of %s by %s", c, tc.kind, tc.y, tc.x)
			}
		})
	}
}
