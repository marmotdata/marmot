package tablefacts

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// The span of a column that names a period or a day is its lowest and highest value. It is always told as that column's and with the day it was read, and never as what the table covers.

const (
	// maxSpans is how many columns of a table have their span read.
	maxSpans = 4
	// maxAhead is how far ahead of the day it is read a span may end. Past it a column holds plans or a stand-in for no end.
	maxAhead = 366 * 24 * time.Hour
	// farOff is how much of what a statement asks for must lie outside a span for part of it to be worth a line, so that a table that is still filled isn't told short of its newest days.
	farOff = 31 * 24 * time.Hour
	// aDay is also how far off a time zone may put a day.
	aDay = 24 * time.Hour
)

// firstYear is the earliest a span may begin.
const firstYear = 1700

// grain is how exact a period is written.
type grain int

const (
	byDay grain = iota
	byMonth
	byQuarter
	byYear
	// bySplit is a year that ends in the next, such as a school year. Where in the first it starts isn't known, so it is taken to be the middle.
	bySplit
)

// period is a year, a quarter, a month or a day, from its first moment to the first after it.
type period struct {
	from, to time.Time
	grain    grain
}

var periodShape = regexp.MustCompile(`^(\d{4})(?:-?(?:([Qq])([1-4])|(\d\d)(?:-?(\d\d)(?:[T ].*)?)?))?$`)

// periodOf reads a period as a column holds it or a statement writes it: 2020, 202011, 2020-11, 2020-Q4, 2020/2021 or 2020-11-30 with or without a time. Anything else is none.
func periodOf(s string) (period, bool) {
	s = strings.TrimSpace(s)
	if at, err := time.Parse(time.RFC3339Nano, s); err == nil {
		s = at.UTC().Format(time.DateOnly)
	}
	m := periodShape.FindStringSubmatch(s)
	if m == nil {
		return splitOf(s)
	}
	n := func(i int) (v int) {
		for _, d := range m[i] {
			v = v*10 + int(d-'0')
		}
		return v
	}
	year := n(1)
	first := func(y, month, d int) time.Time { return time.Date(y, time.Month(month), d, 0, 0, 0, 0, time.UTC) }
	if year < 1 {
		return period{}, false
	}
	switch {
	case m[2] != "":
		from := first(year, 3*n(3)-2, 1)
		return period{from, from.AddDate(0, 3, 0), byQuarter}, true
	case m[5] != "":
		from := first(year, n(4), n(5))
		if from.Day() != n(5) || int(from.Month()) != n(4) {
			return period{}, false
		}
		return period{from, from.AddDate(0, 0, 1), byDay}, true
	case m[4] != "":
		if n(4) < 1 || n(4) > 12 {
			return splitOf(s)
		}
		from := first(year, n(4), 1)
		return period{from, from.AddDate(0, 1, 0), byMonth}, true
	}
	return period{first(year, 1, 1), first(year+1, 1, 1), byYear}, true
}

var splitShape = regexp.MustCompile(`^(\d{4})[/-](\d{4}|\d{2})$`)

// splitOf reads a year that ends in the next: 2019/2020, 2019-2020, 2019/20 or 2019-20.
func splitOf(s string) (period, bool) {
	m := splitShape.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return period{}, false
	}
	year, _ := strconv.Atoi(m[1])
	if next := strconv.Itoa(year + 1); year < 1 || !strings.HasSuffix(next, m[2]) {
		return period{}, false
	}
	from := time.Date(year, time.July, 1, 0, 0, 0, 0, time.UTC)
	return period{from, from.AddDate(1, 0, 0), bySplit}, true
}

// endsOf reads the two ends of a column as periods of one grain. 2011-12 is a month or a year that ends in the next, which the other end tells and the column's name where that may be either too.
func endsOf(column, first, last string) (from, to period, ok bool) {
	from, ok = periodOf(first)
	to, also := periodOf(last)
	a, split := splitOf(first)
	b, both := splitOf(last)
	if split && both && ok && also && (from.grain == bySplit || to.grain == bySplit || slices.Contains([]string{"year", "yr"}, lastWord(column))) {
		return a, b, true
	}
	return from, to, ok && also && from.grain == to.grain
}

