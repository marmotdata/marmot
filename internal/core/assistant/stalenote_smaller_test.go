package assistant

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// honeyTables are the tables of a honey co-operative.
func honeyTables() *noteTables {
	nt := newNoteTables()
	nt.lookups = maxNoteLookups
	for name, columns := range map[string][]string{
		"jars":        {"jar_id integer", "batch_id integer", "filled_on date", "best_before date", "sold_on date"},
		"daily_stock": {"day date", "jars_left integer", "discount numeric"},
		"inspections": {"inspection_id integer", "apiary_id integer", "inspected_on date", "mites integer"},
		"apiaries":    {"apiary_id integer", "apiary_name text"},
	} {
		var list []string
		for _, c := range columns {
			n, kind, _ := strings.Cut(c, " ")
			list = append(list, fmt.Sprintf(`{"column_name":%q,"data_type":%q}`, n, kind))
		}
		nt.assets[name] = &noteAsset{Name: name, Schema: map[string]string{"columns": "[" + strings.Join(list, ",") + "]"}, Providers: []string{"PostgreSQL"}}
		nt.ids["name tools\x00\x00"+name] = name
	}
	return nt
}

// A 0 that is worked out from rows, a period still to come, a list of what lacks something and a table whose newest date was just read are answers, not a table that ended.
func TestAZeroThatIsTheAnswerIsNotTakenForAnEndedTable(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	const november = "day >= '2026-11-01' AND day < '2026-12-01'"
	sold := ranQuery{"SELECT count(*) AS n FROM jars WHERE sold_on >= '2026-11-01' AND sold_on < '2026-12-01'", one("n", "0")}
	for name, c := range map[string]struct {
		asked   string
		queries []ranQuery
		want    bool
	}{
		"a count of none":              {"How many jars did we sell in November?", []ranQuery{sold}, true},
		"the newest date already read": {"How many jars did we sell in November?", []ranQuery{{"SELECT MAX(sold_on) AS newest FROM jars", one("newest", "2026-12-22")}, sold}, false},
		"a lowest of 0":                {"What was the lowest number of jars left in November?", []ranQuery{{"SELECT MIN(jars_left) AS lowest FROM daily_stock WHERE " + november, one("lowest", "0")}}, false},
		"an average of 0":              {"What was the average discount last month?", []ranQuery{{"SELECT AVG(discount) AS a FROM daily_stock WHERE " + november, one("a", "0.0")}}, false},
		"rows that each hold 0":        {"How many mites did each inspection find in November?", []ranQuery{{"SELECT mites FROM inspections WHERE inspected_on >= '2026-11-01' AND inspected_on < '2026-12-01'", [][]string{{"mites"}, {"0"}, {"0"}, {"0"}}}}, false},
		"no change between months":     {"How many more jars did we fill in November than in October?", []ranQuery{{"SELECT (SELECT count(*) FROM jars WHERE filled_on >= '2026-11-01' AND filled_on < '2026-12-01') - (SELECT count(*) FROM jars WHERE filled_on >= '2026-10-01' AND filled_on < '2026-11-01') AS more", one("more", "0")}}, false},
		"a month still to come":        {"How many jars expire in January?", []ranQuery{{"SELECT count(*) AS n FROM jars WHERE best_before >= '2027-01-01' AND best_before < '2027-02-01'", one("n", "0")}}, false},
		"what lacks one, EXCEPT":       {"Which apiaries have had no inspection since October?", []ranQuery{{"SELECT apiary_id FROM apiaries EXCEPT SELECT apiary_id FROM inspections WHERE inspected_on >= '2026-10-01'", [][]string{{"apiary_id"}}}}, false},
		"what lacks one, NOT IN":       {"Which apiaries have had no inspection since October?", []ranQuery{{"SELECT apiary_name FROM apiaries WHERE apiary_id NOT IN (SELECT apiary_id FROM inspections WHERE inspected_on >= '2026-10-01')", [][]string{{"apiary_name"}}}}, false},
		"what lacks one, NOT EXISTS":   {"Which apiaries have had no inspection since October?", []ranQuery{{"SELECT apiary_name FROM apiaries a WHERE NOT EXISTS (SELECT 1 FROM inspections i WHERE i.apiary_id = a.apiary_id AND i.inspected_on >= '2026-10-01')", [][]string{{"apiary_name"}}}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			note, _ := readTurnAt(now, honeyTables(), c.asked, c.queries...)
			if got := strings.Contains(note, "Nothing was found for"); got != c.want {
				t.Errorf("remarked = %v, want %v: %s", got, c.want, note)
			}
		})
	}
}

