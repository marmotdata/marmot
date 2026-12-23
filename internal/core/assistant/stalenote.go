package assistant

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Asked how November compared with October, every model read a table of monthly totals that stops in June and gave the figures of the year before. The result itself shows it: its rows are one period after another and end well before the one asked about.

var (
	// longAgo is a question about the past, or one that names what is old or a time of year, whose period this does not work out.
	longAgo = regexp.MustCompile(`(?i)\b(?:19|20)\d\d\b|['’]\d\d\b|\bfy\s?\d\d|\b(?:previous|prior)\s+year\b|\b(?:before|until|till|ago|prior|previously|earlier|used to|ever|all[- ]time|half)\b|\bfirst\s+(?:\w+\s+)?(?:months|weeks|days)\b|\b(?:spring|summer|autumn|winter|season|easter|christmas|weekend|(?:start|beginning|end) of|back in)\b|\b(?:jan|feb|mar|apr|may|jun|jul|aug|sept?|oct|nov|dec)[a-z]*\s+\d\d\b|\bsame\s+\w+\s+last\b`)
	// openPeriod is one that runs up to now.
	openPeriod = regexp.MustCompile(`(?i)\b(?:so far|to date|ytd|recently|(?:this|current)\s+(?:year|quarter|month)|(?:last|past)\s+(?:\d+|two|three|four|five|six|twelve|few|couple of)\s+(?:weeks|months))\b`)
	lastPeriod = regexp.MustCompile(`(?i)\b(?:last|past|previous)\s+(year|quarter|month)\b`)
	quarter    = regexp.MustCompile(`(?i)\b(?:q([1-4])|(first|second|third|fourth)\s+quarter)\b`)
	since      = regexp.MustCompile(`(?i)\bsince\b`)
	// aMonth is a month whose name is also a word, where it can be no other.
	aMonth = regexp.MustCompile(`(?i)\b(?:in|of|for|from|during|to|than|and|with|between|since|about|last)\s+(?:march|may)\b|\b(?:march|may)\s+(?:was|were|had)\b`)
	// meantOld is a question that names what is meant to be old.
	meantOld = regexp.MustCompile(`(?i)\b(?:histor(?:y|ic|ical)|archived?|legacy|retired|old)\b`)
	// byDate is a condition on a part of a date, which the reader of statements does not follow.
	byDate = regexp.MustCompile(`(?i)^(?:extract|date_part|datepart|date_trunc|to_char|strftime|month|year|quarter|tomonth|toyear|toquarter|toyyyymm|tostartof\w+|format_date|interval|current_date|now|dateadd|date_add|date_sub|curdate)$`)
)

// orderedBy is what a statement's rows are in the order of, with a bracket when that is worked out.
var orderedBy = regexp.MustCompile("(?i)\\border\\s+by\\s+(?:\\w+\\.)?[\"`]?(\\w+\\s*\\(?)")

// compared is what a period that is named is held against, so it says no more of when.
var compared = regexp.MustCompile(`(?i)\bthe\s+(?:month|quarter)\s+before\b|\b(?:the\s+)?same\s+(?:month|quarter|time|period)\s+last\s+year\b|\b(?:with|to|than|against|vs\.?|versus)\s+last\s+year\b`)

func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// askedFrom is the first day of the last period a question asks about, and the words for it, as of now. One that is still running counts as now, since it is asked up to today. ok is false for a question that names none, or one of long ago.
func askedFrom(asked string, now time.Time) (from time.Time, words string, ok bool) {
	// The year it is now is no year of the past
	asked = strings.ReplaceAll(asked, fmt.Sprint(now.Year()), "this year")
	asked = compared.ReplaceAllString(asked, "")
	const today = "the time up to now"
	if since.MatchString(asked) && !meantOld.MatchString(asked) {
		return now, today, true
	}
	if longAgo.MatchString(asked) || meantOld.MatchString(asked) {
		return from, "", false
	}
	this := monthStart(now)
	consider := func(month time.Month, long int, named func(time.Time) string) {
		start := time.Date(now.Year(), month, 1, 0, 0, 0, 0, time.UTC)
		if start.After(now) {
			start = start.AddDate(-1, 0, 0)
		}
		name := named(start)
		if start.AddDate(0, long, 0).After(now) {
			start, name = now, today
		}
		if start.After(from) {
			from, words, ok = start, name, true
		}
	}
	for _, m := range quarter.FindAllStringSubmatch(asked, -1) {
		n := slices.Index([]string{"first", "second", "third", "fourth"}, strings.ToLower(m[2])) + 1
		if m[1] != "" {
			n = int(m[1][0] - '0')
		}
		consider(time.Month(3*n-2), 3, quarterWords)
	}
	for i, name := range monthNamed {
		if month := time.Month(i + 1); name.MatchString(asked) && (month != time.March && month != time.May || aMonth.MatchString(asked) && strings.Contains(strings.ToLower(aMonth.FindString(asked)), strings.ToLower(month.String()))) {
			consider(month, 1, func(t time.Time) string { return t.Format("January 2006") })
		}
	}
	// "November last year" is one month and "last year" another period
	if m := lastPeriod.FindStringSubmatch(asked); m != nil && (!ok || strings.EqualFold(m[1], "year")) {
		switch strings.ToLower(m[1]) {
		case "month":
			from = this.AddDate(0, -1, 0)
			return from, from.Format("January 2006"), true
		case "quarter":
			from = this.AddDate(0, -int(this.Month()-1)%3-3, 0)
			return from, quarterWords(from), true
		}
		return time.Date(now.Year()-1, 1, 1, 0, 0, 0, 0, time.UTC), fmt.Sprint(now.Year() - 1), true
	}
	if !ok && openPeriod.MatchString(asked) {
		return now, today, true
	}
	return from, words, ok
}

