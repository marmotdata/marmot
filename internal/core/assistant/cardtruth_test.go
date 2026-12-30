package assistant

import (
	"slices"
	"strings"
	"testing"
)

// clickhouseTables are the visits to a library as ClickHouse has them, whose plugin does not say which columns may hold no value.
func clickhouseTables() *noteTables {
	nt := newNoteTables()
	nt.lookups = maxNoteLookups
	nt.assets["visits"] = &noteAsset{Name: "visits", Providers: []string{"ClickHouse"}, Schema: map[string]string{"columns": `[
		{"column_name":"kind","data_type":"String"},
		{"column_name":"guide","data_type":"Nullable(String)"},
		{"column_name":"came_at","data_type":"DateTime"},
		{"column_name":"tags","data_type":"Array(String)"},
		{"column_name":"fee","data_type":"Float64"}]`}}
	nt.ids["name tools\x00\x00visits"] = "visits"
	return nt
}

func column(name string, values ...string) [][]string {
	out := [][]string{{name, "n"}}
	for _, v := range values {
		out = append(out, []string{v, "5"})
	}
	return out
}

func TestAnEmptyTextIsNotNoValue(t *testing.T) {
	look := func(table, name string, values ...string) ranQuery {
		return ranQuery{"SELECT " + name + ", count(*) AS n FROM " + table + " GROUP BY " + name, column(name, values...)}
	}
	for name, c := range map[string]struct {
		tables *noteTables
		first  ranQuery
		filter string
		lost   string
		count  bool
	}{
		"empty text":                     {clickhouseTables(), look("visits", "kind", "Tour", "Tax", ""), "visits WHERE kind <> 'Tax'", "", false},
		"NULL in ClickHouse":             {clickhouseTables(), look("visits", "guide", "Ada", "Bo", none), "visits WHERE guide <> 'Bo'", "guide", true},
		"both":                           {clickhouseTables(), look("visits", "guide", "Ada", "Bo", "", none), "visits WHERE guide <> 'Bo'", "guide", false},
		"NULL in Postgres":               {libraryTables(), look("loans", "insurer", "Ark", "Fen", none), "loans WHERE insurer <> 'Ark'", "insurer", true},
		"empty text in Postgres":         {libraryTables(), look("loans", "insurer", "Ark", "Fen", ""), "loans WHERE insurer <> 'Ark'", "", false},
		"a filter on empty text":         {clickhouseTables(), ranQuery{"SELECT count(*) AS n FROM visits WHERE kind = ''", one("n", "4")}, "visits WHERE kind NOT IN ('')", "", false},
		"a table the catalogue does not": {clickhouseTables(), look("other", "kind", "Tour", "Tax", ""), "other WHERE kind <> 'Tax'", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			note, card := readTurnOn(c.tables, "", c.first, ranQuery{"SELECT count(*) AS n FROM " + c.filter, one("n", "12")})
			if c.lost == "" {
				if note != "" || strings.Contains(card.basis(), "no value") {
					t.Errorf("the card says %q and the model is told %q", card.basis(), note)
				}
				return
			}
			if !strings.Contains(card.basis(), "Rows with no value in "+c.lost+" are left out.") || !strings.Contains(note, "OR "+c.lost+" IS NULL") {
				t.Errorf("the card says %q and the model is told %q", card.basis(), note)
			}
			if strings.Contains(note, "the 5 rows") != c.count {
				t.Errorf("counted wrongly: %q", note)
			}
		})
	}
}

// Without a word on what an empty cell is, only the catalogue can say whether it may be no value.
func TestAnEmptyCellNothingExplainsIsLeftToTheCatalogue(t *testing.T) {
	for table, want := range map[string]bool{"visits": false, "loans": true} {
		name, tables := "kind", clickhouseTables()
		if table == "loans" {
			name, tables = "insurer", libraryTables()
		}
		rows := &turnRows{tables: tables, read: &evidence{}}
		var card *QueryCard
		for _, q := range []struct{ statement, result string }{
			{"SELECT " + name + ", count(*) AS n FROM " + table + " GROUP BY " + name, resultOf("| "+name+" | n |", "| --- | --- |", "| Ark | 3 |", "| Fen | 3 |", "|  | 5 |")},
			{"SELECT count(*) AS n FROM " + table + " WHERE " + name + " <> 'Ark'", resultOf("| n |", "| --- |", "| 9 |")},
		} {
			result := rowsOf(q.result)
			card = result.card("tools", q.statement)
			rows.readQuery(t.Context(), nil, card, q.statement, result)
			rows.cards = append(rows.cards, card)
		}
		if got := strings.Contains(card.basis(), "no value"); got != want {
			t.Errorf("%s: %q", table, card.basis())
		}
	}
}

