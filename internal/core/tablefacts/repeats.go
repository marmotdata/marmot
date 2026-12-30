package tablefacts

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Rows that repeat other rows make a sum too high by as much as they hold: a total kept beside its parts, or one thing filed twice under two names. Neither can be read off the names, so the sums of a table's numbers are compared, one category column at a time and period by period.
//
// Which columns are compared isn't left to their names, as there is no end of names for kinds: those named like one come first, then those with the fewest values in the first rows. The rule has to hold for whatever is compared.
//
// The rule, which was set before it was tried on any table and is not to be moved to suit one:
//   - One value of the column is compared with all others together, and any two values with each other.
//   - Only whole periods count in which both sides have rows with a number and not both come to 0. There are 8 at least, and each side has 5 rows at least.
//   - Two sums are the same when they differ by no more than 1, or a thousandth of a sum below 1000, or a millionth of a larger one, which is what rounding leaves.
//   - 9 of 10 periods agree at least, and 8 of those that do have sums unlike each other, so that one figure repeated each year counts once.
//   - It could not well be chance. Take p, the odds that two unrelated sums agree in one period: how many places there are for a sum to fall on that would count as the same, over how far a sum strays from the middle of the period before it and the one after it. The odds of k agreements among n periods are at most C(n,k)·p^k, and only odds of 1 in 10^12 or less are told.
//
// That last bar comes from how much is compared and from nothing else. A column of 50 values gives 50 totals and 1225 pairs, with 10 such columns and 6 numbers 77 thousand comparisons a table, and 10 thousand tables 8·10^8. At 10^-12 each that is one false find in some 1300 catalogues of that size. Were every one of those columns to have 200 values, the most that are compared, it would be 1.2 million a table and one in some 80 catalogues. Small counts, sums that hardly move and sums that follow a straight line get a p near 1 and are never told, however well they agree.
//
// What is told is what was counted, that sums are the same. Whether rows were filed twice is for a person to say.

const (
	minPeriods = 8
	minRows    = 5
	// maxChance is the most that the odds of a find by chance may be.
	maxChance = 1e-12
	// maxPeriods is how many periods are listed beside each value, and lastPeriods how many of a table too large to be read in full.
	maxPeriods  = 150
	lastPeriods = 12
	// maxNumbers is how many columns of a table are summed, and maxRepeats how many finds are kept of one column.
	maxNumbers = 6
	// maxCompared is the most values a column has whose sums are compared, as long as they and the periods make no more than maxCells rows.
	maxCompared = 200
	maxCells    = 10_000
	// maxUnlisted is how many columns are compared that no name says hold kinds, of maxLooked that are looked at in the first headRows rows.
	maxUnlisted = 5
	maxLooked   = 20
	headRows    = 10_000
	maxRepeats  = 3
	// readBytes is the most of a large table that is read for its last periods.
	readBytes = 1 << 30
	// noSums stands among the columns that are skipped for the sums beside a listing. No column that is counted has parentheses in its name.
	noSums = "sum()"
)

// Agreement is in how many periods the sums of one column were the same on both sides, of those in which both had any.
type Agreement struct {
	Column  string `json:"column"`
	Periods int    `json:"periods"`
	Of      int    `json:"of"`
} // @name RepeatedNumber

// Repeat is that the rows with one value of a column add up to the same as other rows of the table, period by period.
type Repeat struct {
	// ID names the line for turning it off.
	ID    string `json:"id"`
	Value Value  `json:"value"`
	// With is the value the other rows have, or absent when they are all others.
	With *Value `json:"with,omitempty"`
	// Same are the numbers whose sums agree, and Differs those whose sums don't.
	Same    []Agreement `json:"same"`
	Differs []string    `json:"differs,omitempty"`
	// Period is the column that says which period a row is of, and Grain what is taken for one: year, quarter or month.
	Period string `json:"period"`
	Grain  string `json:"grain" enums:"year,quarter,month"`
	// Latest is set when only the last periods were read, since the table is too large.
	Latest bool `json:"latest,omitempty"`
	// Guess is set when nothing says that the numbers add up, so that the rows need not be there twice. Only a person is shown one.
	Guess bool `json:"guess,omitempty"`
	// Confirmed is who said that it is right where nothing else does.
	Confirmed *Confirmed `json:"confirmed,omitempty"`
	CheckedAt time.Time  `json:"checked_at"`
	// Source and Statement say what was run where.
	Source    string `json:"source"`
	Statement string `json:"statement"`
} // @name RepeatedRows

