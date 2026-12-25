package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The tests read a lending library: loans of tools to members, at branches.
func libraryTables() *noteTables {
	columns := func(list ...string) map[string]string {
		var out []string
		for _, c := range list {
			parts := strings.SplitN(c, " ", 4)
			comment := ""
			if len(parts) == 4 {
				comment = fmt.Sprintf(`,"comment":%q`, parts[3])
			}
			out = append(out, fmt.Sprintf(`{"column_name":%q,"data_type":%q,"is_nullable":%v%s}`, parts[0], strings.ReplaceAll(parts[1], "_", " "), parts[2] == "null", comment))
		}
		return map[string]string{"columns": "[" + strings.Join(out, ",") + "]"}
	}
	nt := newNoteTables()
	nt.lookups = maxNoteLookups
	for name, schema := range map[string]map[string]string{
		"loans":    columns("loan_id integer not", "tool_id integer not", "member_id integer not", "branch_id integer not", "lent_on date not", "seen_at timestamp_with_time_zone null", "condition text not", "damaged boolean null", "insurer text null", "deposit numeric not", "grade text null how worn it came back: as_new, worn or broken_up"),
		"members":  columns("member_id integer not", "branch_id integer null", "full_name text not", "town text null"),
		"tools":    columns("tool_id integer not", "branch_id integer not", "tool_name text not"),
		"branches": columns("branch_id integer not", "branch_name text not", "town text not"),
	} {
		nt.assets[name] = &noteAsset{Name: name, Schema: schema, Providers: []string{"PostgreSQL"}}
		for _, schema := range []string{"", "public"} {
			nt.ids["name tools\x00"+schema+"\x00"+name] = name
		}
	}
	return nt
}

// ranQuery is one query of a turn: its statement and the rows it gave, the header first.
type ranQuery struct {
	statement string
	rows      [][]string
}

// readTurn runs queries through the checks as a turn would, and gives the last one's note and card.
func readTurn(asked string, queries ...ranQuery) (string, *QueryCard) {
	return readTurnOn(libraryTables(), asked, queries...)
}

// none is a cell with no value, which query_data tells from an empty text under its table.
const none = "\x00"

// readTurnOn is readTurn over other tables.
func readTurnOn(tables *noteTables, asked string, queries ...ranQuery) (string, *QueryCard) {
	return readTurnAt(time.Time{}, tables, asked, queries...)
}

// readTurnAt is readTurnOn for a turn that began at now.
func readTurnAt(now time.Time, tables *noteTables, asked string, queries ...ranQuery) (string, *QueryCard) {
	rows := &turnRows{asked: asked, now: now, tables: tables, read: &evidence{}}
	var note string
	var card *QueryCard
	for _, q := range queries {
		var b strings.Builder
		fmt.Fprintf(&b, "# Query result: %d row(s)\n\n", len(q.rows)-1)
		var nulls, texts []string
		for i, row := range q.rows {
			for c, cell := range row {
				switch cell {
				case none:
					nulls = append(nulls, "`"+q.rows[0][c]+"`")
				case "":
					texts = append(texts, "`"+q.rows[0][c]+"`")
				}
			}
			b.WriteString("| " + strings.ReplaceAll(strings.Join(row, " | "), none, "") + " |\n")
			if i == 0 {
				b.WriteString("|" + strings.Repeat(" --- |", len(row)) + "\n")
			}
		}
		if nulls != nil {
			b.WriteString("\nColumns with NULL, shown as an empty cell: " + strings.Join(nulls, ", ") + "\n")
		}
		if texts != nil {
			b.WriteString("\nColumns with empty text, shown as an empty cell: " + strings.Join(texts, ", ") + "\n")
		}
		result := rowsOf(b.String())
		card = result.card("tools", q.statement)
		note = whole(rows.readQuery(context.Background(), nil, card, q.statement, result))
		card.read = numbersIn(b.String())
		rows.cards = append(rows.cards, card)
	}
	return note, card
}