func lastWord(name string) string {
	words := sensitivity.Words(name)
	if len(words) == 0 {
		return ""
	}
	return words[len(words)-1]
}

// writtenAs is written in the way a column writes its periods, of which like is one.
func (g grain) writtenAs(at time.Time, like string) string {
	s := g.written(at)
	switch {
	case g == bySplit && len(like) == len("2019-20"):
		s = s[:4] + like[4:5] + s[7:]
	case g == bySplit && len(like) == len(s):
		s = s[:4] + like[4:5] + s[5:]
	case g != bySplit && !strings.Contains(like, "-"):
		s = strings.ReplaceAll(s, "-", "")
	}
	return s
}

// written is the period a moment falls in, as text.
func (g grain) written(at time.Time) string {
	switch g {
	case bySplit:
		year := at.AddDate(0, -6, 0).Year()
		return fmt.Sprintf("%d/%d", year, year+1)
	case byYear:
		return at.Format("2006")
	case byQuarter:
		return fmt.Sprintf("%d-Q%d", at.Year(), (int(at.Month())+2)/3)
	case byMonth:
		return at.Format("2006-01")
	}
	return at.Format(time.DateOnly)
}

var (
	// dayType is a column of days or moments. An array or a range of them is none.
	dayType = regexp.MustCompile(`(?i)^(?:nullable\()?(?:date|date32|datetime(?:64|2)?|smalldatetime|timestamp(?:tz|_ntz|_ltz|_tz)?)(?:$|[ (),])`)
	// wholeType is a column of whole numbers or short text, which may write a period.
	wholeType = regexp.MustCompile(`(?i)^(?:nullable\(|lowcardinality\()*(?:(?:u?(?:tiny|small|medium|big)?int(?:eger)?(?:2|4|8|16|32|64)?)(?: unsigned)?|number|numeric\(\d+(?:, ?0)?\)|decimal\(\d+(?:, ?0)?\)|text|string|(?:character varying|varchar|character|char|bpchar|nvarchar|nchar)(?:\(\d+\))?)\)*(?:\(\d+\))?(?: unsigned)?$`)

	// periodWords end the name of a column that writes a period as a number or text.
	periodWords = strings.Fields(`year yr month quarter period date yearmonth yyyymm yyyymmdd`)
	// ofYear may stand before the short "yr", which otherwise ends many an amount for a year.
	ofYear = strings.Fields(`report reporting fiscal fin financial fy calendar cal data tax survey school academic crop filing budget water policy accounting base`)
	// amounts are words of a figure for a year, such as cost_per_year.
	amounts = strings.Fields(`per a cost costs amount price fee fees revenue income budgeted kwh mwh gwh btu mmbtu kg ton tons tonne tonnes usd eur gbp dollars hours days units unit qty quantity count total sum avg average mean rate pct percent share ratio num number n saving savings usage volume output capacity in to age since`)
	// bookkeeping are words of a column that says when a row was written or changed and nothing of what it is about.
	bookkeeping = strings.Fields(`created create inserted insert updated update modified modify changed loaded load ingested ingest imported synced sync extracted refreshed processed etl deleted expires expiry expiration dbt fivetran airbyte dwh audit`)
	// ofThing are words of a day or a year in the life of the thing a row is about, such as when it is due, was built or starts to apply, which isn't the period of the row.
	ofThing = strings.Fields(`due deadline planned plan scheduled schedule expected estimated target proposed promised anticipated renewal maturity effective valid applies applicable retirement decommissioning decommissioned commissioning commissioned construction constructed built build manufacture manufactured founded founding established establishment incorporation incorporated inception opening launch hire hired signed signature model vintage birth warranty`)
	// ends are those that say the same unless they are of a period, as in week_start, or a moment, as in started_at.
	ends      = strings.Fields(`start starts begin begins beginning commencement end ends ending finish completion from since until`)
	ofPeriods = strings.Fields(`period week month quarter fiscal reporting report interval window bucket`)
	moments   = strings.Fields(`at time timestamp datetime ts`)
	// noStart are days that stand for none.
	noStart = []string{"1900-01-01", "1970-01-01", "1753-01-01"}
)