func repeatID(column string, value Value, with *Value) string {
	to := []string{value.said()}
	if with != nil {
		to = append(to, with.said())
	}
	return lineID(kindRepeats, column, to...)
}

var (
	numberType = regexp.MustCompile(`(?i)^(?:nullable\()?(?:u?(?:tiny|small|medium|big|huge)?int(?:eger)?(?:\d{1,3})?|number|(?:big)?numeric|(?:big)?decimal\d*|dec|double(?: precision)?|float\d*|real)\b[^\[\]]*$`)
	// notSummed are the last words of a number that identifies, places or ranks something, and neverSummed those that anywhere in a name make it a rate, a share, an average or a price, whose sum nobody asks for.
	notSummed   = strings.Fields(`id ids code codes cd no nr num number key zip zipcode postcode postal phone fax year yr month day week weekday quarter hour minute second date time period yearmonth footnote footnotes note notes seq sequence row line order rank ranking position version revision level grade lat latitude lon lng long longitude x y index idx flag status type age isbn ean sku fips naics sic iso`)
	neverSummed = strings.Fields(`pct percent percentage percentages perc rate rates ratio ratios avg average averages mean median min max footnote price prices share probability proportion score index indices indexes density`)
	// saysRate is a description that gives a rate by its unit or by what it is a part of, such as "Exports as a share of output", "Yield (t/ha)" or "Deaths per 1,000 births". Tonnes per country are a sum.
	saysRate = regexp.MustCompile(`(?i)(?:^|\bin |\()\s*(?:%|‰|per ?cent|percentage points?|pct|basis points?|\p{L}+ ?/ ?\p{L}+)(?:\W|$)|unit:?\s*(?:%|‰|per ?cent|pct|\p{L}+/\p{L}+)|(?:%|per ?cent) of\b|\bas (?:an? )?(?:share|percentage|proportion|ratio|rate|index|average)\b|\bper (?:\d|capita|cent\b|unit|head|person|inhabitant|hundred|thousand|million|hectare|ha\b|acre|tonne|ton\b|kg|kilo|lit(?:re|er)|km|mile|m2|square|hour|minute|second|[km]wh)`)
	// headOf ends where a description stops naming what it is of and says more: "Amount of tax at the reduced rate" is an amount.
	headOf = regexp.MustCompile(`(?i)[.,;:(]|\b(?:of|in|per|by|for|at|with|without|from|to|excluding|including|and|before|after)\b`)
)

// isRate reports whether a column holds rates, shares, averages or prices, by its name, or by the unit or the kind of figure that its descriptions give.
func isRate(name string, descriptions ...string) bool {
	rate := func(words []string) bool {
		return slices.ContainsFunc(words, func(w string) bool {
			// unitprice is one, while corporate only ends like one
			return slices.ContainsFunc(neverSummed, func(n string) bool { return w == n || len(n) >= len("price") && strings.HasSuffix(w, n) })
		})
	}
	if words := sensitivity.Words(name); rate(words) || slices.Index(words, "per") > 0 {
		return true
	}
	return slices.ContainsFunc(descriptions, func(d string) bool {
		head := strings.TrimSpace(d)
		if at := headOf.FindStringIndex(head); at != nil {
			head = head[:at[0]]
		}
		return saysRate.MatchString(d) || rate(sensitivity.Words(head))
	})
}

// rated is isRate with what the source and people say of a column of the table.
func (t *table) rated(c asset.SchemaColumn) bool { return isRate(c.Name, t.said(c)...) }

// said is what the source and people say of a column.
func (t *table) said(c asset.SchemaColumn) []string {
	said := []string{c.Comment}
	if t != nil && t.Asset != nil {
		for _, m := range t.Marked {
			if strings.EqualFold(m.Name, c.Name) {
				said = append(said, m.Description)
			}
		}
	}
	return said
}

// numbers are the columns of a table that can be summed, but for its keys and what points elsewhere.
func numbers(columns []asset.SchemaColumn, t Table, about *table) []asset.SchemaColumn {
	out := summable(columns, t, about)
	return out[:min(len(out), maxNumbers)]
}

