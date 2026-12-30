package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/safetext"
)

// Tests by someone who did not write pageparts.go. An answer's card is made here as the turn makes it: from the text query_data returns, through readResult and cardChart. A page's card is made from the same values as the page keeps them.

var testerAt = time.Date(2026, 12, 24, 10, 30, 0, 0, time.UTC)

// testerCell is a value as query_data writes it in its table.
func testerCell(v any) string {
	if v == nil {
		return ""
	}
	return strings.ReplaceAll(truncate(strings.ReplaceAll(safetext.Clean(fmt.Sprintf("%v", v)), "\n", " "), 500), "|", "\\|")
}

// testerPageCell is a value as a page keeps it.
func testerPageCell(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(safetext.Clean(fmt.Sprintf("%v", v)), "\n", " "))
}

// testerAnswered is the card the answer kept of rows, of which the source had more when truncated is set.
func testerAnswered(t *testing.T, input map[string]any, columns []string, rows [][]any, truncated bool, at time.Time) *QueryCard {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "# Query result: %d row(s)", len(rows))
	if truncated {
		b.WriteString(", truncated at the row limit")
	}
	header := make([]string, len(columns))
	for i, c := range columns {
		header[i] = testerCell(c)
	}
	b.WriteString("\n\n| " + strings.Join(header, " | ") + " |\n|" + strings.Repeat(" --- |", len(columns)) + "\n")
	for n, row := range rows {
		if b.Len() > 24000 {
			fmt.Fprintf(&b, "\n[%d more rows not shown to keep this answer readable. Aggregate in SQL, select fewer columns or lower max_rows.]\n", len(rows)-n)
			break
		}
		cells := make([]string, len(row))
		for i, v := range row {
			cells[i] = testerCell(v)
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	q, ok := readResult(b.String())
	if !ok {
		t.Fatal("the result cannot be read")
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	q.wholeDays()
	card := q.card("depots", "SELECT 1")
	card.Format, card.Unit = cardFormat(raw)
	card.Chart = cardChart(raw, q, at)
	card.Chart.ofPart("SELECT 1", q.count, q.truncated)
	return card
}

func testerPaged(shown *QueryCard, columns []string, rows [][]any, truncated bool, at time.Time) *QueryCard {
	kept := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, v := range row {
			cells[i] = testerPageCell(v)
		}
		kept = append(kept, cells)
	}
	return PageCard(*shown, columns, kept, truncated, at)
}

type testerShape struct {
	name      string
	input     map[string]any
	columns   []string
	rows      [][]any
	truncated bool
	// chart is the kind the answer's card is to have, or empty when it is not what the case is about.
	chart string
}

func testerDays(n int, last time.Time, value func(i int) any) [][]any {
	var out [][]any
	for i := range n {
		out = append(out, []any{last.AddDate(0, 0, i-n+1).Format("2006-01-02T15:04:05Z07:00"), value(i)})
	}
	return out
}

func testerShapes() []testerShape {
	today := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	var multiples, crossed, folded, long, wide [][]any
	for d := range 10 {
		for s := range 11 {
			multiples = append(multiples, []any{today.AddDate(0, 0, d-9).Format("2006-01-02"), fmt.Sprintf("Depot %02d", s), 100 + 7*s + d})
		}
	}
	for d := range 7 {
		for h := range 24 {
			crossed = append(crossed, []any{h, []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}[d], h * (d + 1)})
		}
	}
	for i := range 11 {
		folded = append(folded, []any{fmt.Sprintf("Depot %02d", i), 1000.25 / float64(i+1)})
	}
	for i := range 900 {
		long = append(long, []any{fmt.Sprintf("Parcel %04d", i), strings.Repeat("a", 40), i})
	}
	var names []string
	row := []any{}
	for i := range 30 {
		names, row = append(names, fmt.Sprintf("c%02d", i)), append(row, i*3)
	}
	wide = [][]any{row, row}
	long300 := strings.Repeat("é", 300)
	return []testerShape{
		{name: "a line with an unfinished last day", columns: []string{"day", "parcels"}, rows: testerDays(9, today, func(i int) any { return 40 + i }), chart: ChartLine},
		{name: "a line with days in a summer time zone", columns: []string{"week", "parcels"}, rows: [][]any{{"2026-06-01T01:00:00+01:00", 1}, {"2026-06-08T01:00:00+01:00", 2}, {"2026-06-15T01:00:00+01:00", 3}, {"2026-06-22T01:00:00+01:00", 4}}, chart: ChartLine},
		{name: "a line asked for as a bar", input: map[string]any{"chart": map[string]any{"kind": "bar", "x": "day", "y": "parcels"}}, columns: []string{"day", "parcels"}, rows: testerDays(9, today, func(i int) any { return 40 + i }), chart: ChartLine},
		{name: "a ranking", input: map[string]any{"format": "currency", "unit": "GBP"}, columns: []string{"depot", "cost"}, rows: folded[:6], chart: ChartBar},
		{name: "a ranking with its small ones folded", columns: []string{"depot", "cost"}, rows: folded, chart: ChartBar},
		{name: "parts of a whole", columns: []string{"depot", "share"}, rows: [][]any{{"Leeds", 0.61}, {"Hull", 0.29}, {"Bath", 0.1}}, chart: ChartStacked},
		{name: "parts asked for", input: map[string]any{"format": "count", "chart": map[string]any{"kind": "stacked", "x": "DEPOT", "y": "Parcels"}}, columns: []string{"depot", "parcels"}, rows: [][]any{{"Leeds", 61}, {"Hull", 29}}, chart: ChartStacked},
		{name: "small multiples with some folded", columns: []string{"day", "depot", "parcels"}, rows: multiples, chart: ChartMultiples},
		{name: "a heatmap", columns: []string{"hour", "weekday", "parcels"}, rows: crossed, chart: ChartHeatmap},
		{name: "a table past the answer's room", columns: []string{"parcel", "note", "n"}, rows: long},
		{name: "thirty columns", columns: names, rows: wide},
		{name: "no rows", columns: []string{"depot", "parcels"}, rows: nil},
		{name: "one figure", input: map[string]any{"format": "currency", "unit": "USD"}, columns: []string{"cost"}, rows: [][]any{{1234567.5}}},
		{name: "a figure that is not there", columns: []string{"cost"}, rows: [][]any{{nil}}},
		{name: "empty cells", columns: []string{"depot", "manager", "parcels", "cost"}, rows: [][]any{{"Leeds", nil, 4, ""}, {"Hull", "Ada", nil, 3}}},
		{name: "cells longer than a card keeps", columns: []string{"note", "parcels"}, rows: [][]any{{long300, 4}, {"b" + long300, 3}}, chart: ChartBar},
		{name: "rows that repeat", columns: []string{"depot", "parcels"}, rows: [][]any{{"Leeds", 4}, {"Leeds", 4}, {"Hull", 1}}},
		{name: "pipes, tabs and breaks", columns: []string{"depot|site", "parcels"}, rows: [][]any{{"Leeds|A\nB", 4}, {"back\\|slash", 5}, {" tab\there ", 1}, {"C:\\", 2}}, chart: ChartBar},
		{name: "a result the source cut short", columns: []string{"day", "parcels"}, rows: testerDays(9, today, func(i int) any { return 40 + i }), truncated: true},
		{name: "values that are only noise", columns: []string{"depot", "cost"}, rows: [][]any{{"Leeds", 1.2e-12}, {"Hull", 3e-13}}},
		{name: "two columns of one name", columns: []string{"depot", "count", "count"}, rows: [][]any{{"Leeds", 40, 7}, {"Hull", 31, 2}, {"Bath", 12, 5}}, chart: ChartBar},
	}
}