func one(name, value string) [][]string { return [][]string{{name}, {value}} }

var conditions = ranQuery{"SELECT condition, count(*) FROM loans GROUP BY condition", [][]string{{"condition", "count"}, {"as_new", "40"}, {"worn", "31"}, {"written_off", "7"}}}

// Each of these is a query that ran and gave a figure for the wrong thing.
func TestAQueryThatAsksTheWrongThingIsRemarkedOn(t *testing.T) {
	for name, c := range map[string]struct {
		asked   string
		queries []ranQuery
		want    []string
	}{
		"a month that takes in the first of the next": {
			"How many loans in August 2026?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-01' AND lent_on <= '2026-09-01'", one("n", "120")}},
			[]string{"1 September 2026", "lent_on < '2026-09-01'"},
		},
		"the same as a BETWEEN with typed dates": {
			"How many loans in December 2025?",
			[]ranQuery{{"SELECT count(*) AS n FROM public.loans l WHERE l.lent_on BETWEEN DATE '2025-12-01' AND DATE '2026-01-01'", one("n", "120")}},
			[]string{"1 January 2026", "l.lent_on < '2026-01-01'"},
		},
		"a last day cut off at its start": {
			"How many loans were seen from 1 to 30 June 2026?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE seen_at BETWEEN '2026-06-01' AND '2026-06-30'", one("n", "120")}},
			[]string{"30 June 2026", "seen_at < '2026-07-01'"},
		},
		"a day as a moment": {
			"How many loans were seen on 5 June 2026?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE seen_at = '2026-06-05'", one("n", "0")}},
			[]string{"midnight", "seen_at < '2026-06-06'"},
		},
		"a value left out that nobody looked at": {
			"How many loans, leaving out the written-off ones?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE condition NOT IN ('written-off')", one("n", "78")}},
			[]string{"'written-off'", "SELECT condition, count(*) FROM loans GROUP BY condition"},
		},
		"a value the column was seen not to hold": {
			"How many loans, leaving out the written-off ones?",
			[]ranQuery{conditions, {"SELECT count(*) AS n FROM loans WHERE condition <> 'written-off'", one("n", "78")}},
			[]string{"never holds 'written-off'", "It holds 'written_off'"},
		},
		"an earlier query, once its column is looked at": {
			"How many loans, leaving out the written-off ones?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE condition <> 'written-off'", one("n", "78")}, conditions},
			[]string{"Your earlier query", "It holds 'written_off'"},
		},
		"a value the column's description writes another way": {
			"How many loans came back broken up?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE grade = 'broken up'", one("n", "0")}},
			[]string{"never holds 'broken up'"},
		},
		"a value that found nothing": {
			"How many loans are lost?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE condition = 'lost'", one("n", "0")}},
			[]string{"found nothing", "GROUP BY condition"},
		},
		"a false that drops the empty": {
			"What are the deposits of loans, without the damaged ones?",
			[]ranQuery{{"SELECT sum(deposit) AS total FROM loans WHERE damaged = false", one("total", "812.5")}},
			[]string{"no value", "(damaged = false OR damaged IS NULL)"},
		},
		"a NOT that drops the empty": {
			"What are the deposits of loans, without the damaged ones?",
			[]ranQuery{{"SELECT sum(l.deposit) AS total FROM loans l WHERE NOT l.damaged", one("total", "812.5")}},
			[]string{"(l.damaged = false OR l.damaged IS NULL)"},
		},
		"a kind of thing that no condition names": {
			"What is the average deposit of a worn loan?",
			[]ranQuery{{"SELECT avg(deposit) AS avg_worn_deposit FROM loans", one("avg_worn_deposit", "20.4")}},
			[]string{"'worn'", "loans.condition"},
		},
		"a kind named after the thing": {
			"What is the deposit in total of loans that were damaged?",
			[]ranQuery{{"SELECT sum(deposit) AS total FROM public.loans WHERE lent_on >= '2026-01-01'", one("total", "20.4")}},
			nil, // damaged is a column, so the model may have weighed it
		},
		"one of two kinds": {
			"What is the average deposit of a worn loan in Ludlow?",
			[]ranQuery{{"SELECT avg(l.deposit) AS a FROM loans l JOIN branches b ON b.branch_id = l.branch_id WHERE b.town = 'Ludlow'", one("a", "20.4")}},
			[]string{"'worn'"},
		},
		"a place that no condition names": {
			"How many loans were made in Ludlow?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans", one("n", "78")}},
			[]string{"'Ludlow'"},
		},
		"nothing left out when something should be": {
			"Count the loans, not counting any that were written off.",
			[]ranQuery{{"SELECT count(*) AS n FROM loans", one("n", "78")}},
			[]string{"not counting"},
		},
		"a CASE that drops the empty": {
			"What are the deposits of loans, without the damaged ones?",
			[]ranQuery{{"SELECT sum(CASE WHEN damaged = FALSE THEN deposit END) AS total FROM loans", one("total", "812.5")}},
			[]string{"(damaged = false OR damaged IS NULL)"},
		},
		"one thing found through another": {
			"How many loans has each town had? Count by the member's branch.",
			[]ranQuery{{"SELECT b.town, count(*) AS n FROM loans l JOIN branches b ON b.branch_id = l.branch_id GROUP BY b.town", [][]string{{"town", "n"}, {"Clun", "4"}}}},
			[]string{"does not read members"},
		},
		"one thing found through another the question does not name": {
			"What deposit do the members of our Ludlow branch leave on average?",
			[]ranQuery{{"SELECT avg(l.deposit) AS a FROM loans l JOIN tools t ON t.tool_id = l.tool_id JOIN branches b ON b.branch_id = t.branch_id WHERE b.town = 'Ludlow'", one("a", "4.5")}},
			[]string{"through tools without reading members"},
		},
		"one branch of many": {
			"What was the average deposit at our Ludlow branch?",
			[]ranQuery{{"SELECT avg(deposit) AS a FROM loans", one("a", "4.5")}},
			[]string{"The question says 'Ludlow'", "The table branches has the text columns", "town"},
		},
		"one row for each of many": {
			"What did the deposits for each condition come to?",
			[]ranQuery{{"SELECT sum(deposit) AS total FROM loans", one("total", "450")}},
			[]string{"GROUP BY", "tells them apart is condition"},
		},
		"a month without its last day": {
			"How many loans were made in August 2026?",
			[]ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-01' AND lent_on < '2026-08-31'", one("n", "116")}},
			[]string{"leaves out that day, the last of August 2026", "lent_on < '2026-09-01'"},
		},
		"one of two values never seen": {
			"What do the deposits come to, leaving out loans that were worn or written off?",
			[]ranQuery{{"SELECT condition, deposit FROM loans LIMIT 2", [][]string{{"condition", "deposit"}, {"worn", "4"}, {"as_new", "9"}}}, {"SELECT sum(deposit) AS total FROM loans WHERE condition NOT IN ('worn', 'written-off')", one("total", "450")}},
			[]string{"nothing you read shows that the column holds 'written-off'"},
		},
		"a word looked for in the wrong column": {
			"How many loans did the Ludlow branch make?",
			[]ranQuery{{"SELECT branch_name, count(*) FROM branches GROUP BY branch_name", [][]string{{"branch_name", "count"}, {"Castle Yard", "1"}}}, {"SELECT count(*) AS n FROM loans l JOIN branches b ON b.branch_id = l.branch_id WHERE b.branch_name = 'Ludlow'", one("n", "0")}},
			[]string{"never holds 'Ludlow'", "other text columns of branches are town"},
		},
		"branches by their ids": {
			"How many loans has each branch made?",
			[]ranQuery{{"SELECT l.branch_id, count(*) AS n FROM loans l GROUP BY l.branch_id", [][]string{{"branch_id", "n"}, {"1", "40"}, {"2", "38"}}}},
			[]string{"branch_name", "branches"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			note, _ := readTurn(c.asked, c.queries...)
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

// A note on a query that was right costs a lookup and teaches the model to ignore them, so each of these has none.
func TestACorrectQueryIsLeftAlone(t *testing.T) {
	members := [][]string{{"full_name", "n"}, {"Ada Finch", "9"}, {"Bo Reed", "7"}}
	for _, c := range []struct {
		asked   string
		queries []ranQuery
	}{
		{"How many loans in August 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-01' AND lent_on < '2026-09-01'", one("n", "120")}}},
		{"How many loans in August 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on BETWEEN '2026-08-01' AND '2026-08-31'", one("n", "120")}}},
		{"How many loans from 1 August to 1 September 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on BETWEEN '2026-08-01' AND '2026-09-01'", one("n", "120")}}},
		{"How many loans from 3 to 10 August 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-03' AND lent_on <= '2026-08-10'", one("n", "120")}}},
		{"How many loans were seen in June 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE seen_at::date BETWEEN '2026-06-01' AND '2026-06-30'", one("n", "120")}}},
		{"How many loans were seen in June 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE seen_at >= '2026-06-01' AND seen_at <= '2026-06-30 23:59:59'", one("n", "120")}}},
		{"How many loans were seen in June 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE date_trunc('month', seen_at) = '2026-06-01'", one("n", "120")}}},
		{"How many loans leave out the written-off ones?", []ranQuery{conditions, {"SELECT count(*) AS n FROM loans WHERE condition <> 'written_off'", one("n", "71")}}},
		{"How many worn loans?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE condition = 'worn'", one("n", "31")}}},
		{"How many worn loans?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lower(condition) = 'worn'", one("n", "31")}}},
		{"How many loans came back broken up?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE grade = 'broken_up'", one("n", "0")}}},
		{"How many loans were not damaged?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE damaged IS NOT TRUE", one("n", "60")}}},
		{"How many loans were not damaged?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE (damaged = false OR damaged IS NULL)", one("n", "60")}}},
		{"How many loans were not damaged?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE coalesce(damaged, false) = false", one("n", "60")}}},
		{"How many damaged loans?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE damaged", one("n", "18")}}},
		{"How many loans were not damaged?", []ranQuery{{"SELECT damaged, count(*) AS n FROM loans GROUP BY damaged", [][]string{{"damaged", "n"}, {"true", "18"}, {"false", "60"}}}, {"SELECT count(*) AS n FROM loans WHERE damaged = false", one("n", "60")}}},
		{"How many loans are there altogether?", []ranQuery{{"SELECT count(*) AS n FROM loans", one("n", "78")}}},
		{"How many loans has each branch made?", []ranQuery{{"SELECT b.branch_name, count(*) AS n FROM loans l JOIN branches b USING (branch_id) GROUP BY b.branch_name", [][]string{{"branch_name", "n"}, {"Ludlow", "40"}, {"Clun", "38"}}}}},
		{"How many loans has each branch id made?", []ranQuery{{"SELECT branch_id, count(*) AS n FROM loans GROUP BY branch_id", [][]string{{"branch_id", "n"}, {"1", "40"}, {"2", "38"}}}}},
		{"Which members have the most loans?", []ranQuery{{"SELECT m.full_name, count(*) AS n FROM loans l JOIN members m ON m.member_id = l.member_id GROUP BY m.full_name ORDER BY n DESC LIMIT 2", members}}},
		{"How many member loans does Ludlow have?", []ranQuery{{"SELECT b.town, count(*) AS n FROM loans l JOIN branches b USING (branch_id) GROUP BY b.town", [][]string{{"town", "n"}, {"Ludlow", "40"}, {"Clun", "38"}}}}},
		{"How many outstanding loans are there?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE seen_at IS NULL", one("n", "12")}}},
		{"How many worn loans are there?", []ranQuery{{"SELECT condition, count(*) AS n FROM loans GROUP BY condition", conditions.rows}}},
		{"How many worn loans are there?", []ranQuery{{"SELECT count(*) FILTER (WHERE condition = 'worn') AS n FROM loans", one("n", "31")}}},
		{"How many loans does Severn Tools have?", []ranQuery{{"SELECT count(*) AS n FROM loans", one("n", "78")}}},
		{"How many loans are there in Severn Tools?", []ranQuery{{"SELECT count(*) AS n FROM loans", one("n", "78")}}},
		{"How much deposit does each condition have on average?", []ranQuery{{"SELECT avg(deposit) AS a FROM loans", one("a", "4.5")}}},
		{"How many loans has each condition had, and how many in all?", []ranQuery{{"SELECT condition, count(*) AS n FROM loans GROUP BY condition", [][]string{{"condition", "n"}, {"worn", "4"}, {"as_new", "9"}}}, {"SELECT count(*) AS n FROM loans", one("n", "13")}}},
		{"How many loans were there, not counting those written off?", []ranQuery{conditions}},
		{"How many Severn members are there?", []ranQuery{{"SELECT count(*) AS n FROM members", one("n", "13")}}},
		{"What did each member's loans come to?", []ranQuery{{"SELECT m.full_name, count(*) AS n FROM loans l JOIN members m ON m.member_id = l.member_id GROUP BY 1", members}}},
		{"How many loans were damaged and how many were not?", []ranQuery{{"SELECT CASE WHEN damaged THEN 'yes' ELSE 'no' END AS d, count(*) AS n FROM loans GROUP BY 1", [][]string{{"d", "n"}, {"yes", "4"}}}}},
		{"What is the largest deposit?", []ranQuery{{"SELECT max(deposit) AS biggest FROM loans", one("biggest", "90")}}},
		{"What is the average deposit per loan this year?", []ranQuery{{"SELECT avg(deposit) AS a FROM loans WHERE lent_on >= '2026-01-01'", one("a", "31.5")}}},
		{"How many loans from 1 to 30 August 2026?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-01' AND lent_on < '2026-08-31'", one("n", "116")}}},
		{"How many loans this month so far?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on >= '2026-08-01' AND lent_on < '2026-08-31'", one("n", "116")}}},
		{"How many loans last month?", []ranQuery{{"SELECT count(*) AS n FROM loans WHERE lent_on >= date_trunc('month', current_date) - interval '1 month' AND lent_on < date_trunc('month', current_date)", one("n", "31")}}},
		{"How many members have no loans?", []ranQuery{{"SELECT count(*) AS n FROM members m LEFT JOIN loans l ON l.member_id = m.member_id WHERE l.loan_id IS NULL", one("n", "4")}}},
		{"How many members never borrowed, excluding Ludlow?", []ranQuery{{"SELECT count(*) AS n FROM members m WHERE NOT EXISTS (SELECT 1 FROM loans l WHERE l.member_id = m.member_id) AND m.town IS DISTINCT FROM 'Ludlow'", one("n", "4")}}},
		{"How many loans did we make?", []ranQuery{{`WITH x AS (SELECT * FROM loans) SELECT count(*) AS n FROM x`, one("n", "78")}}},
		{"How many loans did we make?", []ranQuery{{`SELECT count(*) AS n FROM loans WHERE note = 'it\'s'`, one("n", "78")}}},
	} {
		if note, _ := readTurn(c.asked, c.queries...); note != "" {
			t.Errorf("%s\n%s\nwas remarked on:%s", c.asked, c.queries[len(c.queries)-1].statement, note)
		}
	}
}