func summable(columns []asset.SchemaColumn, t Table, about *table) []asset.SchemaColumn {
	keys := map[string]bool{}
	for _, c := range t.Key {
		keys[strings.ToLower(c)] = true
	}
	for _, ref := range t.References {
		for _, c := range ref.Columns {
			keys[strings.ToLower(c)] = true
		}
	}
	var out []asset.SchemaColumn
	for _, c := range columns {
		words := slices.DeleteFunc(sensitivity.Words(c.Name), func(w string) bool { return strings.Trim(w, "0123456789") == "" })
		if len(words) == 0 || keys[strings.ToLower(c.Name)] || !numberType.MatchString(c.Type) || words[0] == "is" || words[0] == "has" || slices.Contains(notSummed, words[len(words)-1]) {
			continue
		}
		if about.rated(c) {
			continue
		}
		if _, period := periodRank(c); period {
			continue
		}
		if _, kind := categoryRank(c); !kind {
			out = append(out, c)
		}
	}
	return out
}

// someone are words of a column that may name people, whose values are not to stand in a sentence even when they add up alike.
var someone = strings.Fields(`manager managers person people salesperson salesman saleswoman buyer author analyst engineer inspector officer captain pilot player athlete supervisor assignee assigned reporter requester requestor approver approved reviewer editor crew respondent judge lawyer attorney politician candidate winner surveyor auditor clerk cashier courier assistant director secretary comment comments remark remarks description text title note notes memo message address street email phone url path hash token`)

// ofTime are how a column ends that is no kind either, though it may not name the table's period.
var ofTime = strings.Fields(`year yr years month quarter week day days date time timestamp`)

// mayCompare reports whether what the rows with each value of a column come to may be compared, whatever the column is called. What it holds isn't known, so its values are not listed, and one of them is told only when its rows add up to the same as others.
func mayCompare(c asset.SchemaColumn) bool {
	if _, ok := categoryRank(c); ok {
		return true
	}
	kind, words := strings.ToLower(c.Type), sensitivity.Words(c.Name)
	if len(words) == 0 || !strings.Contains(kind, "enum") && slices.ContainsFunc(otherTypes, func(t string) bool { return strings.Contains(kind, t) }) {
		return false
	}
	if _, period := periodRank(c); period {
		return false
	}
	if slices.Contains(ofTime, words[len(words)-1]) {
		return false
	}
	return !slices.ContainsFunc(words, func(w string) bool {
		// A fuel has a name and an id as people have
		return w != "name" && w != "id" && slices.Contains(ofOnePerson, w) || slices.Contains(ofPerson, w) || slices.Contains(someone, w) || slices.Contains(peopleWords, w) ||
			slices.ContainsFunc(slices.Concat(peopleParts, closedParts), func(p string) bool { return strings.Contains(w, p) })
	})
}

// unlisted are the columns besides some whose values may be kinds by what they hold and not by what they are called. A number that is summed is none, nor is a rate, nor is a key by itself.
func unlisted(columns, besides []asset.SchemaColumn, t Table, about *table) []asset.SchemaColumn {
	sums := summable(columns, t, about)
	in := func(list []asset.SchemaColumn, c asset.SchemaColumn) bool {
		return slices.ContainsFunc(list, func(o asset.SchemaColumn) bool { return o.Name == c.Name })
	}
	var out []asset.SchemaColumn
	for _, c := range columns {
		alone := len(t.Key) == 1 && strings.EqualFold(t.Key[0], c.Name)
		if len(out) < maxLooked && !alone && mayCompare(c) && !in(besides, c) && !in(sums, c) && (!numberType.MatchString(c.Type) || !about.rated(c)) {
			out = append(out, c)
		}
	}
	return out
}

// kindly are those of some columns that hold few values, the fewest first, by how many different ones the first rows of the table have. That can rule a column out and never in: what the table's other rows hold shows when it is listed.
func kindly(columns []asset.SchemaColumn, row []any, most int) []asset.SchemaColumn {
	many := map[string]int64{}
	var out []asset.SchemaColumn
	for i, c := range columns {
		if n, ok := number(row[i]); ok && n > 0 && n <= int64(most) {
			// One alone may be all that a table in order starts with
			if n == 1 {
				n = maxCompared + 1
			}
			many[c.Name] = n
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b asset.SchemaColumn) int { return int(many[a.Name] - many[b.Name]) })
	return out[:min(len(out), maxUnlisted)]
}