// The same rows give the same card, whatever they look like.
func TestTesterTheSameRowsGiveTheSameCard(t *testing.T) {
	for _, s := range testerShapes() {
		t.Run(s.name, func(t *testing.T) {
			card := testerAnswered(t, s.input, s.columns, s.rows, s.truncated, testerAt)
			if s.chart != "" && (card.Chart == nil || card.Chart.Kind != s.chart) {
				t.Fatalf("the case is not what it says: the answer has the chart %+v", card.Chart)
			}
			page := testerPaged(card, s.columns, s.rows, s.truncated, testerAt)
			if card.Chart != nil && !reflect.DeepEqual(card.Chart, page.Chart) {
				t.Errorf("the page draws\n%+v\nand the answer drew\n%+v", page.Chart, card.Chart)
			}
			if page.Format != card.Format || page.Unit != card.Unit || page.RowCount != card.RowCount || page.Truncated != card.Truncated || len(page.Rows) != len(s.rows) {
				t.Errorf("the page has %s %s, %d rows of %d, cut %v", page.Format, page.Unit, len(page.Rows), page.RowCount, page.Truncated)
			}
			if same, _ := SameAsCard(card, page); !same {
				t.Error("the same rows are told to be different")
			}
		})
	}
}

// A change the card shows is never missed, in any cell it draws or lists.
func TestTesterAChangeTheCardShowsIsNeverMissed(t *testing.T) {
	tried := 0
	for _, s := range testerShapes() {
		card := testerAnswered(t, s.input, s.columns, s.rows, s.truncated, testerAt)
		for r := range s.rows {
			listed := r < cardRows
			if !listed && card.Chart == nil {
				continue
			}
			for c := range s.columns {
				if c >= cardColumns || c >= len(s.rows[r]) || !listed && s.columns[c] != card.Chart.Y {
					continue
				}
				rows := make([][]any, len(s.rows))
				for i := range rows {
					rows[i] = slices.Clone(s.rows[i])
				}
				switch v := rows[r][c].(type) {
				case int:
					rows[r][c] = v + 1000
				case float64:
					rows[r][c] = v + 1000
				default:
					rows[r][c] = "2025-01-01"
				}
				// A day left off the end of a line is in the first rows or not shown
				if !listed && card.Chart.Partial != "" && strings.HasPrefix(fmt.Sprint(s.rows[r][0]), card.Chart.Partial) {
					continue
				}
				tried++
				if same, _ := SameAsCard(card, testerPaged(card, s.columns, rows, s.truncated, testerAt)); same {
					t.Errorf("%s: a change in row %d, column %d is not seen", s.name, r, c)
				}
			}
		}
		if len(s.rows) > 0 {
			tried++
			if same, _ := SameAsCard(card, testerPaged(card, s.columns, s.rows[:len(s.rows)-1], s.truncated, testerAt)); same {
				t.Errorf("%s: a row that went is not seen", s.name)
			}
			tried++
			if same, _ := SameAsCard(card, testerPaged(card, s.columns, s.rows, !s.truncated, testerAt)); same {
				t.Errorf("%s: that the rows were cut is not seen", s.name)
			}
		}
	}
	t.Logf("%d changes", tried)
}

