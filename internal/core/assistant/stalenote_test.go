package assistant

import (
	"strings"
	"testing"
	"time"
)

// dated is rows of a date and a figure, the newest n steps after from.
func dated(from string, n int, step func(time.Time, int) time.Time) [][]string {
	start, _ := time.Parse(time.DateOnly, from)
	rows := [][]string{{"day", "loans"}}
	for i := range n {
		rows = append(rows, []string{step(start, i).Format("2006-01-02T15:04:05Z"), "12"})
	}
	return rows
}

func months(t time.Time, i int) time.Time  { return t.AddDate(0, i, 0) }
func back(t time.Time, i int) time.Time    { return t.AddDate(0, -i, 0) }
func eachDay(t time.Time, i int) time.Time { return t.AddDate(0, 0, i) }

func TestRowsThatEndBeforeThePeriodAskedAboutAreRemarkedOn(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	const all = "SELECT day, loans FROM loans_by_month"
	toJune := dated("2025-01-01", 18, months)
	for name, c := range map[string]struct {
		asked, statement string
		rows             [][]string
		// want is the month the rows are said to end with, or empty when nothing is said
		want string
	}{
		"a summary that stops in June":          {"How many more loans were there in November than in October?", all, toJune, "June 2026"},
		"its newest rows first":                 {"How many loans in November?", all + " ORDER BY day DESC LIMIT 6", dated("2026-06-01", 6, back), "June 2026"},
		"the months of the year before":         {"How many more loans were there in November than in October?", all + " WHERE EXTRACT(MONTH FROM day) IN (10, 11) ORDER BY day DESC", dated("2025-11-01", 2, back), "November 2025"},
		"this year by month":                    {"What was the busiest month this year?", all, toJune, "June 2026"},
		"the last quarter":                      {"How many loans last quarter?", all, toJune, "June 2026"},
		"a named quarter":                       {"How many loans in the third quarter?", all, toJune, "June 2026"},
		"days":                                  {"How many loans last month?", all, dated("2026-06-01", 20, eachDay), "June 2026"},
		"May as a month":                        {"How many loans in may?", all, dated("2025-01-01", 12, months), "December 2025"},
		"one that reaches the month":            {"How many loans in November?", all, dated("2025-01-01", 23, months), ""},
		"one that lacks only the running month": {"How many loans in December?", all, dated("2025-01-01", 23, months), ""},
		"one that is up to date":                {"What was the busiest month this year?", all, dated("2025-01-01", 23, months), ""},
		"a month it does have":                  {"How many loans in June?", all, toJune, ""},
		"a year in the question":                {"How many loans in November 2025?", all, toJune, ""},
		"an archive":                            {"How many loans does the archive have for November?", all, toJune, ""},
		"no period":                             {"How many loans do we have each month?", all, toJune, ""},
		"may as a word":                         {"How many loans may a member have?", all, dated("2025-01-01", 12, months), ""},
		"the table named":                       {"Show loans_by_month for this year", all, toJune, ""},
		"no dates":                              {"How many loans in November?", all, [][]string{{"kind", "n"}, {"a", "1"}, {"b", "2"}}, ""},
		"one row":                               {"Which day was busiest this year?", all + " ORDER BY loans DESC LIMIT 1", dated("2026-03-14", 1, eachDay), ""},
		"rows cut off by a limit":               {"How many loans in November?", all + " LIMIT 5", dated("2025-01-01", 5, months), ""},
		"members with the day each joined":      {"Who borrowed most this year?", "SELECT day, loans FROM members", [][]string{{"day", "loans"}, {"2021-03-04", "9"}, {"2019-11-20", "8"}}, ""},
		"the first and last day of each kind":   {"How many loans in November?", "SELECT kind, min(lent_on), max(lent_on) FROM loans GROUP BY kind", [][]string{{"kind", "first", "last"}, {"a", "2025-01-02", "2026-12-20"}, {"b", "2025-01-03", "2026-12-21"}}, ""},
		"some of the rows, picked out":          {"How many times a month did Ada borrow this year?", all + " WHERE member = 'Ada'", toJune, ""},
		"a forecast":                            {"How many loans in November?", all, dated("2026-12-01", 6, months), ""},
	} {
		t.Run(name, func(t *testing.T) {
			note, card := readTurnAt(now, libraryTables(), c.asked, ranQuery{c.statement, c.rows})
			if got := strings.Contains(note, "These rows end with"); got != (c.want != "") || !strings.Contains(note, c.want) {
				t.Errorf("%q: note = %q, want %q", c.asked, note, c.want)
			}
			for _, d := range card.doubts() {
				if d.kind() == "stale" && !d.besideOnly() {
					t.Error("an answer is sent back for it")
				}
			}
		})
	}
}