// compared is how many values of a column may be compared by a calendar, so that a listing stays small.
func (c calendar) compared() int {
	if c.by == "" {
		return maxKinds
	}
	return max(maxKinds, min(maxCompared, maxCells/(c.most+3)))
}

// calendar is the periods of a table that sums are taken by.
type calendar struct {
	column asset.SchemaColumn
	// by is what a statement groups by, and grain what one of its values is.
	by    string
	grain grain
	// from and to are the first moment and the one after the last of what may be compared.
	from, to time.Time
	most     int
	latest   bool
	// like is a period as the column writes it.
	like string
}

// calendarOf chooses the periods for a column with a span, or reports false when it has too few or too many. text says that days are text, as SQLite keeps them.
func calendarOf(c asset.SchemaColumn, quoted, first, last string, now time.Time, text bool) (calendar, bool) {
	from, to, ok := endsOf(c.Name, first, last)
	if !ok {
		return calendar{}, false
	}
	cal := calendar{column: c, by: quoted, grain: from.grain, from: from.from, to: to.to, like: first}
	// The period that now falls in may still get rows, wherever its time zone has it end
	if today := now.Add(-aDay); cal.to.After(today) {
		cal.to = today
	}
	if from.grain == byDay {
		text = text || !dayType.MatchString(c.Type)
		if text && !strings.Contains(first, "-") {
			return calendar{}, false
		}
		cal.grain = byYear
		if whole(byYear, cal.from, cal.to) < minPeriods {
			cal.grain = byMonth
		}
		cal.by = partOf(quoted, cal.grain, text)
	}
	cal.most = whole(cal.grain, cal.from, cal.to)
	return cal, cal.most >= minPeriods && cal.most <= maxPeriods
}

// calendarIn is the calendar of the column likeliest to say what period a row is about, among those whose span was just read. One that says when rows were written is none.
func calendarIn(facts []fact, columns []asset.SchemaColumn, quote func(string) string, now time.Time, text bool) (calendar, bool) {
	for _, c := range periodColumns(columns) {
		i := slices.IndexFunc(facts, func(f fact) bool { return f.column == c.Name && f.counted.Last != "" })
		if rank, _ := periodRank(c); i < 0 || rank >= written {
			continue
		}
		if cal, ok := calendarOf(c, quote(c.Name), facts[i].counted.First, facts[i].counted.Last, now, text); ok {
			return cal, true
		}
	}
	return calendar{}, false
}

// read is periodOf for a column of which it is known what its periods are.
func (c calendar) read(s string) (period, bool) {
	if c.grain == bySplit {
		return splitOf(s)
	}
	return periodOf(s)
}

// partOf is the year or the month of a day as a statement writes it.
func partOf(quoted string, g grain, text bool) string {
	switch {
	case text && g == byYear:
		return "substr(" + quoted + ", 1, 4)"
	case text:
		return "substr(" + quoted + ", 1, 7)"
	case g == byYear:
		return "EXTRACT(YEAR FROM " + quoted + ")"
	}
	return "EXTRACT(YEAR FROM " + quoted + ") * 100 + EXTRACT(MONTH FROM " + quoted + ")"
}

// whole is how many whole periods lie between two moments.
func whole(g grain, from, to time.Time) int {
	n := 0
	for at := start(g, from); !at.After(to) && n <= maxPeriods+1; n++ {
		at = after(g, at)
		if at.After(to) {
			break
		}
	}
	return n
}

// start is the first period that begins no sooner than a moment.
func start(g grain, at time.Time) time.Time {
	p, _ := periodOf(g.written(at))
	if p.from.Before(at) {
		return p.to
	}
	return p.from
}

func after(g grain, at time.Time) time.Time {
	p, _ := periodOf(g.written(at))
	return p.to
}