// whole says that the card shows all of its result, so a change out of its sight means it did not.
func TestTesterWholeIsOnlySaidOfACardThatShowsEverything(t *testing.T) {
	tail := strings.Repeat("a", 300)
	names, row := []string{}, []any{}
	for i := range 25 {
		names, row = append(names, fmt.Sprintf("c%02d", i)), append(row, i)
	}
	changed := slices.Clone(row)
	changed[24] = 9999
	for name, c := range map[string]struct {
		columns     []string
		before, now [][]any
	}{
		"the end of a long cell":   {[]string{"note"}, [][]any{{tail + " 40 late"}}, [][]any{{tail + " 90 late"}}},
		"a column past the 20th":   {names, [][]any{row}, [][]any{changed}},
		"the end of a chart label": {[]string{"note", "n"}, [][]any{{"a", 9}, {"b", 8}, {"c", 7}, {"d", 6}, {"e", 5}, {strings.Repeat("x", 90) + "1", 4}}, [][]any{{"a", 9}, {"b", 8}, {"c", 7}, {"d", 6}, {"e", 5}, {strings.Repeat("x", 90) + "2", 4}}},
	} {
		card := testerAnswered(t, nil, c.columns, c.before, false, testerAt)
		if same, whole := SameAsCard(card, testerPaged(card, c.columns, c.now, false, testerAt)); same && whole {
			t.Errorf("%s changed, and the results are vouched for as wholly the same", name)
		}
	}
}