func TestAConditionInsideAnAggregateIsNotEveryRow(t *testing.T) {
	for _, list := range []string{
		"sum(kind = 'Tour')", "sum(fee * (kind = 'Tour'))", "sumIf(fee, kind = 'Tour')", "sumIfOrNull(fee, kind = 'Tour')", "countIfOrDefault(kind = 'Tour')",
		"sum(fee) FILTER (WHERE kind = 'Tour')", "sum(fee) filter (where kind = 'Tour')", "sum(CASE WHEN kind = 'Tour' THEN fee END)", "sum(CASE kind WHEN 'Tour' THEN fee END)",
		"sum(if(kind = 'Tour', fee, 0))", "sum(multiIf(kind = 'Tour', fee, kind = 'Talk', fee, 0))", "sum(kind IN ('Tour'))", "sum(kind LIKE 'T%')", "sum(guide IS NOT NULL)",
		"sum(equals(kind, 'Tour'))", "sum(startsWith(kind, 'T'))", "count(nullIf(kind, 'Tour'))", "arrayCount(x -> x = 'a', tags)", "count(*), sum(fee > 5)", "sum(has(tags, 'a'))",
	} {
		_, card := readTurnOn(clickhouseTables(), "", ranQuery{"SELECT " + list + " AS n FROM visits", one("n", "12")})
		if got := card.basis(); strings.Contains(got, "every row") || got != "" && !strings.Contains(got, "kind is Tour") {
			t.Errorf("%s: %q", list, got)
		}
	}
	_, card := readTurnOn(clickhouseTables(), "", ranQuery{"WITH (kind = 'Tour') AS tour SELECT sum(tour) AS n FROM visits", one("n", "12")})
	if got := card.basis(); got != "" {
		t.Errorf("a condition named first: %q", got)
	}
	for _, list := range []string{
		"sum(fee)", "sum(fee) / nullIf(count(*), 0)", "dateDiff('day', min(came_at), max(came_at))", "sum(fee) OVER (ORDER BY came_at ROWS BETWEEN 3 PRECEDING AND CURRENT ROW)", "round(avg(fee), 2)",
	} {
		_, card := readTurnOn(clickhouseTables(), "", ranQuery{"SELECT " + list + " AS n FROM visits", one("n", "12")})
		if got := card.basis(); got != "Covers every row of visits." {
			t.Errorf("%s: %q", list, got)
		}
	}
}

func TestAnArrayJoinIsNotATable(t *testing.T) {
	for _, from := range []string{"visits ARRAY JOIN tags", "visits v ARRAY JOIN v.tags AS tag, v.kind AS k", "visits LEFT ARRAY JOIN tags AS tag", "visits LATERAL VIEW explode(tags) x AS tag", "visits ARRAY JOIN tags AS tag JOIN guides g ON g.name = guide"} {
		selects, ok := readSQL("SELECT count(*) AS n FROM " + from)
		if !ok {
			t.Fatal(from)
		}
		var names []string
		for _, table := range selects[0].tables {
			names = append(names, table.name)
		}
		want := []string{"visits"}
		if strings.Contains(from, "guides") {
			want = append(want, "guides")
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s reads %q", from, names)
		}
		for _, where := range []string{"", " WHERE fee > 5"} {
			_, card := readTurnOn(clickhouseTables(), "", ranQuery{"SELECT count(*) AS n FROM " + from + where, one("n", "12")})
			if got := card.basis(); got != "" {
				t.Errorf("%s%s: %q", from, where, got)
			}
		}
	}
	if selects, _ := readSQL("SELECT count(*) FROM array JOIN visits ON true"); len(selects[0].tables) != 2 {
		t.Error("a table named array is one")
	}
}