func TestACardSaysWhatItsQueryCovers(t *testing.T) {
	for statement, want := range map[string]string{
		"SELECT avg(deposit) AS a FROM loans": "Covers every row of loans.",
		"SELECT b.town, count(*) AS n FROM loans l JOIN branches b USING (branch_id) GROUP BY b.town":                                                                                          "Covers every row of loans joined to branches.",
		"SELECT count(*) AS n FROM public.loans WHERE condition = 'worn' AND lent_on >= '2026-08-01' AND lent_on < '2026-09-01'":                                                               "Covers only rows where condition is worn and lent_on is from 1 August 2026 to 31 August 2026.",
		"SELECT count(*) AS n FROM loans WHERE lent_on BETWEEN '2026-08-01' AND '2026-08-31' AND deposit > 20":                                                                                 "Covers only rows where lent_on is from 1 August 2026 to 31 August 2026 and deposit is over 20.",
		"SELECT count(*) AS n FROM loans WHERE damaged = false":                                                                                                                                "Covers only rows where damaged is false. Rows with no value in damaged are left out.",
		"SELECT count(*) AS n FROM loans WHERE damaged = false OR damaged IS NULL":                                                                                                             "Covers only rows where damaged is false or has no value.",
		"SELECT count(*) AS n FROM loans WHERE damaged IS NOT TRUE":                                                                                                                            "Covers only rows where damaged is false or has no value.",
		"SELECT count(*) AS n FROM loans WHERE insurer IN ('Fen Mutual', 'Ark')":                                                                                                               `Covers only rows where insurer is "Fen Mutual" or Ark.`,
		"SELECT count(*) AS n FROM loans WHERE insurer LIKE '%Mutual%'":                                                                                                                        "Covers only rows where insurer contains Mutual.",
		"SELECT count(*) AS n FROM loans WHERE seen_at <= '2026-06-30' AND seen_at >= '2026-06-01'":                                                                                            "",
		"SELECT count(*) AS n FROM loans WHERE deposit > (SELECT avg(deposit) FROM loans)":                                                                                                     "",
		"SELECT count(*) AS n FROM loans WHERE condition = 'worn' OR deposit > 5":                                                                                                              "Covers only rows where condition is worn or deposit is over 5.",
		"SELECT sum(CASE WHEN damaged THEN 1 END) AS n FROM loans":                                                                                                                             "Covers only rows where damaged is true.",
		"SELECT condition, count(*) AS n FROM loans GROUP BY condition HAVING count(*) > 5":                                                                                                    "",
		"SELECT count(*) AS n FROM loans l JOIN members m ON m.member_id = l.member_id AND m.town = 'Clun'":                                                                                    "",
		"SELECT m.full_name FROM members m LEFT JOIN loans l ON l.member_id = m.member_id WHERE l.member_id IS NULL":                                                                           "Covers only rows of members with no match in loans.",
		"SELECT count(*) AS n FROM tools t LEFT OUTER JOIN loans USING (tool_id) WHERE loans.tool_id IS NULL AND t.category = 'saw'":                                                           "Covers only rows of tools with no match in loans where category is saw.",
		"SELECT count(*) AS n FROM loans l LEFT JOIN members m ON l.member_id = m.member_id WHERE m.member_id IS NOT NULL":                                                                     "Covers only rows of loans with a match in members.",
		"SELECT count(*) AS n FROM branches b LEFT JOIN loans l ON l.branch_id = b.branch_id LEFT JOIN tools t ON t.branch_id = b.branch_id WHERE l.branch_id IS NULL AND t.branch_id IS NULL": "Covers only rows of branches with no match in loans and no match in tools.",
		"SELECT count(*) AS n FROM loans l LEFT JOIN members m ON l.member_id = m.member_id WHERE m.town IS NULL":                                                                              "",
		"SELECT count(*) AS n FROM loans l LEFT JOIN members m ON l.member_id = m.member_id WHERE m.town = 'Clun' OR m.town IS NULL":                                                           "",
		"SELECT count(*) AS n FROM loans l LEFT JOIN members m ON l.member_id = m.member_id WHERE l.insurer IS NULL":                                                                           "Covers only rows where insurer has no value.",
		"SELECT count(*) AS n FROM loans l JOIN members m ON l.member_id = m.member_id WHERE m.town IS NULL":                                                                                   "Covers only rows where town has no value.",
		"SELECT * FROM loans LIMIT 5":                                            "",
		"SELECT count(*) AS n FROM loans UNION ALL SELECT count(*) FROM members": "",
	} {
		_, card := readTurn("", ranQuery{statement, one("n", "78")})
		if got := card.basis(); got != want {
			t.Errorf("%s\nsays %q\nnot  %q", statement, got, want)
		}
	}
	_, card := readTurn("", conditions, ranQuery{"SELECT count(*) AS n FROM loans WHERE condition <> 'written-off'", one("n", "78")})
	if got, want := card.basis(), "Covers only rows where condition is not written-off. The column condition never holds written-off."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestACurrencyIsShownOnlyWhenSomethingNamesIt(t *testing.T) {
	const result = "# Query result: 1 row(s)\n\n**total_usd**: 97.5\n\n| total_usd |\n| --- |\n| 97.5 |\n\n[Open in Query](http://x/query?q=SELECT+sum%28fee%29+AS+total_usd)\n"
	for statement, want := range map[string]bool{
		"SELECT sum(fee) AS total_usd FROM loans": false,
		"SELECT total_usd FROM loans":             true,
		"SELECT sum(fee_usd) AS total FROM loans": true,
	} {
		if got := namesCurrency(currencySources(statement, result), "USD"); got != want {
			t.Errorf("%s names USD: %v", statement, got)
		}
	}
	for text, want := range map[string]bool{"amounts in GBP": true, "amountGbp": true, "£ sterling": true, "charge in pounds": true, "gbpx": false, "a charge": false} {
		if namesCurrency(text, "GBP") != want {
			t.Errorf("%q names GBP: %v", text, !want)
		}
	}
	r := &review{read: &evidence{}, queried: true, cards: func() []*QueryCard { return []*QueryCard{{Columns: []string{"total"}}} }}
	if got := r.plainMoney("It came to **£1,250.50**, or $3 k and 12 EUR in May 2026."); got != "It came to **1,250.50**, or 3 k and 12 in May 2026." {
		t.Error(got)
	}
	r.read.sources.WriteString("Charges are in pounds")
	if got := r.plainMoney("It came to £5 and $3."); got != "It came to £5 and 3." {
		t.Error(got)
	}
}

func TestACardAnAnswerDoesNotRestOnIsFolded(t *testing.T) {
	card := func() *QueryCard {
		return &QueryCard{RowCount: 1, Columns: []string{"staff_pay"}, Rows: [][]string{{"0"}}, read: []float64{0}}
	}
	for answer, folded := range map[string]bool{
		"I couldn't find a table that records what staff are paid.":       true,
		"None of these tables hold pay, so it cannot be worked out here.": true,
		"The hires table has no column for pay.":                          true,
		"Nobody was paid in May.":                                         false,
		"There were **0** payments to staff.":                             false,
		"The payments by month are on the card.":                          false,
	} {
		if got := shownCards([]*QueryCard{card()}, answer)[0].Superseded; got != folded {
			t.Errorf("%s: folded %v", answer, got)
		}
	}
}

// The words that say to leave something out are no kind of the thing they stand before.
func TestTheWordsThatLeaveSomethingOutAreNoKind(t *testing.T) {
	for _, words := range []string{"not counting", "don't count", "excluding", "exclude", "ignoring", "ignore", "leaving out", "leave out", "except", "except for", "apart from", "other than", "without", "not including", "omitting", "minus", "skipping"} {
		asked := "What deposits did we take in October, " + words + " loans that were worn?"
		if note, _ := readTurn(asked, conditions, ranQuery{"SELECT sum(deposit) AS total FROM loans WHERE lent_on >= '2026-10-01' AND lent_on < '2026-11-01' AND condition <> 'worn'", one("total", "2310")}); note != "" {
			t.Errorf("%q: %q", words, note)
		}
	}
	if note, _ := readTurn("What deposits did we take, not counting damp loans?", ranQuery{"SELECT sum(deposit) AS total FROM loans", one("total", "2310")}); !strings.Contains(note, "damp") {
		t.Errorf("a kind beside them is missed: %q", note)
	}
}