// The answer's card is made when the query runs and saved when the turn ends, which may be the next day or hour.
func TestTesterATurnThatEndsInTheNextHourStillHasTheSameCard(t *testing.T) {
	ran := time.Date(2026, 12, 24, 10, 59, 50, 0, time.UTC)
	var rows [][]any
	for h := range 6 {
		rows = append(rows, []any{fmt.Sprintf("2026-12-24T%02d:00:00Z", 5+h), 10 + h})
	}
	card := testerAnswered(t, nil, []string{"hour", "parcels"}, rows, false, ran)
	if card.Chart == nil || card.Chart.Partial == "" {
		t.Fatalf("got %+v", card.Chart)
	}
	if same, _ := SameAsCard(card, testerPaged(card, []string{"hour", "parcels"}, rows, false, ran.Add(20*time.Second))); !same {
		t.Error("the same rows are told to be different")
	}
}

// Every case is an answer that is true of its result, then the same words over a result where the figure they give is another.
func TestTesterFiguresInRealWords(t *testing.T) {
	series := func(by float64) [][]any {
		var out [][]any
		for d := range 30 {
			for s, name := range []string{"EC2", "S3", "RDS"} {
				out = append(out, []any{fmt.Sprintf("2026-11-%02d", d+1), name, 31.37*by*float64(3-s) + float64(d)})
			}
		}
		return out
	}
	// The sum of EC2's days: 30 times 31.37 times 3, and 0 to 29
	const ec2 = 30*31.37*3 + 435
	for _, c := range []struct {
		name, statement string
		columns         []string
		rows, changed   [][]any
		words           string
		// want is what is stale over changed.
		want []string
	}{
		{"a big sum as a float", "SELECT sum(cost) AS cost FROM d", []string{"cost"}, [][]any{{1234567.5}}, [][]any{{1300000.25}}, "It cost **£1,234,567.50** in all.", []string{"£1,234,567.50"}},
		{"a big whole float", "SELECT sum(cost) AS cost FROM d", []string{"cost"}, [][]any{{2500000.0}}, [][]any{{2700000.0}}, "It cost 2,500,000 in all.", []string{"2,500,000"}},
		{"in millions", "SELECT sum(cost) AS cost FROM d", []string{"cost"}, [][]any{{1234567.5}}, [][]any{{1300000.25}}, "It cost about $1.23 million.", []string{"$1.23 million"}},
		{"floats side by side", "SELECT depot, cost FROM d", []string{"depot", "cost"}, [][]any{{"Leeds", 3456789.12}, {"Hull", 1111111.25}}, [][]any{{"Leeds", 3456789.12}, {"Hull", 1999999.5}}, "Leeds cost £3,456,789.12 and Hull £1,111,111.25.", []string{"£1,111,111.25"}},
		{"a count beside a date in the query", "SELECT count(*) AS late FROM parcels WHERE day >= '2026-12-01'", []string{"late"}, [][]any{{12}}, [][]any{{15}}, "**12** parcels are late this month.", []string{"12"}},
		{"a count like a limit", "SELECT depot, late FROM d ORDER BY late DESC LIMIT 10", []string{"depot", "late"}, [][]any{{"Leeds", 40}, {"Hull", 10}}, [][]any{{"Leeds", 40}, {"Hull", 33}}, "Hull has 10 late parcels.", []string{"10"}},
		{"a total of one series", "SELECT day, service, cost FROM d", []string{"day", "service", "cost"}, series(1), series(1.7), fmt.Sprintf("EC2 cost $%.2f over the month.", ec2), []string{fmt.Sprintf("$%.2f", ec2)}},
		{"this year", "SELECT sum(n) AS n FROM d", []string{"n"}, [][]any{{4212}}, [][]any{{4300}}, "The 2026 total is 4,212.", []string{"4,212"}},
		{"a table", "SELECT depot, late FROM d", []string{"depot", "late"}, [][]any{{"Leeds", 40}, {"Hull", 31}}, [][]any{{"Leeds", 77}, {"Hull", 31}}, "| depot | late |\n| --- | --- |\n| Leeds | 40 |\n| Hull | 31 |", []string{"40"}},
		{"German numbers", "SELECT depot, cost FROM d", []string{"depot", "cost"}, [][]any{{"Köln", 12345.67}, {"Bonn", 881.5}}, [][]any{{"Köln", 12999.01}, {"Bonn", 881.5}}, "Köln kostet 12.345,67 € und Bonn 881,50 €.", []string{"12.345,67 €"}},
		{"French numbers", "SELECT cost FROM d", []string{"cost"}, [][]any{{12345.67}}, [][]any{{12999.01}}, "Le coût est de 12\u202f345,67\u00a0€.", []string{"12\u202f345,67\u00a0€"}},
		{"Swiss numbers", "SELECT cost FROM d", []string{"cost"}, [][]any{{12345.6}}, [][]any{{12999.1}}, "Das kostet CHF 12’345.60.", []string{"12’345.60"}},
		{"a share", "SELECT depot, late FROM d", []string{"depot", "late"}, [][]any{{"Leeds", 40}, {"Hull", 20}}, [][]any{{"Leeds", 91}, {"Hull", 20}}, "Leeds has 66.7% of the late parcels.", []string{"66.7%"}},
		{"a rise", "SELECT month, late FROM d", []string{"month", "late"}, [][]any{{"2026-10", 80}, {"2026-11", 92}}, [][]any{{"2026-10", 80}, {"2026-11", 133}}, "Late parcels rose 15% in November, from 80 to 92.", []string{"15%", "92"}},
		{"in words", "SELECT count(*) AS n FROM d", []string{"n"}, [][]any{{17}}, [][]any{{23}}, "Seventeen parcels are late.", []string{"Seventeen"}},
		{"rounded", "SELECT count(*) AS n FROM d", []string{"n"}, [][]any{{94287}}, [][]any{{99812}}, "About 94,300 parcels are late.", []string{"94,300"}},
		{"the first and the third", "SELECT depot, late FROM d", []string{"depot", "late"}, [][]any{{"Leeds", 401}, {"Hull", 377}}, [][]any{{"Leeds", 402}, {"Hull", 377}}, "On the 1st of December Leeds was 1st with 401, on 24 December 2026 at 10:30.", []string{"401"}},
		{"noise that reads as nothing", "SELECT depot, cost FROM d", []string{"depot", "cost"}, [][]any{{"Leeds", 1e-12}, {"Hull", 377.11}}, [][]any{{"Leeds", 1e-12}, {"Hull", 380.11}}, "Leeds cost £0.00 and Hull £377.11.", []string{"£377.11"}},
		{"a fall", "SELECT change FROM d", []string{"change"}, [][]any{{-3570.44}}, [][]any{{-3999.1}}, "It cost £3,570.44 less.", []string{"£3,570.44"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			over := func(rows [][]any) []string {
				return UnheldFigures(c.words, "", []*QueryCard{testerPaged(&QueryCard{Statement: c.statement}, c.columns, rows, false, time.Time{})})
			}
			if got := over(c.rows); len(got) > 0 {
				t.Errorf("false alarm: %q over the result the words were written for", got)
			}
			if got := over(c.changed); !slices.Equal(got, c.want) {
				t.Errorf("over the changed result: got %q, want %q", got, c.want)
			}
		})
	}
}