func TestAnAliasThatHidesAColumn(t *testing.T) {
	const filter = " AND came_at <= '2026-11-30'"
	for _, c := range []struct {
		list, where string
		told        bool
	}{
		{"toDate(came_at) AS came_at", "came_at >= '2026-11-01'" + filter, false},
		{"toDate(came_at) came_at", "came_at >= '2026-11-01'" + filter, false},
		{"toStartOfMonth(came_at) AS came_at", "came_at >= '2026-11-01' AND came_at < '2026-11-30'", false},
		{"toDate(came_at) AS day", "came_at >= '2026-11-01'" + filter, true},
		{"came_at AS came_at", "came_at >= '2026-11-01'" + filter, true},
		{"toDate(came_at) AS came_at", "visits.came_at >= '2026-11-01' AND visits.came_at <= '2026-11-30'", true},
		{"lower(kind) AS kind", "kind <> 'tour'", false},
	} {
		statement := "SELECT " + c.list + ", count(*) AS n FROM visits WHERE " + c.where + " GROUP BY 1"
		note, card := readTurnOn(clickhouseTables(), "How many visits were there in November 2026?", ranQuery{statement, [][]string{{"came_at", "n"}, {"2026-11-03", "4"}}})
		if (note != "") != c.told {
			t.Errorf("%s\nis told %q", statement, note)
		}
		if got := card.basis(); got != "" {
			t.Errorf("%s\nsays %q", statement, got)
		}
	}
	// Postgres filters on the column whatever the list calls it, and a table nothing is known of may be either
	statement := "SELECT seen_at::date AS seen_at, count(*) AS n FROM loans WHERE seen_at >= '2026-11-01' AND seen_at <= '2026-11-30' GROUP BY 1"
	rows := [][]string{{"seen_at", "n"}, {"2026-11-03", "4"}}
	if note, _ := readTurn("How many loans were seen in November 2026?", ranQuery{statement, rows}); !strings.Contains(note, "leaves out the rest of that day") {
		t.Errorf("Postgres is told %q", note)
	}
	if note, card := readTurn("", ranQuery{strings.ReplaceAll(statement, "loans", "unlisted"), rows}); note != "" || card.basis() != "" {
		t.Errorf("an unknown table is told %q and says %q", note, card.basis())
	}
}

func TestATextThatIsNowhereInAColumnIsLookedFor(t *testing.T) {
	names := func(values ...string) ranQuery {
		return ranQuery{"SELECT branch_name, count(*) AS n FROM branches GROUP BY branch_name", column("branch_name", values...)}
	}
	loans := func(where string) string {
		return "SELECT count(*) AS n FROM loans l JOIN branches b ON b.branch_id = l.branch_id WHERE " + where
	}
	for name, c := range map[string]struct {
		queries []ranQuery
		want    []string
	}{
		"not looked at":              {[]ranQuery{{loans("b.branch_name ILIKE '%Ludlow%'"), one("n", "0")}}, []string{"found nothing", "SELECT branch_name, count(*) FROM branches GROUP BY branch_name"}},
		"a sum of nothing":           {[]ranQuery{{"SELECT sum(deposit) AS n FROM loans WHERE insurer LIKE 'Fen%'", one("n", none)}}, []string{"GROUP BY insurer"}},
		"no rows":                    {[]ranQuery{{"SELECT branch_id FROM branches WHERE branch_name ILIKE '%Ludlow%'", [][]string{{"branch_id"}}}}, []string{"GROUP BY branch_name"}},
		"looked at before":           {[]ranQuery{names("Castle Yard"), {loans("b.branch_name ILIKE '%Ludlow%'"), one("n", "0")}}, []string{"never holds anything like '%Ludlow%'", "It holds 'Castle Yard'", "other text columns of branches are town", "say so"}},
		"looked at after":            {[]ranQuery{{loans("b.branch_name ILIKE '%Ludlow%'"), one("n", "0")}, names("Castle Yard")}, []string{"Your earlier query", "other text columns of branches are town"}},
		"written another way":        {[]ranQuery{conditions, {"SELECT count(*) AS n FROM loans WHERE condition LIKE '%written-off%'", one("n", "0")}}, []string{"It holds 'written_off'"}},
		"in another case":            {[]ranQuery{conditions, {"SELECT count(*) AS n FROM loans WHERE condition LIKE 'Worn%'", one("n", "0")}}, []string{"It holds 'worn'"}},
		"in any case":                {[]ranQuery{conditions, {"SELECT count(*) AS n FROM loans WHERE condition ILIKE 'Worn%' AND deposit > 900", one("n", "0")}}, nil},
		"held, and none that day":    {[]ranQuery{names("Ludlow Bridge"), {loans("b.branch_name ILIKE '%ludlow%'"), one("n", "0")}}, nil},
		"it found rows":              {[]ranQuery{{loans("b.branch_name ILIKE '%Ludlow%'"), one("n", "4")}}, nil},
		"anything at all":            {[]ranQuery{{loans("b.branch_name LIKE '%'"), one("n", "0")}}, nil},
		"left out rather than kept":  {[]ranQuery{{loans("NOT (b.branch_name ILIKE '%Ludlow%')"), one("n", "0")}}, nil},
		"left out in the usual form": {[]ranQuery{{loans("b.branch_name NOT ILIKE '%Ludlow%'"), one("n", "0")}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			note, _ := readTurn("", c.queries...)
			for _, w := range c.want {
				if !strings.Contains(note, w) {
					t.Errorf("the note does not say %q:\n%s", w, note)
				}
			}
			if c.want == nil && note != "" {
				t.Errorf("it was remarked on:\n%s", note)
			}
		})
	}
}