func quarterWords(start time.Time) string {
	return fmt.Sprintf("the quarter from %s", start.Format("January 2006"))
}

// series is when the newest period starts and ends in rows that are one period after another, as a summary's are: the first column has each date once, and they are the first of months or no more than a week apart. ok is false for any other rows, such as clients with the day each joined.
func series(rows [][]string) (newest, end time.Time, ok bool) {
	var days []time.Time
	monthly := true
	for _, row := range rows {
		day, read := chartTime(row[0])
		if !read {
			return newest, end, false
		}
		monthly = monthly && day.Day() == 1
		days = append(days, day)
	}
	slices.SortFunc(days, time.Time.Compare)
	if len(days) < 2 {
		return newest, end, false
	}
	for i := 1; i < len(days); i++ {
		if gap := days[i].Sub(days[i-1]); gap <= 0 || !monthly && gap > 7*24*time.Hour {
			return newest, end, false
		}
	}
	newest, before := days[len(days)-1], days[len(days)-2]
	if monthly {
		return newest, newest.AddDate(0, 12*(newest.Year()-before.Year())+int(newest.Month()-before.Month()), 0), true
	}
	return newest, newest.Add(newest.Sub(before)), true
}

// stale is the doubt that a result's rows end before the period the question asks about begins, and that a whole period more could have been added since. It goes by the question, the statement and the rows alone, so it says nothing where the rows have no dates, where a condition picks out some of the rows, which may be all there are of them, or where a LIMIT may have cut newer ones off.
func (r *reading) stale(asked string, now time.Time, columns []string, rows [][]string, whole bool) []doubt {
	from, words, ok := askedFrom(asked, now)
	if !ok || r.picksOut() || r.named(asked) {
		return nil
	}
	if r.empty {
		return r.nothingFor(words, from, now, rows)
	}
	if len(rows) < 2 {
		return nil
	}
	newest, end, ok := series(rows)
	limited := !whole || slices.ContainsFunc(r.selects, func(s *sqlSelect) bool { return s.limited })
	switch next := end.AddDate(0, max(1, 12*(end.Year()-newest.Year())+int(end.Month()-newest.Month())), 0); {
	case !ok, end.After(from), next.After(now), limited && !r.newestFirst(columns, rows):
		return nil
	}
	return []doubt{{"stale", fmt.Sprintf("These rows end with %s, and the question is about %s. If the statement's own dates leave out newer rows, change them. Otherwise this table may be a summary that is no longer filled, and newer rows may be in another table: find the one with a row for each single thing counted here, with search and fetch, and query that. Do not answer with an earlier year in place of the one asked about, unless no table has newer rows, and then say so first.", newest.Format("January 2006"), words)}}
}

// nothingFor is the doubt that a sum or a list of a period came back empty because the table ends before it: gpt-oss summed the third quarter of a table that stops in June and answered that there were 0 hires. What the rows do not show the newest date does, so the model is told to look at that. It goes by one select only, since in a comparison or a list of what lacks something nothing found is the answer.
func (r *reading) nothingFor(words string, asked, now time.Time, rows [][]string) []doubt {
	if len(r.selects) != 1 || !r.foundNone(rows) {
		return nil
	}
	s := r.selects[0]
	var column columnRef
	for _, t := range s.tests() {
		from, ok := t.from()
		switch {
		case !ok:
		case from.After(now):
			return nil
		case column.name == "":
			column = t.column
		}
	}
	if column.name == "" {
		return nil
	}
	table, _, ok := r.column(s, column)
	if !ok || r.reaches(table, column.name, asked) {
		return nil
	}
	return []doubt{{"stale", fmt.Sprintf("Nothing was found for %s. If the statement's dates are not that period, change them. Before you say there was none, query the newest %s in %s with max. If that is before then, the table may be a summary that is no longer filled, and none is not the answer: find the table with a row for each single thing counted here, with search and fetch, and query that.", words, column.name, table.name)}}
}