// written is the rank of a column that says when a row was written.
const written = 2

// periodRank is how likely a column says what period a row is about, the lowest the most, and whether it names one at all.
func periodRank(c asset.SchemaColumn) (rank int, ok bool) {
	words := sensitivity.Words(c.Name)
	if len(words) == 0 {
		return 0, false
	}
	has := func(list []string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(list, w) })
	}
	last, before := words[len(words)-1], words[:len(words)-1]
	if has(ofThing) || has(ends) && !has(ofPeriods) && !slices.Contains(moments, last) {
		return 0, false
	}
	if dayType.MatchString(c.Type) {
		if has(bookkeeping) {
			return written, true
		}
		return 1, true
	}
	if !wholeType.MatchString(c.Type) || !slices.Contains(periodWords, last) || slices.ContainsFunc(before, func(w string) bool { return slices.Contains(amounts, w) }) {
		return 0, false
	}
	if last == "yr" && slices.ContainsFunc(before, func(w string) bool { return !slices.Contains(ofYear, w) }) {
		return 0, false
	}
	if has(bookkeeping) {
		return written, true
	}
	return 0, true
}

// periodColumns are the columns of a table whose span is read, the likeliest to say what a row is about first.
func periodColumns(columns []asset.SchemaColumn) []asset.SchemaColumn {
	ranks := map[string]int{}
	var out []asset.SchemaColumn
	for _, c := range columns {
		if rank, ok := periodRank(c); ok {
			ranks[c.Name] = rank
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b asset.SchemaColumn) int { return ranks[a.Name] - ranks[b.Name] })
	return out[:min(len(out), maxSpans)]
}

// periodCell is a cell of a period column as a statement writes it, a moment as its day in UTC.
func periodCell(cell any) string {
	switch v := cell.(type) {
	case nil, bool:
		return ""
	case time.Time:
		return v.UTC().Format(time.DateOnly)
	case string:
		if p, ok := periodOf(v); ok && p.grain == byDay && len(v) > len("20060102") {
			return byDay.written(p.from)
		}
		// Some sources write a whole number of a decimal type with its fraction
		if r, ok := new(big.Rat).SetString(v); ok && r.IsInt() && strings.Contains(v, ".") {
			return r.Num().String()
		}
		return strings.TrimSpace(v)
	}
	if n, ok := number(cell); ok {
		return fmt.Sprint(n)
	}
	if s, ok := cell.(fmt.Stringer); ok {
		return periodCell(s.String())
	}
	return ""
}

// spanOf is the span between two cells as they are told, or false when either is no period, the two are written differently or they lie where no real one does.
func spanOf(column string, lowest, highest any, now time.Time) (first, last string, ok bool) {
	first, last = periodCell(lowest), periodCell(highest)
	from, to, ok := endsOf(column, first, last)
	switch {
	case !ok || len(first) != len(last) || to.from.Before(from.from):
		return "", "", false
	case from.from.Year() < firstYear || from.grain == byDay && slices.Contains(noStart, byDay.written(from.from)):
		return "", "", false
	case to.from.After(now.Add(maxAhead)):
		return "", "", false
	case from.grain == byDay && to.from.After(now.Add(2*aDay)):
		// What has a day still to come is due or planned then and didn't happen
		return "", "", false
	case from.grain == byDay && first == last:
		// Rows of one day say when the table was filled
		return "", "", false
	}
	return first, last, true
}

// span is what a column runs from and to, in words, or "" where that wasn't read.
func (m Measured) span() string {
	switch {
	case m.First == "" || m.Last == "":
		return ""
	case m.First == m.Last:
		return "holds only " + m.First
	}
	return "runs from " + m.First + " to " + m.Last
}