// A sum of none, a count of a join and a table whose newest date was read and is before the period are where the note is wanted; two counts taken from each other, or the newest date of another table, are not.
func TestATableThatEndedIsRemarkedOnHoweverItIsCounted(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	const asked = "How many jars did we sell in November?"
	const november = "sold_on >= '2026-11-01' AND sold_on < '2026-12-01'"
	count := ranQuery{"SELECT count(*) AS n FROM jars WHERE " + november, one("n", "0")}
	for name, c := range map[string]struct {
		queries []ranQuery
		want    bool
	}{
		"a sum ClickHouse gives as 0":            {[]ranQuery{{"SELECT sum(batch_id) AS n FROM jars WHERE " + november, one("n", "0")}}, true},
		"a rounded sum of none":                  {[]ranQuery{{"SELECT round(coalesce(sum(batch_id), 0), 2) AS n FROM jars WHERE " + november, one("n", "0")}}, true},
		"a cast count":                           {[]ranQuery{{"SELECT cast(count(*) AS integer) AS n FROM jars WHERE " + november, one("n", "0")}}, true},
		"a count of a join":                      {[]ranQuery{{"SELECT count(*) AS n FROM jars j JOIN apiaries a ON a.apiary_id = j.batch_id WHERE j.sold_on >= '2026-11-01' AND j.sold_on < '2026-12-01'", one("n", "0")}}, true},
		"the newest date read is before it":      {[]ranQuery{{"SELECT max(sold_on) AS newest FROM jars", one("newest", "2026-06-30")}, count}, true},
		"the newest of another table was read":   {[]ranQuery{{"SELECT max(sold_on) AS newest FROM hives", one("newest", "2026-12-22")}, count}, true},
		"two counts taken from each other are 0": {[]ranQuery{{"SELECT count(*) FILTER (WHERE sold_on < '2026-11-16') - count(*) FILTER (WHERE sold_on >= '2026-11-16') AS more FROM jars WHERE " + november, one("more", "0")}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			note, _ := readTurnAt(now, honeyTables(), asked, c.queries...)
			if got := strings.Contains(note, "Nothing was found for"); got != c.want {
				t.Errorf("remarked = %v, want %v: %s", got, c.want, note)
			}
		})
	}
}

// Only the newest date of the column itself says how far a table reaches, not a later date that was read beside it.
func TestALaterDateBesideTheNewestDoesNotSayTheTableReachesThePeriod(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	note, _ := readTurnAt(now, honeyTables(), "How many jars did we sell in November?",
		ranQuery{"SELECT max(sold_on) AS sold, max(best_before) AS best FROM jars", [][]string{{"sold", "best"}, {"2026-06-30", "2027-05-01"}}},
		ranQuery{"SELECT count(*) AS n FROM jars WHERE sold_on >= '2026-11-01' AND sold_on < '2026-12-01'", one("n", "0")})
	if !strings.Contains(note, "Nothing was found for") {
		t.Errorf("not remarked on: %q", note)
	}
}

// The newest date of a table is found where its query gives it: in its own row of a UNION and in the column a subquery stands in.
func TestTheNewestDateIsReadWhereItsQueryGivesIt(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	count := ranQuery{"SELECT count(*) AS n FROM jars WHERE sold_on >= '2026-11-01' AND sold_on < '2026-12-01'", one("n", "0")}
	for name, c := range map[string]struct {
		newest ranQuery
		want   bool
	}{
		"a UNION in which another table is newer": {ranQuery{"SELECT 'jars' AS t, max(sold_on) AS newest FROM jars UNION ALL SELECT 'daily_stock', max(day) FROM daily_stock", [][]string{{"t", "newest"}, {"jars", "2026-06-30"}, {"daily_stock", "2026-12-22"}}}, true},
		"a WITH":                           {ranQuery{"WITH x AS (SELECT count(*) AS n, max(sold_on) AS newest FROM jars) SELECT * FROM x", [][]string{{"n", "newest"}, {"900", "2026-12-20"}}}, false},
		"a comma and a bracket in a label": {ranQuery{"SELECT 'jars (all, ever' AS t, max(sold_on) AS newest FROM jars", [][]string{{"t", "newest"}, {"jars (all, ever", "2026-12-20"}}}, false},
		"a UNION in which both are new":    {ranQuery{"SELECT 'jars' AS t, max(sold_on) AS newest FROM jars UNION ALL SELECT 'daily_stock', max(day) FROM daily_stock", [][]string{{"t", "newest"}, {"jars", "2026-12-20"}, {"daily_stock", "2026-12-22"}}}, false},
		"a subquery in the list":           {ranQuery{"SELECT count(*) AS n, (SELECT max(sold_on) FROM jars) AS newest FROM jars", [][]string{{"n", "newest"}, {"900", "2026-12-20"}}}, false},
	} {
		note, _ := readTurnAt(now, honeyTables(), "How many jars did we sell in November?", c.newest, count)
		if got := strings.Contains(note, "Nothing was found for"); got != c.want {
			t.Errorf("%s: remarked = %v, want %v", name, got, c.want)
		}
	}
}

// A WITH names its columns, so the newest date is where the outer list puts it and not where the inner one did.
func TestTheNewestDateOfAWithIsReadWhereTheOuterListPutsIt(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	note, _ := readTurnAt(now, honeyTables(), "How many jars did we sell in November?",
		ranQuery{"WITH x AS (SELECT max(sold_on) AS sold, max(best_before) AS best FROM jars) SELECT best, sold FROM x", [][]string{{"best", "sold"}, {"2027-05-01", "2026-06-30"}}},
		ranQuery{"SELECT count(*) AS n FROM jars WHERE sold_on >= '2026-11-01' AND sold_on < '2026-12-01'", one("n", "0")})
	if !strings.Contains(note, "Nothing was found for") {
		t.Errorf("not remarked on: %q", note)
	}
}

// A subquery after FROM names its columns as a WITH does, and the outer list may put them anywhere.
func TestTheNewestDateOfASubqueryAfterFromIsNotTakenFromAnotherColumn(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	note, _ := readTurnAt(now, honeyTables(), "How many jars did we sell in November?",
		ranQuery{"SELECT sold, best FROM (SELECT max(sold_on) AS sold, max(best_before) AS best FROM jars) x", [][]string{{"sold", "best"}, {"2026-06-30", "2027-05-01"}}},
		ranQuery{"SELECT count(*) AS n FROM jars WHERE sold_on >= '2026-11-01' AND sold_on < '2026-12-01'", one("n", "0")})
	if !strings.Contains(note, "Nothing was found for") {
		t.Errorf("not remarked on: %q", note)
	}
}
