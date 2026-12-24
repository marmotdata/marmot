package assistant

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestAPageStartsFromOneAnswer(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	ctx, now := t.Context(), time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	conv, err := h.svc.store.createConversation(ctx, h.alice.UserID, "Depots", "n", "web", now)
	if err != nil {
		t.Fatal(err)
	}
	add := func(role string, body any) int64 {
		now = now.Add(time.Second)
		m, err := h.svc.store.addMessage(ctx, conv.ID, role, body, now)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	text := func(s string) map[string]string { return map[string]string{"text": s} }
	add("user", text("Hello"))
	hello := add("assistant", text("Hello, what do you need?"))
	question := add("user", text("How many parcels\nare late?"))
	add("step", map[string]string{"tool": "query_data", "status": "ok"})
	add("assistant", map[string]string{"text": "Perhaps 12.", withheldKey: "true"})
	add("assistant", text("**42** parcels are late."))
	answer := add("assistant", text("Most are at Leeds."))
	add("query", &QueryCard{Source: "depots", Statement: "SELECT 1", Superseded: true})
	late := add("query", &QueryCard{Source: "depots", Statement: "SELECT count(*) FROM parcels", RowCount: 1, Basis: "Covers every row of parcels."})
	next := add("user", text("And per depot?"))
	add("assistant", text("Here."))
	add("query", &QueryCard{Source: "depots", Statement: strings.Repeat("x", maxMessageRunes) + "…"})
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE assistant_conversations SET held_class = 'sensitive', held_why = 'Read staff.pay' WHERE id = $1`, conv.ID); err != nil {
		t.Fatal(err)
	}

	for _, id := range []int64{question, answer, late} {
		got, err := h.svc.PageAnswer(ctx, h.alice.UserID, conv.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.QuestionID != question || got.Question != "How many parcels are late?" || got.Words != "**42** parcels are late.\n\nMost are at Leeds." {
			t.Errorf("got %+v", got)
		}
		if len(got.Cards) != 1 || got.Cards[0].Basis != "Covers every row of parcels." || got.Holds != (sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read staff.pay"}) {
			t.Errorf("got %+v", got)
		}
	}
	for name, c := range map[string]struct {
		user string
		id   int64
		want error
	}{
		"an answer without a query": {h.alice.UserID, hello, ErrNoResults},
		"a statement cut short":     {h.alice.UserID, next, ErrStatementCut},
		"no such message":           {h.alice.UserID, 999999, ErrNotFound},
		"another person":            {"00000000-0000-0000-0000-000000000001", answer, ErrNotFound},
	} {
		if _, err := h.svc.PageAnswer(ctx, c.user, conv.ID, c.id); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
}

func depotRows(n int) [][]string {
	rows := make([][]string, 0, n)
	for i := range n {
		rows = append(rows, []string{fmt.Sprintf("Depot %02d", i), fmt.Sprint(1000 - 10*i)})
	}
	return rows
}

// answered is the card an answer kept of rows.
func answered(shown QueryCard, columns []string, rows [][]string, at time.Time) *QueryCard {
	full := PageCard(shown, columns, rows, false, at)
	card := (&queryResult{columns: full.Columns, rows: full.Rows, count: full.RowCount}).card("depots", shown.Statement)
	card.Format, card.Unit, card.Chart, card.Basis = full.Format, full.Unit, full.Chart, shown.Basis
	return card
}

func TestAPageShowsWhatTheAnswersCardShowed(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	columns := []string{"depot", "parcels"}
	shown := QueryCard{Source: "depots", Statement: "SELECT depot, parcels FROM d", Format: "count"}

	few := answered(shown, columns, depotRows(4), at)
	if few.Chart == nil || few.Chart.Kind != ChartBar {
		t.Fatalf("a ranking has the chart %+v", few.Chart)
	}
	if same, whole := SameAsCard(few, PageCard(*few, columns, depotRows(4), false, at)); !same || !whole {
		t.Error("the same few rows are not told to be the same")
	}
	changed := depotRows(4)
	changed[3][1] = "1"
	if same, _ := SameAsCard(few, PageCard(*few, columns, changed, false, at)); same {
		t.Error("a changed row is told to be the same")
	}

	// Past the rows a card keeps, one that changed out of its sight is not vouched for
	table := QueryCard{Source: "depots", Statement: "SELECT * FROM d"}
	wide := []string{"depot", "manager", "town", "parcels"}
	rows := make([][]string, 0, 9)
	for _, r := range depotRows(9) {
		rows = append(rows, []string{r[0], "Ada", "Hull", r[1]})
	}
	many := answered(table, wide, rows, at)
	if same, whole := SameAsCard(many, PageCard(*many, wide, rows, false, at)); !same || whole {
		t.Errorf("same is %v and whole %v for 9 rows of which the card shows 5", same, whole)
	}
	full := PageCard(*many, wide, rows, false, at)
	if len(full.Rows) != 9 {
		t.Errorf("a page's card holds %d of 9 rows", len(full.Rows))
	}
}

func TestAPagesChartFollowsItsRows(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	var days [][]string
	for d := 18; d <= 24; d++ {
		days = append(days, []string{fmt.Sprintf("2026-12-%dT00:00:00Z", d), fmt.Sprint(d)})
	}
	shown := QueryCard{Chart: &Chart{Kind: ChartLine, X: "day", Y: "parcels"}}
	line := PageCard(shown, []string{"day", "parcels"}, days, false, at)
	if line.Chart == nil || line.Chart.Kind != ChartLine || len(line.Chart.Rows) != 6 || line.Chart.Partial != "2026-12-24" {
		t.Fatalf("got the chart %+v", line.Chart)
	}
	if one := PageCard(shown, []string{"day", "parcels"}, days[:1], false, at); one.Chart != nil || one.RowCount != 1 {
		t.Errorf("one row has the chart %+v", one.Chart)
	}
	if cut := PageCard(shown, []string{"day", "parcels"}, days, true, at); cut.Chart != nil || !cut.Truncated {
		t.Errorf("a line over rows that were cut short is drawn: %+v", cut.Chart)
	}
}

func TestFiguresInWordsAreHeldToAPagesResults(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	cards := []*QueryCard{
		PageCard(QueryCard{Statement: "SELECT count(*) AS late FROM parcels WHERE hours > 48"}, []string{"late"}, [][]string{{"4212"}}, false, at),
		PageCard(QueryCard{Format: "currency", Unit: "GBP"}, []string{"depot", "cost"}, [][]string{{"Leeds", "1200.504"}, {"Hull", "300"}}, false, at),
	}
	for words, want := range map[string][]string{
		"**4,212** parcels are over 48 hours late.":                     nil,
		"Leeds cost £1,200.50 and Hull £300.00.":                        nil,
		"Together they cost £1,500.50 on 24 December 2026.":             nil,
		"The 2 depots are listed below.":                                nil,
		"Leeds is 80% of the cost.":                                     nil,
		"4,300 parcels are late.":                                       {"4,300"},
		"4,212 parcels are late, and Leeds cost £1,350.00 of £1,500.50": {"£1,350.00"},
	} {
		if got := UnheldFigures(words, "", cards); !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", words, got, want)
		}
	}
}

func TestABasisReadAgainLeavesOutWhatTheValuesWere(t *testing.T) {
	for basis, want := range map[string]string{
		"":                             "",
		"Covers every row of parcels.": "Covers every row of parcels.",
		"Covers only rows where status is Late. The column status never holds Late.":                                                                 "Covers only rows where status is Late.",
		"Covers only rows where a is not x. Rows with no value in a are left out. The column a never holds x. Rows with no value in b are left out.": "Covers only rows where a is not x. Rows with no value in a are left out. Rows with no value in b are left out.",
	} {
		if got := BasisAgain(basis); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