// Span is what one column of a table that names a period runs from and to.
type Span struct {
	Column string `json:"column"`
	First  string `json:"first"`
	Last   string `json:"last"`
	// CheckedAt is when that was read, since the table may have got rows since.
	CheckedAt time.Time `json:"checked_at"`
} // @name ColumnSpan

// Said is the span in a few words.
func (s Span) Said() string {
	return name(s.Column) + " " + strings.TrimPrefix(Measured{First: s.First, Last: s.Last}.span(), "holds only ")
}

// Spans gives, for those of some assets that have any, the span of the column likeliest to say what period a row is about. One that says when rows were written is none. However many there are, it asks the database a few times at most, and once where none has any.
func (r *Reader) Spans(ctx context.Context, assetIDs []string) (map[string]Span, error) {
	if r == nil || r.countsOff || len(assetIDs) == 0 {
		return nil, nil
	}
	facts, err := r.store.spans(ctx, assetIDs)
	if err != nil || len(facts) == 0 {
		return nil, err
	}
	ids := slices.Sorted(maps.Keys(facts))
	assets, err := r.assets.GetByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("reading the tables that have a span: %w", err)
	}
	off, err := r.store.refusedOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	about, err := r.describeAll(ctx, assets)
	if err != nil {
		return nil, err
	}
	out := map[string]Span{}
	for _, a := range assets {
		if a.MRN == nil {
			continue
		}
		// What no longer holds is deleted when the table is read by itself
		told, _ := r.tell(ctx, a, about[a.ID], facts[a.ID], off[a.ID])
		for _, c := range periodColumns(asset.Columns(a.Schema)) {
			i := slices.IndexFunc(told, func(m Measured) bool { return m.Column == c.Name && m.Last != "" })
			if rank, _ := periodRank(c); i >= 0 && rank < written {
				out[a.ID] = Span{Column: c.Name, First: told[i].First, Last: told[i].Last, CheckedAt: told[i].CheckedAt}
				break
			}
		}
	}
	return out, nil
}

// sought is what a statement asks for of a period column: from the lowest to the highest it names, where it names them.
type sought struct {
	from, to time.Time
	// unread is set when the statement narrows the column in a way that isn't made out.
	unread bool
}

const (
	// ofPeriod are the functions that make a period of a day or a moment. In any other a number is no period.
	ofPeriod   = `(?:extract|year|date|cast|try_cast|safe_cast|date_trunc|datetrunc|timestamp_trunc|datetime_trunc|date_part|datepart|toyear|todate|toyyyymm|tostartofyear|tostartofmonth|strftime|substr|substring|left|to_char|format_date|format_datetime|date_format|trunc|timestamp|datetime|to_date)`
	periodText = `(?:(?:date|timestamptz|timestamp|datetime|to_date)\s*\(?\s*)?(?:'([^']*)'|"([^"]*)"|\b(\d{4}|\d{6}|\d{8})\b)`
)

var (
	inList      = regexp.MustCompile(`'([^']*)'|"([^"]*)"|\b(\d{4}|\d{6}|\d{8})\b`)
	reckoned    = regexp.MustCompile(`^(?:\s*::\s*\w+)?(?:\s*,\s*'[^']*'\s*)?\s*\)?\s*(?:[-+*/|]|(?i:interval)\b)`)
	andThen     = regexp.MustCompile(`(?i)^(?:\s*::\s*\w+)?\s*\)?\s+and\s+` + periodText)
	periodAfter = regexp.MustCompile(`(?i)^(?:(<=|>=|<>|=|<|>)\s*|(between|like)\s+)` + periodText)
	listAfter   = regexp.MustCompile(`(?i)^in\s*\(([^()]*)\)`)
	comparedTo  = regexp.MustCompile(`(?i)^(?:not\s+)?(?:<|>|=|!=|between\b|in\b|like\b)`)
	periodThen  = regexp.MustCompile(`(?i)` + periodText + `(?:\s*::\s*\w+)?\s*\)?\s*(<=|>=|=|<|>)\s*$`)
	wrapped     = regexp.MustCompile(`(?i)\b` + ofPeriod + `\s*\([^()]*$`)
	wrapEnds    = regexp.MustCompile(`^[^()<>=]{0,40}\)`)
	beforeName  = regexp.MustCompile("(" + sqlName + ")[\"`\\]]?\\s*\\.\\s*[\"`\\[]?$")
	castTo      = regexp.MustCompile(`^["` + "`" + `\]]?(?:\s*::\s*\w+)?\s*`)
)

