package assistant

import (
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
			card, _ = queryCard("tools", q.statement, q.result)
			rows.readQuery(t.Context(), nil, card, q.statement, q.result)
			rows.cards = append(rows.cards, card)
		}
		if got := strings.Contains(card.basis(), "no value"); got != want {
			t.Errorf("%s: %q", table, card.basis())
		}
	}
}