// from is the first day a test lets through, or false when it sets none.
func (t columnTest) from() (time.Time, bool) {
	if !slices.Contains([]string{"=", ">", ">=", "in", "between"}, t.op) || !t.period() {
		return time.Time{}, false
	}
	return chartTime(t.values[0].text)
}

// foundNone reports whether the rows say that no row was found, rather than that what was found comes to 0: a 0 says so only as a count or a sum.
func (r *reading) foundNone(rows [][]string) bool {
	columns := r.selects[0].columns
	for _, row := range rows {
		for i, cell := range row {
			if cell != "" && (i >= len(columns) || !columns[i].noneIsZero) {
				return false
			}
		}
	}
	return true
}

// reaches reports whether an earlier query of the turn read the newest of a table's column and it is in the period asked about or after it, so that nothing found there is the answer.
func (r *reading) reaches(table tableRef, column string, asked time.Time) bool {
	newest := regexp.MustCompile("(?i)\\bmax\\s*\\(\\s*(?:\\w+\\.)?[\"`]?" + regexp.QuoteMeta(column) + "\\b")
	from := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(table.short()) + `\b`)
	return slices.ContainsFunc(r.turn.cards, func(c *QueryCard) bool {
		at := newest.FindStringIndex(c.Statement)
		if at == nil || !from.MatchString(c.Statement) {
			return false
		}
		n := itemAt(c.Statement[:at[0]])
		inPeriod := func(row []string) bool {
			if n >= len(row) {
				return false
			}
			dates := row
			if n >= 0 {
				dates = row[n : n+1]
			}
			found := false
			for _, cell := range dates {
				if day, ok := chartTime(cell); ok {
					if day.Before(asked) {
						return false
					}
					found = true
				}
			}
			return found
		}
		// Only one row of a UNION is this table's, and which one is not known
		if union.MatchString(c.Statement) {
			return !slices.ContainsFunc(c.Rows, func(row []string) bool { return !inPeriod(row) })
		}
		return slices.ContainsFunc(c.Rows, inPeriod)
	})
}

var union = regexp.MustCompile(`(?i)\bunion\b`)

// itemAt is which item of the outermost select's list comes after the start of a statement, from 0: the commas of that list, not those in brackets or quotes. It is -1 inside a WITH or a FROM, whose columns the outer select may put anywhere.
func itemAt(start string) int {
	tokens, _ := sqlTokens(start)
	// Each bracket still open has the count of its own list, or -1 when it holds no select
	counts := []int{-1}
	for _, t := range tokens {
		last := len(counts) - 1
		switch {
		case t.is("("):
			counts = append(counts, -1)
		case t.is(")") && last > 0:
			counts = counts[:last]
		case t.is(",") && counts[last] >= 0:
			counts[last]++
		case t.is("select"):
			counts[last] = 0
		case t.is("from"):
			counts[last] = -1
		}
	}
	return counts[0]
}

// named reports whether a question names a table of the statement as the database does, as someone does who means that one.
func (r *reading) named(asked string) bool {
	return slices.ContainsFunc(r.selects, func(s *sqlSelect) bool {
		return slices.ContainsFunc(s.tables, func(t tableRef) bool {
			return strings.Contains(t.short(), "_") && strings.Contains(strings.ToLower(asked), strings.ToLower(t.short()))
		})
	})
}

// newestFirst reports whether a statement puts the highest of its first column first, so a LIMIT leaves out only older rows: its rows go down and no other column or sum is what they are in the order of.
func (r *reading) newestFirst(columns []string, rows [][]string) bool {
	for i, row := range rows[1:] {
		before, _ := chartTime(rows[i][0])
		if day, _ := chartTime(row[0]); !day.Before(before) {
			return false
		}
	}
	m := orderedBy.FindStringSubmatch(r.statement)
	if m == nil {
		return false
	}
	by := strings.TrimSpace(m[1])
	number := strings.Trim(by, "0123456789") == ""
	if of, worked := strings.CutSuffix(by, "("); worked {
		return byDate.MatchString(strings.TrimSpace(of))
	}
	return (!number || by == "1") && !slices.ContainsFunc(columns[1:], func(c string) bool { return strings.EqualFold(c, by) })
}

// picksOut reports whether a statement has a condition on anything but dates.
func (r *reading) picksOut() bool {
	for _, s := range r.selects {
		if s.having || s.partial || slices.ContainsFunc(s.tests(), func(t columnTest) bool { return !t.period() }) {
			return true
		}
		if slices.ContainsFunc(s.conditions(), (*condition).undated) {
			return true
		}
	}
	return false
}

// undated reports whether a condition holds one this does not read that is on something other than a date.
func (c *condition) undated() bool {
	if c.op == "unknown" {
		return !slices.ContainsFunc(c.words, func(t sqlToken) bool { return byDate.MatchString(t.text) })
	}
	return slices.ContainsFunc(c.kids, (*condition).undated)
}