// asks reads what a statement asks for of a column. of reports whether what stands before the column's dot is the table.
func (s statement) asks(column string, of func(called string) bool) (a sought, named bool) {
	take := func(from, to time.Time) {
		if !from.IsZero() && (a.from.IsZero() || from.Before(a.from)) {
			a.from = from
		}
		if !to.IsZero() && to.After(a.to) {
			a.to = to
		}
	}
	bound := func(op, text string, flipped bool) bool {
		p, ok := periodOf(strings.TrimRight(text, "%-"))
		if !ok {
			return false
		}
		if flipped {
			op = strings.NewReplacer("<", ">", ">", "<").Replace(op)
		}
		switch op {
		case "<":
			take(time.Time{}, p.from)
		case "<=":
			take(time.Time{}, p.to)
		case ">":
			take(p.to, time.Time{})
		case ">=":
			take(p.from, time.Time{})
		default:
			take(p.from, p.to)
		}
		return true
	}
	either := func(text string, m []int, i int) string {
		for ; i+1 < len(m); i += 2 {
			if m[i] >= 0 {
				return text[m[i]:m[i+1]]
			}
		}
		return ""
	}
	name := strings.ToLower(column)
	for i := 0; ; {
		j := strings.Index(s.code[i:], name)
		if j < 0 {
			return a, named
		}
		start, end := i+j, i+j+len(name)
		i = end
		if !Names(s.code[max(0, start-4):min(len(s.code), end+4)], name) {
			continue
		}
		before, after := s.text[:start], s.text[end:]
		if m := beforeName.FindStringSubmatch(before[max(0, len(before)-200):]); m != nil && !of(partsOf(m[1])[0]) {
			continue
		}
		named = true
		after = after[len(castTo.FindString(after)):]
		if m := wrapped.FindStringIndex(before[max(0, len(before)-60):]); m != nil {
			if e := wrapEnds.FindString(after); e != "" {
				after = after[len(e):]
				after = after[len(castTo.FindString(after)):]
				before = before[:max(0, len(before)-60)+m[0]]
			}
		}
		before = strings.TrimRight(before, "\"`[")
		if m := periodThen.FindStringSubmatchIndex(before[max(0, len(before)-80):]); m != nil {
			near := before[max(0, len(before)-80):]
			// The first of BETWEEN ends in AND, and what a chain of comparisons means is no matter
			if !bound(near[m[len(m)-2]:m[len(m)-1]], either(near, m[:len(m)-2], 2), true) {
				a.unread = true
			}
			continue
		}
		if m := listAfter.FindStringSubmatch(after); m != nil {
			found := false
			for _, v := range inList.FindAllStringSubmatch(m[1], -1) {
				found = bound("=", v[1]+v[2]+v[3], false) || found
			}
			a.unread = a.unread || !found
			continue
		}
		m := periodAfter.FindStringSubmatchIndex(after)
		switch {
		case m == nil:
			a.unread = a.unread || comparedTo.MatchString(after)
		case m[2] >= 0 && after[m[2]:m[3]] == "<>":
		case reckoned.MatchString(after[m[1]:]):
			a.unread = true
		case m[4] >= 0 && strings.HasPrefix(after[m[4]:m[5]], "b"):
			then := andThen.FindStringSubmatchIndex(after[m[1]:])
			if then == nil || reckoned.MatchString(after[m[1]+then[1]:]) || !bound(">=", either(after, m, 6), false) || !bound("<=", either(after[m[1]:], then, 2), false) {
				a.unread = true
			}
		default:
			op := "="
			if m[2] >= 0 {
				op = after[m[2]:m[3]]
			}
			if !bound(op, either(after, m, 6), false) {
				a.unread = true
			}
		}
	}
}