// Words the assistant's own check lets through over a result are not marked on a page of the same result.
func TestTesterWhatChatLetsThroughAPageDoesToo(t *testing.T) {
	results := []struct {
		columns []string
		rows    [][]any
		words   []string
	}{
		{[]string{"depot", "late"}, [][]any{{"Leeds", 412.0}, {"Hull", 206.0}, {"Bath", 103.0}, {"York", 0.0}}, []string{
			"Leeds has 412, twice Hull's 206 and 4x Bath's 103.", "Leeds, Hull and Bath have 721 between them, 57% of it at Leeds.", "Hull is at 50% of Leeds and Bath at 25%.",
			"Between 100 and 400 are late at each.", "412 – 206 = 206.", "1. Leeds: 412\n2. Hull: 206\n3. Bath: 103", "York has none (0%).", "Leeds is 1st, Hull 2nd and Bath 3rd of the 4 depots.",
			"On average 180 are late.", "On average 180.25 are late.", "~400 at Leeds, about 200 at Hull.", "Leeds leads by 206 (+100%).", "So far in 2026, 412 parcels were late at Leeds.", "In the 2026 season Leeds had 412.",
			"The last 30 days had 721 late parcels, in week 51 of Q4 2026, 10–12 December, up to 23:59.", "Leeds: `412`; Hull: *206*; Bath: __103__.", "> 412 at Leeds\n\n- 206 at Hull\n- 103 at Bath",
			"See [Leeds](https://shop.example.com/depots/991?x=1234) for its 412.", "```sql\nSELECT 9999\n```\nLeeds has 412.", "Four depots are listed, and three have late parcels.",
		}},
		{[]string{"month", "cost_usd"}, [][]any{{"2026-09", 1250000.0}, {"2026-10", 1500000.5}, {"2026-11", 1875000.25}}, []string{
			"It cost $1,250,000.00 in September and $1,875,000.25 in November.", "Costs rose from $1.25M to $1.88M, by 50%.", "The quarter came to $4,625,000.75.", "The quarter came to $4.6 million.",
			"October was $250,000.50 up on September, or 20%.", "It cost 1.250.000,00 $ in September.",
		}},
		{[]string{"minutes"}, [][]any{{90.0}}, []string{"It took 1.5 hours.", "It took 90 minutes.", "It took 5,400 seconds."}},
		{[]string{"parcels"}, [][]any{{1234567.0}}, []string{"There are 1,234,567 parcels.", "There are 1.23 million parcels.", "There are 1.2M parcels.", "There are about 1,235,000 parcels.", "Es sind 1.234.567 Pakete.", "Il y a 1 234 567 colis."}},
		{[]string{"rate"}, [][]any{{0.1234}}, []string{"12.3% are late.", "12% are late.", "0.12 of them are late.", "12.34 % are late."}},
	}
	tried := 0
	for _, r := range results {
		var b strings.Builder
		fmt.Fprintf(&b, "# Query result: %d row(s)\n\n| %s |\n|%s\n", len(r.rows), strings.Join(r.columns, " | "), strings.Repeat(" --- |", len(r.columns)))
		for _, row := range r.rows {
			var cells []string
			for _, v := range row {
				cells = append(cells, testerCell(v))
			}
			b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
		}
		q, _ := readResult(b.String())
		page := []*QueryCard{testerPaged(&QueryCard{Statement: "SELECT x FROM d"}, r.columns, r.rows, false, time.Time{})}
		for _, words := range r.words {
			chat := &evidence{year: 2026}
			chat.queried(q.text(page[0].display()))
			let := chat.invented(words, true, nil)
			tried++
			for _, f := range UnheldFigures(words, "", page) {
				if !slices.Contains(let, f) {
					t.Errorf("%q: %q is marked on the page and stood in chat", words, f)
				}
			}
		}
	}
	t.Logf("%d answers", tried)
}