// The values of a column of names may be more than a result has room for, and a second look would show the same ones.
func TestAColumnTooLongToListIsLookedAtOnce(t *testing.T) {
	const look, query = "SELECT branch_name, count(*) AS n FROM branches GROUP BY branch_name", "SELECT count(*) AS n FROM branches WHERE branch_name ILIKE '%Ludlow%'"
	rows := &turnRows{tables: libraryTables(), read: &evidence{}}
	var notes []string
	for _, q := range []struct{ statement, result string }{
		{query, resultOf("| n |", "| --- |", "| 0 |")},
		{look, "# Query result: 2 row(s), truncated at the row limit\n\n| branch_name | n |\n| --- | --- |\n| Clun | 1 |\n| Knighton | 1 |\n"},
		{query, resultOf("| n |", "| --- |", "| 0 |")},
	} {
		result := rowsOf(q.result)
		card := result.card("tools", q.statement)
		notes = append(notes, whole(rows.readQuery(t.Context(), nil, card, q.statement, result)))
		rows.cards = append(rows.cards, card)
	}
	if !strings.Contains(notes[0], "GROUP BY branch_name") || notes[1] != "" || notes[2] != "" {
		t.Errorf("told %q", notes)
	}
}

// A model that looks where it is told to and still finds nothing has its "none" read.
func TestATrueNoneIsStillAnswered(t *testing.T) {
	const query = "SELECT count(*) AS n FROM branches WHERE branch_name ILIKE '%Ludlow%'"
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "tools", Statement: query})),
		answer("There were none."),
		calls(call("q2", "query_data", queryIn{Source: "tools", Statement: "SELECT branch_name, count(*) FROM branches GROUP BY branch_name"})),
		answer("There is no Ludlow branch."),
		answer("There is no Ludlow branch."),
	)
	h.api.mcp = queryServer(
		resultOf("| n |", "| --- |", "| 0 |"),
		resultOf("| branch_name | count |", "| --- | --- |", "| Clun | 1 |", "| Knighton | 1 |", "| Bishop's Castle | 1 |"),
	)
	_, _, replies := ask(t, h, "", "How many Ludlow branches are there?")
	if !slices.Equal(replies, []string{"There is no Ludlow branch."}) {
		t.Fatalf("replies = %q after %d turns", replies, len(h.model.Turns))
	}
	if back := h.model.Turns[2].Text; !strings.HasSuffix(back, string(afresh)) || !strings.Contains(back, "GROUP BY branch_name") {
		t.Errorf("sent back with %q", back)
	}
}