// Asked about a period after a table's last, a sum over it is empty and a list has no rows, so there is no last month to go by: gpt-oss answered that there were 0.
func TestNothingFoundForAPeriodIsNotTakenForNone(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	nothing := [][]string{{"month", "visits"}}
	for name, c := range map[string]struct {
		asked, statement string
		rows             [][]string
		// want is the newest what in which table the model is to look for, or empty when nothing is said
		want string
	}{
		"a sum":                       {"How many visits in the third quarter?", "SELECT SUM(visits) AS n FROM public.visits_by_month WHERE month >= '2026-07-01' AND month <= '2026-09-30'", one("n", none), "month in public.visits_by_month"},
		"a sum given as 0":            {"How many visits in November?", "SELECT COALESCE(SUM(visits), 0) AS n FROM visits_by_month WHERE month = '2026-11-01'", one("n", "0"), "month in visits_by_month"},
		"two sums in a list":          {"How many more visits in November than in October?", "SELECT SUM(CASE WHEN month = '2026-11-01' THEN visits END) AS a, SUM(CASE WHEN month = '2026-10-01' THEN visits END) AS b FROM visits_by_month", [][]string{{"a", "b"}, {none, none}}, "month in visits_by_month"},
		"no rows":                     {"How many visits in November?", "SELECT * FROM visits_by_month WHERE month = DATE '2026-11-01'", nothing, "month in visits_by_month"},
		"a count, through an alias":   {"How many visits in November?", "SELECT count(*) AS n FROM visits v WHERE v.seen_on >= '2026-11-01' AND v.seen_on < '2026-12-01'", one("n", "0"), "seen_on in visits"},
		"a sum that found some":       {"How many visits in November?", "SELECT SUM(visits) AS n FROM visits_by_month WHERE month = '2026-11-01'", one("n", "410"), ""},
		"a year long gone":            {"How many visits in November 2019?", "SELECT SUM(visits) AS n FROM visits_by_month WHERE month = '2019-11-01'", one("n", none), ""},
		"no period in the question":   {"How many visits do we have on the books?", "SELECT SUM(visits) AS n FROM visits_by_month WHERE month >= '2026-07-01'", one("n", none), ""},
		"a condition on more":         {"How many visits by cats in November?", "SELECT count(*) AS n FROM visits JOIN patients USING (patient_id) WHERE species = 'cat' AND seen_on >= '2026-11-01'", one("n", "0"), ""},
		"no dates in the statement":   {"How many visits in November?", "SELECT SUM(visits) AS n FROM visits_by_month", one("n", none), ""},
		"the table named in question": {"What does visits_by_month hold for November?", "SELECT * FROM visits_by_month WHERE month = '2026-11-01'", nothing, ""},
	} {
		t.Run(name, func(t *testing.T) {
			note, card := readTurnAt(now, vetTables("PostgreSQL"), c.asked, ranQuery{c.statement, c.rows})
			if got := strings.Contains(note, "Nothing was found for"); got != (c.want != "") || !strings.Contains(note, c.want) {
				t.Errorf("note = %q, want %q", note, c.want)
			}
			for _, d := range card.doubts() {
				if d.kind() == "stale" && !d.besideOnly() {
					t.Error("an answer is sent back for it")
				}
			}
		})
	}
}