// What was read from values and not from the statement does not hold for rows that are read again, whatever the column is called. The basis is one the assistant writes itself.
func TestTesterABasisReadAgainForAColumnWithASpace(t *testing.T) {
	tables := clickhouseTables()
	tables.assets["visits"].Schema["columns"] = `[{"column_name":"visit kind","data_type":"String"}]`
	_, card := readTurnOn(tables, "",
		ranQuery{`SELECT "visit kind", count(*) AS n FROM visits GROUP BY "visit kind"`, column("visit kind", "Tour", "Talk")},
		ranQuery{`SELECT count(*) AS n FROM visits WHERE "visit kind" <> 'Tax'`, one("n", "12")})
	basis := card.basis()
	if !strings.Contains(basis, "never holds Tax") {
		t.Fatalf("the case is not what it says: %q", basis)
	}
	if got := BasisAgain(basis); strings.Contains(got, "never holds") {
		t.Errorf("a refreshed page still says %q", got)
	}
}

// Rows and suggestions of every kind, made at random with a fixed seed: the page draws what the answer drew.
func TestTesterThePageDrawsWhatTheAnswerDrewForRandomRows(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same rows on every run
	kinds := []string{ChartLine, ChartBar, ChartStacked, ChartMultiples, ChartHeatmap}
	drawn, failed := map[string]int{}, 0
	for range 20000 {
		width, height := 2+r.IntN(3), r.IntN(14)
		var columns []string
		var make []func(i int) any
		for c := range width {
			name := []string{"day", "depot", "parcels", "cost_usd", "share", "hour", "id"}[r.IntN(7)] + fmt.Sprint(c)
			columns = append(columns, name)
			step := []int{1, 7}[r.IntN(2)]
			across := 1 + r.IntN(4)
			make = append(make, []func(i int) any{
				func(i int) any {
					return time.Date(2026, 12, 24-(i/across)*step, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
				},
				func(i int) any { return fmt.Sprintf("Depot %d", i%across) },
				func(i int) any { return fmt.Sprintf("Depot %d", i) },
				func(int) any { return r.IntN(50) },
				func(int) any { return r.Float64() * 1e7 },
				func(int) any { return 1e-13 * r.Float64() },
				func(i int) any { return i / across },
			}[r.IntN(7)])
		}
		var rows [][]any
		for i := range height {
			var row []any
			for _, f := range make {
				row = append(row, f(i))
			}
			rows = append(rows, row)
		}
		input := map[string]any{"format": append(cardFormats, "")[r.IntN(7)]}
		if r.IntN(2) == 0 {
			chart := map[string]any{"kind": kinds[r.IntN(5)], "x": columns[r.IntN(width)], "y": columns[r.IntN(width)]}
			if r.IntN(2) == 0 {
				chart["series"] = columns[r.IntN(width)]
			}
			input["chart"] = chart
		}
		cut := r.IntN(5) == 0
		card := testerAnswered(t, input, columns, rows, cut, testerAt)
		page := testerPaged(card, columns, rows, cut, testerAt)
		kind := "none"
		if card.Chart != nil {
			kind = card.Chart.Kind
		}
		drawn[kind]++
		if same, _ := SameAsCard(card, page); !same || !reflect.DeepEqual(card.Chart, page.Chart) {
			if failed++; failed <= 3 {
				t.Errorf("told the same: %v, suggestion %v, columns %v, rows %v\nanswer %+v\npage %+v", same, input, columns, rows, card.Chart, page.Chart)
			}
		}
	}
	t.Logf("%d of 20000 differ; drawn by the answer: %v", failed, drawn)
}

// How often a figure that is no longer true is named, for a ranking of ten depots whose words give the count of one. It measures and asserts nothing.
func TestTesterHowOftenAWrongCountIsNamed(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // the same rows on every run
	for _, most := range []int{100, 1000, 10000, 1000000} {
		for name, statement := range map[string]string{
			"a plain statement":      "SELECT depot, count(*) AS late FROM parcels GROUP BY depot",
			"a date and a limit too": "SELECT depot, count(*) AS late FROM parcels WHERE day >= '2026-12-01' GROUP BY depot LIMIT 10",
		} {
			wrong, named := 0, 0
			for range 1000 {
				was := 1 + r.IntN(most)
				var rows [][]any
				for i := range 10 {
					rows = append(rows, []any{fmt.Sprintf("Depot %c", 'A'+i), 1 + r.IntN(most)})
				}
				if rows[0][1] == was {
					continue
				}
				wrong++
				words := fmt.Sprintf("**%d** parcels are late at Depot A.", was)
				if len(UnheldFigures(words, "", []*QueryCard{testerPaged(&QueryCard{Statement: statement}, []string{"depot", "late"}, rows, false, time.Time{})})) > 0 {
					named++
				}
			}
			t.Logf("counts up to %d, %s: %d of %d wrong figures are named", most, name, named, wrong)
		}
	}
}

type testerTurn struct {
	t    *testing.T
	h    *harness
	conv string
	now  time.Time
}

func (c *testerTurn) add(role string, body any) int64 {
	c.t.Helper()
	c.now = c.now.Add(time.Second)
	m, err := c.h.svc.store.addMessage(c.t.Context(), c.conv, role, body, c.now)
	if err != nil {
		c.t.Fatal(err)
	}
	return m.ID
}

func TestTesterAnAnswerIsAllThatStandsBetweenTwoQuestions(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	conv, err := h.svc.store.createConversation(t.Context(), h.alice.UserID, "Depots", "n", "web", testerAt)
	if err != nil {
		t.Fatal(err)
	}
	c := &testerTurn{t: t, h: h, conv: conv.ID, now: testerAt}
	text := func(s string) map[string]string { return map[string]string{"text": s} }
	card := func(statement string, superseded bool) *QueryCard {
		return &QueryCard{Source: "depots", Statement: statement, RowCount: 1, Superseded: superseded, Columns: []string{"n"}, Rows: [][]string{{"1"}}}
	}
	first := c.add("user", text("How many?"))
	c.add("assistant", text("Here are two results."))
	c.add("query", card("SELECT 1", false))
	c.add("query", card("SELECT 2", true))
	c.add("query", card("SELECT 3", false))
	c.add("items", map[string]any{"items": []any{}})
	firstEnd := c.add("navigate", map[string]string{"path": "/assets", "label": "Assets"})

	onlyOld := c.add("user", text("Which table holds pay?"))
	c.add("assistant", text("No table holds pay."))
	c.add("query", card("SELECT 4", true))

	stopped := c.add("user", text("And now?"))
	c.add("query", card("SELECT 5", false))
	c.add("error", map[string]string{"code": "stopped", "text": "You stopped this answer."})

	withheld := c.add("user", text("What is the cost?"))
	c.add("assistant", map[string]string{"text": "I made this up: 99.", withheldKey: "true"})
	c.add("query", card("SELECT 6", false))

	untracedAt := c.add("user", text("What is the rate?"))
	c.add("assistant", map[string]string{"text": "It is 7.\n\n" + untraced([]string{"7"}), untracedKey: "7"})
	last := c.add("query", card("SELECT 7", false))

	open := c.add("user", text("Still there?"))

	for name, want := range map[string]struct {
		id         int64
		question   int64
		statements []string
		words      string
	}{
		"the first answer, by its question":     {first, first, []string{"SELECT 1", "SELECT 3"}, "Here are two results."},
		"the first answer, by its last message": {firstEnd, first, []string{"SELECT 1", "SELECT 3"}, "Here are two results."},
		"a stopped turn":                        {stopped, stopped, []string{"SELECT 5"}, ""},
		"a withheld answer":                     {withheld, withheld, []string{"SELECT 6"}, ""},
		"an untraced answer, with its warning":  {last, untracedAt, []string{"SELECT 7"}, "It is 7.\n\n" + untraced([]string{"7"})},
	} {
		a, err := h.svc.PageAnswer(t.Context(), h.alice.UserID, conv.ID, want.id)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var got []string
		for _, card := range a.Cards {
			got = append(got, card.Statement)
		}
		if a.QuestionID != want.question || a.Words != want.words || !slices.Equal(got, want.statements) {
			t.Errorf("%s: got %d %q %q", name, a.QuestionID, a.Words, got)
		}
	}
	for name, id := range map[string]int64{"only superseded queries": onlyOld, "a question with no answer yet": open} {
		if _, err := h.svc.PageAnswer(t.Context(), h.alice.UserID, conv.ID, id); !errors.Is(err, ErrNoResults) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for name, who := range map[string]string{"another person": h.bob.UserID} {
		if _, err := h.svc.PageAnswer(t.Context(), who, conv.ID, first); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for _, id := range []string{"", "not-an-id", "'; --"} {
		if _, err := h.svc.PageAnswer(t.Context(), h.alice.UserID, id, first); !errors.Is(err, ErrNotFound) {
			t.Errorf("conversation %q: got %v", id, err)
		}
	}
}

// A message of one conversation is not one of another, even of the same person's.
func TestTesterAMessageOfAnotherConversationIsNotFound(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	var convs []string
	var ids []int64
	for range 2 {
		conv, err := h.svc.store.createConversation(t.Context(), h.alice.UserID, "Depots", "n", "web", testerAt)
		if err != nil {
			t.Fatal(err)
		}
		c := &testerTurn{t: t, h: h, conv: conv.ID, now: testerAt}
		convs, ids = append(convs, conv.ID), append(ids, c.add("user", map[string]string{"text": "How many?"}))
		c.add("query", &QueryCard{Source: "depots", Statement: "SELECT 1", RowCount: 1})
	}
	if _, err := h.svc.PageAnswer(t.Context(), h.alice.UserID, convs[0], ids[1]); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}