// latestOf is the last whole periods of a calendar, with what a statement has to ask for to read no other.
func (c calendar) latestOf(quoted string) (calendar, string) {
	c.latest = true
	begin, _ := periodOf(c.grain.written(c.to))
	at := begin.from
	for range lastPeriods {
		p, _ := periodOf(c.grain.written(at.Add(-1)))
		at = p.from
	}
	if at.After(c.from) {
		c.from = at
	}
	c.to = begin.from
	c.most = whole(c.grain, c.from, c.to)
	low, high := byDay.written(c.from), byDay.written(c.to)
	if c.by == quoted {
		low, high = c.grain.writtenAs(c.from, c.like), c.grain.writtenAs(c.to, c.like)
	}
	if c.by != quoted || !numberType.MatchString(c.column.Type) {
		low, high = "'"+low+"'", "'"+high+"'"
	}
	return c, " WHERE " + quoted + " >= " + low + " AND " + quoted + " < " + high
}

// sums is what the rows with one value come to in each period.
type sums struct {
	rows int64
	// of has a sum for each number by period, and none where every row is empty.
	of []map[time.Time]float64
}

func (s *sums) add(at time.Time, n int64, cells []any) {
	s.rows += n
	for i, cell := range cells {
		if s.of[i] == nil {
			s.of[i] = map[time.Time]float64{}
		}
		if v, ok := decimal(cell); ok {
			s.of[i][at] += v
		}
	}
}

// decimal reads a number, which a plugin may send as text.
func decimal(cell any) (float64, bool) {
	var v float64
	switch c := cell.(type) {
	case nil, bool:
		return 0, false
	case float64:
		v = c
	case float32:
		v = float64(c)
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(c), 64)
		if err != nil {
			return 0, false
		}
		v = n
	case fmt.Stringer:
		return decimal(c.String())
	default:
		n, ok := number(cell)
		if !ok {
			return 0, false
		}
		v = float64(n)
	}
	return v, !math.IsNaN(v) && !math.IsInf(v, 0)
}

// grouped takes a listing by value and period apart: into the listing by value alone, with the rows of every period, and what each value comes to in the periods that count.
func grouped(rows [][]any, cal calendar, count int, kind string) (listed [][]any, by map[string]*sums, ok bool) {
	at := map[string]int{}
	by = map[string]*sums{}
	for _, row := range rows {
		if len(row) != 3+count {
			return nil, nil, false
		}
		n, isCount := number(row[2])
		if !isCount || n < 1 {
			return nil, nil, false
		}
		key := ""
		if row[0] != nil {
			v, isValue := valueOf(row[0], kind)
			if !isValue {
				return nil, nil, false
			}
			key = "=" + v.Value
		}
		i, seen := at[key]
		if !seen {
			i = len(listed)
			at[key] = i
			listed = append(listed, []any{row[0], int64(0)})
			by[key] = &sums{of: make([]map[time.Time]float64, count)}
		}
		listed[i][1] = listed[i][1].(int64) + n //nolint:forcetypeassert // put there above
		p, isPeriod := cal.read(periodCell(row[1]))
		if !isPeriod || p.grain != cal.grain || p.from.Before(cal.from) || p.to.After(cal.to) {
			continue
		}
		by[key].add(p.from, n, row[3:])
	}
	return listed, by, true
}