// Nothing reports whether a result has no figure in it: no rows, or only cells that are empty or 0.
func Nothing(rows [][]any) bool {
	for _, row := range rows {
		for _, cell := range row {
			if cell == nil {
				continue
			}
			text := strings.TrimSpace(fmt.Sprint(cell))
			if r, ok := new(big.Rat).SetString(text); text != "" && (!ok || r.Sign() != 0) {
				return false
			}
		}
	}
	return true
}

// WithResult is the table beside a result of a query of it. nothing is whether there was no figure in that, see Nothing.
func (t Table) WithResult(nothing bool) Table {
	t.nothing = nothing
	return t
}

// outside is what is worth saying of the span of a column beside a result of a statement that asks for a period past it, or "". As the table may have got rows since, a period wholly past it is told only where the result has nothing.
func (t Table) outside(sql statement, m Measured) string {
	first, last, ok := endsOf(m.Column, m.First, m.Last)
	if !ok || m.CheckedAt.IsZero() {
		return ""
	}
	here := sql.namesOf(func(path string) bool { return t.MRN == "" || t.itself(path) })
	a, named := sql.asks(m.Column, func(called string) bool { return len(here) == 0 || here[called] })
	if !named {
		return ""
	}
	slack := time.Duration(0)
	if last.grain == byDay {
		slack = aDay
	}
	read := name(m.Column) + " " + strings.Replace(strings.Replace(m.span(), "runs", "ran", 1), "holds", "held", 1) + " when Marmot read it on " + m.CheckedAt.UTC().Format("2 January 2006")
	past := func(side, end, reach string) string {
		return fmt.Sprintf("No rows %s %s: %s. Offer to search for tables that %s.", side, end, read, reach)
	}
	after := func(at time.Time) string { return past("after", m.Last, "reach "+last.grain.writtenAs(at, m.Last)) }
	before := func(at time.Time) string {
		return past("before", m.First, "go back to "+first.grain.writtenAs(at, m.First))
	}
	switch {
	case !a.from.IsZero() && !a.from.Before(last.to.Add(slack)):
		if !t.nothing {
			return ""
		}
		return after(a.from)
	case !a.to.IsZero() && !a.to.After(first.from.Add(-slack)):
		if !t.nothing {
			return ""
		}
		return before(a.to.Add(-1))
	}
	// What was still to come when it was read is no gap
	to := a.to
	if to.After(m.CheckedAt) {
		to = m.CheckedAt
	}
	switch {
	case !a.to.IsZero() && to.Sub(last.to) > farOff:
		return after(to.Add(-1))
	case !a.from.IsZero() && first.from.Sub(a.from) > farOff && a.from.Year() > 1900 && !slices.Contains(noStart, byDay.written(a.from)):
		return before(a.from)
	case a.unread && a.from.IsZero() && a.to.IsZero() && t.nothing:
		return read + "."
	}
	return ""
}

// outsideLine is the one line that a table gets beside a result for a period it has no rows of, and the column it is about.
func (t Table) outsideLine(statement string) (Measured, string) {
	if !slices.ContainsFunc(t.Measured, func(m Measured) bool { return m.First != "" }) {
		return Measured{}, ""
	}
	sql := readStatement(statement)
	for _, m := range t.Measured {
		if l := t.outside(sql, m); l != "" {
			return m, l
		}
	}
	return Measured{}, ""
}

// toldOutside is the table with that line decided. The two ends are values of the column, so they are judged with the result as listed values are.
func (t Table) toldOutside(statement, mrn string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (Table, sensitivity.Origin) {
	m, l := t.outsideLine(statement)
	t.beside = new(string)
	if l == "" || from.Kind != sensitivity.Rows || !slices.Contains(from.MRNs, mrn) {
		return t, from
	}
	with := from
	with.Beside = append(slices.Clone(from.Beside), m.origin(mrn))
	if judge(with).Class.Known() != judge(from).Class.Known() {
		return t, from
	}
	t.beside = &l
	return t, with
}