// repeats compares what the values of a column come to. kept are those that may be told, and the rest count among all others alone.
func repeats(column string, by map[string]*sums, kept []Value, numbers []asset.SchemaColumn, cal calendar) []Repeat {
	everything := &sums{of: make([]map[time.Time]float64, len(numbers))}
	for i := range numbers {
		everything.of[i] = map[time.Time]float64{}
	}
	for _, s := range by {
		everything.rows += s.rows
		for i, of := range s.of {
			for at, v := range of {
				everything.of[i][at] += v
			}
		}
	}
	others := func(key string) *sums {
		out := &sums{rows: everything.rows - by[key].rows, of: make([]map[time.Time]float64, len(numbers))}
		for i := range numbers {
			out.of[i] = map[time.Time]float64{}
			for k, s := range by {
				if k == key {
					continue
				}
				for at, v := range s.of[i] {
					out.of[i][at] += v
				}
			}
		}
		return out
	}
	compare := func(a, b *sums, value Value, with *Value) (Repeat, bool) {
		r := Repeat{ID: repeatID(column, value, with), Value: value, With: with, Period: cal.column.Name, Grain: [...]string{"day", "month", "quarter", "year", "year"}[cal.grain], Latest: cal.latest}
		if a == nil || b == nil || a.rows < minRows || b.rows < minRows {
			return r, false
		}
		for i, c := range numbers {
			same, of, v := agree(a.of[i], b.of[i], minPeriods, maxChance)
			switch v {
			case theSame:
				r.Same = append(r.Same, Agreement{Column: c.Name, Periods: same, Of: of})
			case different:
				r.Differs = append(r.Differs, c.Name)
			}
		}
		return r, len(r.Same) > 0
	}
	var out []Repeat
	total := map[string]bool{}
	if len(by) > 2 {
		for _, v := range kept {
			if r, ok := compare(by["="+v.Value], others("="+v.Value), v, nil); ok {
				total[v.Value] = true
				out = append(out, r)
			}
		}
	}
	for i, a := range kept {
		for _, b := range kept[i+1:] {
			if total[a.Value] || total[b.Value] {
				continue
			}
			if r, ok := compare(by["="+a.Value], by["="+b.Value], a, &b); ok {
				out = append(out, r)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Repeat) int {
		if a.With == nil != (b.With == nil) {
			return map[bool]int{true: -1, false: 1}[a.With == nil]
		}
		return len(b.Same) - len(a.Same)
	})
	return out[:min(len(out), maxRepeats)]
}

// verdict is what came of comparing two rows of sums.
type verdict int

const (
	// unsure means that they are too few or too alike to say.
	unsure verdict = iota
	theSame
	different
)

// agree compares two sides period by period by the rule above. least is how many periods it takes and chance the most that the odds may be.
func agree(a, b map[time.Time]float64, least int, chance float64) (same, of int, v verdict) {
	var periods []time.Time
	for at, x := range a {
		if y, both := b[at]; both && (x != 0 || y != 0) {
			periods = append(periods, at)
		}
	}
	slices.SortFunc(periods, time.Time.Compare)
	of = len(periods)
	if of < least {
		return 0, of, unsure
	}
	xs, ys := make([]float64, of), make([]float64, of)
	for i, at := range periods {
		xs[i], ys[i] = a[at], b[at]
	}
	alike := func(i int) bool {
		size := max(math.Abs(xs[i]), math.Abs(ys[i]))
		return math.Abs(xs[i]-ys[i]) <= max(min(1, size/1000), size/1e6)*(1+1e-9)
	}
	for i := range xs {
		if alike(i) {
			same++
		}
	}
	if 10*(of-same) > of {
		return same, of, different
	}
	step := stepOf(append(slices.Clone(xs), ys...))
	var agreed []float64
	widest := 0.0
	for i, x := range xs {
		size := max(math.Abs(x), math.Abs(ys[i]))
		room := max(min(1, size/1000), size/1e6)
		widest = max(widest, 2*room)
		if step > 0 {
			widest = max(widest, (2*math.Floor(room/step*(1+1e-9))+1)*step)
		}
		if alike(i) {
			agreed = append(agreed, x)
		}
	}
	// Those that differ by no more than two that count as the same are one
	slices.Sort(agreed)
	k, last := 0, math.Inf(-1)
	for _, x := range agreed {
		if x-last > max(min(1, math.Abs(x)/1000), math.Abs(x)/1e6)*(1+1e-9) {
			k, last = k+1, x
		}
	}
	strays := min(strayOf(xs), strayOf(ys))
	if k < least || strays <= 0 {
		return same, of, unsure
	}
	p := min(1, widest/strays)
	n, _ := math.Lgamma(float64(of + 1))
	m, _ := math.Lgamma(float64(k + 1))
	l, _ := math.Lgamma(float64(of - k + 1))
	if n-m-l+float64(k)*math.Log(p) > math.Log(chance) {
		return same, of, unsure
	}
	return same, of, theSame
}

// strayOf is how far a sum usually is from the middle of its two neighbours.
func strayOf(xs []float64) float64 {
	var off []float64
	for i := 1; i < len(xs)-1; i++ {
		off = append(off, math.Abs(xs[i]-(xs[i-1]+xs[i+1])/2))
	}
	if len(off) == 0 {
		return 0
	}
	slices.Sort(off)
	return off[len(off)/2]
}

// stepOf is the largest number that all of some are multiples of, which is how far apart the places are that a sum may fall on, or 0 when there is none to speak of.
func stepOf(xs []float64) float64 {
	scale := 1.0
	for range 7 {
		var g int64
		whole := true
		for _, x := range xs {
			n := math.Round(x * scale)
			if math.Abs(n) >= 1<<53 || math.Abs(x*scale-n) > max(1e-6, math.Abs(n)*1e-12) {
				whole = false
				break
			}
			for m := int64(math.Abs(n)); m != 0; {
				g, m = m, g%m
			}
		}
		if whole {
			return float64(g) / scale
		}
		scale *= 10
	}
	return 0
}

// Said is what was counted, in one sentence without its end. column is the one that tells the rows apart.
func (r Repeat) Said(column string) string {
	if len(r.Same) == 0 {
		return ""
	}
	var names []string
	least := r.Same[0]
	for _, s := range r.Same {
		names = append(names, s.Column)
		if s.Periods*least.Of < least.Periods*s.Of {
			least = s
		}
	}
	add, does := "add", "don't"
	if len(names) == 1 {
		add = "adds"
	}
	if len(r.Differs) == 1 {
		does = "doesn't"
	}
	to := "as all other values of " + name(column) + " together"
	if r.With != nil {
		to = "as where it is " + r.With.said()
	}
	periods := fmt.Sprintf("in %d of %d %ss", least.Periods, least.Of, r.Grain)
	if r.Latest {
		periods = fmt.Sprintf("in %d of its last %d whole %ss, the only ones read", least.Periods, least.Of, r.Grain)
	}
	but := ""
	if len(r.Differs) > 0 {
		but = "; " + someOf(r.Differs) + " " + does
	}
	return fmt.Sprintf("Where %s is %s, %s %s up to the same %s, %s%s (counted on %s in %s)", name(column), r.Value.said(), someOf(names), add, to, periods, but, r.CheckedAt.UTC().Format("2 January 2006"), cut(line(r.Source), maxSource))
}

// someOf names three things at most.
func someOf(names []string) string {
	if len(names) > 3 {
		return fmt.Sprintf("%s, %s and %d more", name(names[0]), name(names[1]), len(names)-2)
	}
	if len(names) == 1 {
		return name(names[0])
	}
	return and(names)
}

// sumsUp are the functions that a row that is there twice makes too high.
var sumsUp = regexp.MustCompile(`\b(?:sum|total|sumif|sum_if)\s*\(([^()]*(?:\([^()]*\)[^()]*)*)\)`)

// addsBoth reports whether a statement adds a number up over the rows of both sides: it sums the number, does not tell the column's values apart and leaves neither side out. What isn't made out counts as told apart.
func (s statement) addsBoth(column string, r Repeat) bool {
	summed := false
	for _, m := range sumsUp.FindAllStringSubmatch(s.code, -1) {
		summed = summed || slices.ContainsFunc(r.Same, func(a Agreement) bool { return Names(m[1], strings.ToLower(a.Column)) })
	}
	if !summed {
		return false
	}
	name := strings.ToLower(column)
	in, out := map[string]bool{}, map[string]bool{}
	for i := 0; ; {
		j := strings.Index(s.code[i:], name)
		if j < 0 {
			break
		}
		at := i + j + len(name)
		i = at
		if !Names(s.code[max(0, at-len(name)-4):min(len(s.code), at+4)], name) {
			continue
		}
		rest := s.text[at:]
		rest = rest[len(castTo.FindString(rest)):]
		m := chosen.FindStringSubmatch(rest)
		if m == nil {
			return false
		}
		into := in
		if m[1] == "<>" || m[1] == "!=" || m[2] != "" {
			into = out
		}
		for _, v := range literal.FindAllStringSubmatch(m[0], -1) {
			into[strings.ReplaceAll(v[1]+v[2], "''", "'")] = true
		}
	}
	has := func(v Value, in map[string]bool) bool { return in[strings.ToLower(v.Value)] }
	if has(r.Value, out) || r.With != nil && has(*r.With, out) {
		return false
	}
	if len(in) == 0 {
		return true
	}
	return has(r.Value, in) && (r.With == nil && len(in) > 1 || r.With != nil && has(*r.With, in))
}

var (
	chosen  = regexp.MustCompile(`^(?:(=|<>|!=)\s*(?:'(?:[^']|'')*'|\d+)|(not\s+)?in\s*\((?:\s*(?:'(?:[^']|'')*'|\d+)\s*,?)+\))`)
	literal = regexp.MustCompile(`'((?:[^']|'')*)'|\b(\d+)\b`)
)

// twiceLine is the line for a statement that adds rows up twice, and the measurement it is from.
func (t Table) twiceLine(statement string) (Measured, Repeat, string) {
	if !slices.ContainsFunc(t.Measured, func(m Measured) bool { return len(m.Repeats) > 0 }) {
		return Measured{}, Repeat{}, ""
	}
	sql := readStatement(statement)
	for _, m := range t.Measured {
		for _, r := range m.Repeats {
			if sql.addsBoth(m.Column, r) {
				return m, r, r.Said(m.Column) + ". This query adds up both."
			}
		}
	}
	return Measured{}, Repeat{}, ""
}

func (r Repeat) origin(column, mrn string) sensitivity.Origin {
	return sensitivity.Origin{Kind: sensitivity.Rows, Source: r.Source, Statement: r.Statement, Columns: []string{column, "period", "count", "sum"}, MRNs: []string{mrn}}
}

// RepeatLines are all that is known of the kind, for a card.
func (t Table) RepeatLines() []string {
	var out []string
	for _, m := range t.Measured {
		for _, r := range m.Repeats {
			out = append(out, r.Said(m.Column)+".")
		}
	}
	return out
}

// toldTwice is the table with that line decided. It names values of the column, so it is judged with the result as listed values are.
func (t Table) toldTwice(statement, mrn string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (Table, sensitivity.Origin) {
	m, r, l := t.twiceLine(statement)
	t.twice = new(string)
	if l == "" || from.Kind != sensitivity.Rows || !slices.Contains(from.MRNs, mrn) {
		return t, from
	}
	with := from
	with.Beside = append(slices.Clone(from.Beside), r.origin(m.Column, mrn))
	if judge(with).Class.Known() != judge(from).Class.Known() {
		return t, from
	}
	t.twice = &l
	return t, with
}

// repeatsOf is what was found of a column as it may still be told, or false when a column it is about is gone, changed or marked by now.
func repeatsOf(f fact, about *table, columns []asset.SchemaColumn, may func(asset.SchemaColumn) bool, floor int64) ([]Repeat, bool) {
	stands := func(column string) bool {
		i := slices.IndexFunc(columns, func(c asset.SchemaColumn) bool { return c.Name == column })
		return i >= 0 && columns[i].Type == f.counted.Types[column] && may(columns[i])
	}
	i := slices.IndexFunc(columns, func(c asset.SchemaColumn) bool { return c.Name == f.column })
	if i < 0 || !mayCompare(columns[i]) {
		return nil, false
	}
	var out []Repeat
	for _, r := range f.counted.Repeats {
		values := []Value{r.Value}
		if r.With != nil {
			values = append(values, *r.With)
		}
		told := tellable(about, f.column, slices.Clone(values))
		if floor == minSharedPeople {
			told = commonValues(columns[i], told)
		}
		if len(told) < len(values) || slices.ContainsFunc(values, func(v Value) bool { return v.Rows < floor }) || !stands(r.Period) || slices.ContainsFunc(r.Same, func(a Agreement) bool { return !stands(a.Column) }) || slices.ContainsFunc(r.Differs, func(c string) bool { return !stands(c) }) {
			return nil, false
		}
		// Somebody may have said what a figure is since it was added up
		rated := func(column string) bool {
			return slices.ContainsFunc(columns, func(c asset.SchemaColumn) bool { return c.Name == column && about.rated(c) })
		}
		r.Same = slices.DeleteFunc(slices.Clone(r.Same), func(a Agreement) bool { return rated(a.Column) })
		r.Differs = slices.DeleteFunc(slices.Clone(r.Differs), rated)
		if len(r.Same) == 0 {
			continue
		}
		r.CheckedAt, r.Source, r.Statement = f.at, f.source, f.statement
		out = append(out, r)
	}
	return out, len(out) > 0
}
