package assistant

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/rs/zerolog/log"
	"golang.org/x/text/unicode/norm"
)

// Every figure an answer gives comes from a query, but the query can ask the wrong thing: gpt-oss took in 1 September for August, left out 'called-off' where the column holds called_off, lost every row with no value to refunded = false and averaged all repairs when asked about engine ones. Each is something the statement, the catalogue and the results already read can tell, without judging what was meant. What the model is told of it goes beside the result, and most of it again with its answer when it answers from that query as it stands (besideOnly). After that the answer is shown, and its card says what the query covers (querybasis.go).

// doubt is something a query probably does that was not meant. key tells it from the turn's others, so each is raised with an answer once.
type doubt struct{ key, note string }

// kind is what sort of doubt it is, without what it is about.
func (d doubt) kind() string {
	kind, _, _ := strings.Cut(d.key, " ")
	return kind
}

// besideOnly reports whether a doubt is told beside the rows alone. A word of the question that no condition names, such as worn, sent 47 answers back on three models and put none of them right. That a table ends early is known beside the rows, and an answer that says so is right.
func (d doubt) besideOnly() bool { return d.kind() == "kind" || d.kind() == "stale" }

// maxAsksAgain bounds how many answers a turn sends back for the query behind them: once to look at what a column holds, and once to use it.
const maxAsksAgain = 2

// reading is what was read of a card's statement when it ran.
type reading struct {
	turn      *turnRows
	source    string
	statement string
	selects   []*sqlSelect
	// tables is what the catalogue holds of each table the statement names, by its name in lower case
	tables map[string]*noteAsset
	// fixed are the doubts later results do not change
	fixed []doubt
	// empty is set when the result has no rows, or only zeros and blanks
	empty bool
	// from is where the result came from, and drew is the readings of other results that its doubts repeat something of
	from sensitivity.Origin
	drew []*reading
}

// heldValues is what results have shown a column to hold.
type heldValues struct {
	seen []string
	// whole is set once a result listed every value in the column
	whole bool
	// looked is set once a query listed the column's values, all of them or as many as a result has room for
	looked bool
	// blank is set once a row had no value, and blanks is how many had none, when a result counted them. An empty text is a value, so it sets neither
	blank  bool
	blanks string
	// unsure is set once a cell was empty and the result did not say whether it was an empty text
	unsure bool
	// from is the readings of the results that showed it. A look at the column is not among them, as the turn keeps where those came from
	from []*reading
}

// maxSeenValues bounds the values kept of a column, and one with as many is not taken to have been seen whole.
const maxSeenValues = 500

func (h *heldValues) add(v string) {
	if v != "" && len(h.seen) < maxSeenValues && !slices.Contains(h.seen, v) {
		h.seen = append(h.seen, v)
	}
}

// readQuery reads the statement of a query that ran and what its result shows of the columns it lists, and gives what the model is to check, to go beside the result.
func (t *turnRows) readQuery(ctx context.Context, tr *transport, card *QueryCard, statement string, q *queryResult) string {
	selects, ok := readSQL(statement)
	if !ok {
		return ""
	}
	r := &reading{turn: t, source: card.Source, statement: statement, selects: selects, tables: map[string]*noteAsset{}, empty: emptyResult(card), from: t.from}
	for _, s := range selects {
		for _, table := range s.tables {
			key := strings.ToLower(table.name)
			if _, ok := r.tables[key]; !ok {
				r.tables[key] = t.tableAsset(ctx, tr, card.Source, table)
			}
		}
	}
	columns, rows := q.columns, q.rows
	r.learn(q, r)
	for _, s := range selects {
		r.fixed = append(r.fixed, r.periods(s, t.asked)...)
	}
	r.fixed = append(r.fixed, r.unfiltered(ctx, tr, t.asked, rows)...)
	r.fixed = append(r.fixed, r.unread(ctx, tr, t.asked)...)
	r.fixed = append(r.fixed, r.ungrouped(t.asked, rows)...)
	r.fixed = append(r.fixed, r.unnamed(ctx, tr, t.asked, columns, rows)...)
	r.fixed = append(r.fixed, r.stale(t.asked, t.now, columns, rows, q.whole)...)
	r.fixed = append(r.fixed, r.repeated()...)
	card.reading = r
	found := card.doubts()
	if r.lookUp(found) {
		found = card.doubts()
	}
	drew := slices.Clone(r.drew)
	// What a look at a column's values shows is wrong with an earlier query is said beside that look, but not that the earlier rows ended early, which the look shows itself
	for _, c := range t.cards {
		if c.reading != nil && r.looksAt(c.reading) {
			for _, d := range c.doubts() {
				if d.kind() != "stale" && !slices.Contains(found, d) {
					found = append(found, doubt{d.key, "Your earlier query: " + d.note})
					drew = append(append(drew, c.reading), c.reading.drew...)
				}
			}
		}
	}
	t.drew = nil
	for i, o := range drew {
		if o != r && !slices.Contains(drew[:i], o) {
			t.drew = append(t.drew, o.from)
		}
	}
	if len(found) == 0 {
		return ""
	}
	notes := make([]string, 0, len(found))
	for _, d := range found {
		// What it is about is the person's own content, so the log has only its kind
		log.Debug().Str("doubt", d.kind()).Msg("Remarked on a query's result")
		notes = append(notes, "- "+d.note)
	}
	return "\n\n## Check the query before you answer\n" + strings.Join(notes, "\n")
}

// maxLooks bounds how many columns a turn lists the values of by itself, each at the cost of a query on the person's source.
const maxLooks = 3

// quotedOrNamed matches a statement whose names may not mean what they say once they stand alone: a quoted one, which another query would have to quote the same way, and one that a WITH gives.
var quotedOrNamed = regexp.MustCompile("(?i)[\"`\\[]|\\bwith\\b")

// lookUp lists what a column holds when a doubt is that nothing has shown it, and reports whether it learned anything. A model told to look for itself often answered 0 instead. The catalogue must know the column as text, since a day or a number is written many ways.
func (r *reading) lookUp(found []doubt) bool {
	if r.turn.look == nil || quotedOrNamed.MatchString(r.statement) {
		return false
	}
	learned := false
	for _, s := range r.selects {
		for _, t := range s.tests() {
			if !slices.ContainsFunc(found, func(d doubt) bool { return d.key == "look "+strings.ToLower(t.column.name) }) {
				continue
			}
			table, info, ok := r.column(s, t.column)
			if !ok || info.Type == "" || r.held(table, t.column.name).looked || r.turn.looks >= maxLooks {
				continue
			}
			statement := valuesOf(table, r.written(t.column.name))
			selects, ok := readSQL(statement)
			if !ok {
				continue
			}
			r.turn.looks++
			if q := r.turn.look(r.source, statement, t.column.name); q != nil {
				(&reading{turn: r.turn, source: r.source, statement: statement, selects: selects, tables: r.tables}).learn(q, nil)
				learned = true
			}
		}
	}
	return learned
}

// looksAt reports whether this statement lists a column of a table that another filters on.
func (r *reading) looksAt(other *reading) bool {
	for _, s := range r.selects {
		if len(s.tables) != 1 || s.where != nil {
			continue
		}
		for _, o := range other.selects {
			for _, test := range o.tests() {
				table, _, ok := other.column(o, test.column)
				if ok && strings.EqualFold(table.short(), s.tables[0].short()) && slices.ContainsFunc(s.columns, func(it selectItem) bool {
					return it.column != nil && strings.EqualFold(it.column.name, test.column.name)
				}) {
					return true
				}
			}
		}
	}
	return false
}

// tableAsset is what the catalogue holds of a table a statement names, or nil when it cannot tell which it is.
func (t *turnRows) tableAsset(ctx context.Context, tr *transport, source string, table tableRef) *noteAsset {
	if t.tables == nil {
		t.tables = newNoteTables()
	}
	id := t.tables.assetByName(ctx, tr, source, table.name)
	if id == "" {
		return nil
	}
	a, ok := t.tables.assets[id]
	if !ok {
		a = readNoteAsset(ctx, tr, id)
		t.tables.assets[id] = a
	}
	return a
}

// columnFirst are the providers whose databases filter on a table's column even when the select list gives its name to something else.
var columnFirst = regexp.MustCompile(`(?i)postgres|redshift|mysql|mariadb|sql ?server|mssql|azure ?sql|oracle|bigquery|trino|presto|athena`)

// ambiguous reports whether a condition may be on something the select list gives the column's name to rather than on the column: ClickHouse filters on that, and other databases on the column, so nothing is said of it unless every table is in one of those.
func (r *reading) ambiguous(s *sqlSelect, c columnRef) bool {
	return s.renames(c) && (len(s.tables) == 0 || slices.ContainsFunc(s.tables, func(t tableRef) bool {
		a := r.asset(t)
		return a == nil || !columnFirst.MatchString(strings.Join(a.Providers, " "))
	}))
}

// column finds the table a column of a select belongs to and what the catalogue says of it. ok is false when it cannot tell which table, as the column's name alone may be in two, or whether it is the column at all.
func (r *reading) column(s *sqlSelect, c columnRef) (tableRef, asset.SchemaColumn, bool) {
	if r.ambiguous(s, c) {
		return tableRef{}, asset.SchemaColumn{}, false
	}
	var found []tableRef
	var info asset.SchemaColumn
	for _, t := range s.tables {
		if c.table != "" {
			if strings.EqualFold(c.table, t.alias) || strings.EqualFold(c.table, t.short()) {
				got, _ := r.tables[strings.ToLower(t.name)].column(c.name)
				return t, got, true
			}
			continue
		}
		if got, ok := r.tables[strings.ToLower(t.name)].column(c.name); ok {
			found, info = append(found, t), got
		}
	}
	if len(found) == 1 {
		return found[0], info, true
	}
	if len(found) == 0 && c.table == "" && len(s.tables) == 1 && !s.nested && r.tables[strings.ToLower(s.tables[0].name)] == nil {
		return s.tables[0], asset.SchemaColumn{Name: c.name}, true
	}
	return tableRef{}, asset.SchemaColumn{}, false
}

// column is what the catalogue says of one of the table's columns.
func (a *noteAsset) column(name string) (asset.SchemaColumn, bool) {
	for _, c := range a.allColumns() {
		if strings.EqualFold(c.Name, name) {
			return c, true
		}
	}
	return asset.SchemaColumn{}, false
}

// isText reports whether a column holds text a condition can be on. One that holds many values, or is within one that does, cannot be compared or grouped by.
func isText(c asset.SchemaColumn) bool {
	return textType.MatchString(c.Type) && !manyType.MatchString(c.Type) && !strings.Contains(c.Name, "[].")
}

func (a *noteAsset) allColumns() []asset.SchemaColumn {
	if a == nil {
		return nil
	}
	// A document that could not be read into columns is no type
	out := slices.DeleteFunc(asset.Columns(a.Schema), func(c asset.SchemaColumn) bool { return strings.HasPrefix(strings.TrimSpace(c.Type), "{") })
	slices.SortStableFunc(out, func(a, b asset.SchemaColumn) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// held is what the turn's results have shown a table's column to hold, kept as it learns more.
func (r *reading) held(table tableRef, column string) *heldValues {
	name := table.short()
	// Two schemas may each have a table by that name
	if a := r.asset(table); a != nil {
		name = fmt.Sprintf("%p", a)
	}
	switch {
	case strings.Count(table.name, ".") > 1:
		// and so may two databases, which the catalogue's answer does not tell apart
		name = table.name
	case givenByWith(r.statement, table.name):
		// A WITH of that name is not the table
		name = r.statement
	}
	written := r.written(column)
	if written == column {
		written = strings.ToLower(column)
	}
	key := strings.ToLower(r.source+"\x00"+name) + "\x00" + written
	if r.turn.values == nil {
		r.turn.values = map[string]*heldValues{}
	}
	h, ok := r.turn.values[key]
	if !ok {
		h = &heldValues{}
		r.turn.values[key] = h
	}
	return h
}

// givenByWith reports whether a statement's WITH gives a name to a select of its own.
func givenByWith(statement, name string) bool {
	tokens, _ := sqlTokens(statement)
	for i, t := range tokens {
		if !t.named() || !strings.EqualFold(t.text, name) {
			continue
		}
		rest := tokens[i+1:]
		if len(rest) > 0 && rest[0].is("(") {
			rest = rest[min(closing(rest, 0)+1, len(rest)):]
		}
		if len(rest) == 0 || !rest[0].is("as") {
			continue
		}
		for rest = rest[1:]; len(rest) > 0 && rest[0].is("not", "materialized"); rest = rest[1:] {
		}
		if len(rest) > 0 && rest[0].is("(") {
			return true
		}
	}
	return false
}

// written is a column's name as another statement has to write it: in its quotes when this one quotes it with capitals and small letters, since some databases then keep it apart from the same name without quotes.
func (r *reading) written(column string) string {
	quoted := `"` + column + `"`
	if strings.Contains(r.statement, quoted) && column != strings.ToLower(column) && column != strings.ToUpper(column) {
		return quoted
	}
	return column
}

// withoutMarks is a text in lower case without its accents.
func withoutMarks(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(s))
}

// sawValue reports whether a result this turn showed a column to hold a value.
func (t *turnRows) sawValue(v string) bool {
	for _, h := range t.values {
		if slices.ContainsFunc(h.seen, func(x string) bool { return strings.EqualFold(x, v) }) {
			return true
		}
	}
	return false
}

// learn notes what the result shows of the columns it lists: every value of a column when the statement reads one table with no filter or limit and the result is whole. A filter on a value that found rows shows that the column holds it. from is the reading of the result, or nil for a look.
func (r *reading) learn(q *queryResult, from *reading) {
	s := r.selects[0]
	held := func(table tableRef, column string) *heldValues {
		h := r.held(table, column)
		if from != nil && !slices.Contains(h.from, from) {
			h.from = append(h.from, from)
		}
		return h
	}
	if len(r.selects) == 1 && !r.empty {
		for _, t := range s.where.always() {
			if t.op == "=" && t.through == "" && t.values[0].kind == tokString {
				if table, _, ok := r.column(s, t.column); ok {
					held(table, t.column.name).add(t.values[0].text)
				}
			}
		}
	}
	listed := s.columns
	if s.star {
		if len(s.columns) != 1 || len(s.tables) != 1 {
			return
		}
		listed = nil
		for _, name := range q.columns {
			listed = append(listed, selectItem{column: &columnRef{name: name}})
		}
	}
	if len(listed) != len(q.columns) {
		return
	}
	looked := len(r.selects) == 1 && len(s.tables) == 1 && s.where == nil && (s.grouped || s.distinct)
	whole := q.whole && len(r.selects) == 1 && len(s.tables) == 1 && s.where == nil && !s.limited && !s.having && !s.nested && !s.partial
	count := slices.IndexFunc(listed, func(it selectItem) bool { return it.countsAll })
	for i, it := range listed {
		if it.column == nil {
			continue
		}
		table, _, ok := r.column(s, *it.column)
		if !ok {
			continue
		}
		h := held(table, it.column.name)
		null, text := q.empty(q.columns[i])
		for _, row := range q.rows {
			if i >= len(row) {
				continue
			}
			h.add(row[i])
			if row[i] != "" {
				continue
			}
			h.blank = h.blank || null
			h.unsure = h.unsure || !null && !text
			if null && !text && whole && count >= 0 && len(s.groups) == 1 && count < len(row) {
				h.blanks = row[count]
			}
		}
		h.whole, h.looked = h.whole || whole && len(h.seen) < maxSeenValues, h.looked || looked
	}
}

// doubts is what a query probably does that was not meant, as far as the turn has read by now.
func (c *QueryCard) doubts() []doubt {
	r := c.reading
	if r == nil {
		return nil
	}
	out := slices.Clone(r.fixed)
	r.drew = nil
	for _, s := range r.selects {
		has := func(key string) bool {
			return slices.ContainsFunc(out, func(o doubt) bool { return o.key == key })
		}
		add := func(d doubt, c columnRef) {
			out = append(out, d)
			if table, _, ok := r.column(s, c); ok {
				r.drew = append(r.drew, r.held(table, c.name).from...)
			}
		}
		for _, t := range s.tests() {
			if d, ok := r.unheld(s, t); ok && !has(d.key) {
				add(d, t.column)
			}
		}
		for _, c := range s.conditions() {
			for _, t := range c.kept() {
				if d, ok := r.unmatched(s, t); ok && !has(d.key) {
					add(d, t.column)
				}
			}
			for _, t := range c.always() {
				// A look at the values shows whether any are missing too
				if d, ok := r.blanksLost(s, t); ok && !has(d.key) && !has("look "+strings.ToLower(t.column.name)) {
					add(d, t.column)
				}
			}
		}
	}
	return out
}

// monthNamed matches the name of each month in a question, long or short.
var monthNamed = func() [12]*regexp.Regexp {
	var out [12]*regexp.Regexp
	for m := range out {
		name := time.Month(m + 1).String()
		out[m] = regexp.MustCompile(`(?i)\b` + name[:3] + `(?:t|` + name[3:] + `)?\b`)
	}
	return out
}()

// dayOf is the day a value names at its first moment, and whether it is written as a day alone.
func dayOf(v sqlValue) (day time.Time, bare, ok bool) {
	if v.kind != tokString {
		return time.Time{}, false, false
	}
	if d, err := time.Parse(time.DateOnly, v.text); err == nil {
		return d, true, true
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", time.RFC3339} {
		if d, err := time.Parse(layout, v.text); err == nil {
			return d, false, d.Equal(d.Truncate(24 * time.Hour))
		}
	}
	return time.Time{}, false, false
}

var (
	momentType = regexp.MustCompile(`(?i)timestamp|datetime`)
	textType   = regexp.MustCompile(`(?i)char|text|string|clob`)
	// manyType is a type that holds several values, in the words of any database.
	manyType = regexp.MustCompile(`(?i)\barray\b|\[\d*\]|^(?:map|struct|row|tuple|record|list|set|nested|object)\b`)
)

// stopsShort is a question that names a day, a date or a number of days, or whose period ends before its month does.
var stopsShort = regexp.MustCompile(`(?i)\b(?:[12]?\d|3[01])(?:st|nd|rd|th)?\b|\b(?:so far|to date|until|till|before|up to|yesterday|today)\b`)

const dayWords = "2 January 2006"

// periods are the doubts about where a select's periods end: a month that takes in the first day of the next or leaves out its own last, and a last day that a column with a time of day is cut off at the start of.
func (r *reading) periods(s *sqlSelect, asked string) []doubt {
	var out []doubt
	tests := s.where.always()
	for _, t := range tests {
		_, info, _ := r.column(s, t.column)
		if isText(info) || r.ambiguous(s, t.column) {
			continue
		}
		moment := momentType.MatchString(info.Type) && t.through == ""
		column := t.column.String()
		if t.op == "=" && moment {
			if d, bare, ok := dayOf(t.values[0]); ok && bare {
				out = append(out, doubt{"day " + column, fmt.Sprintf("%s holds a time of day, so %s = '%s' finds only what happened at midnight. Use %s >= '%s' AND %s < '%s'.", column, column, d.Format(time.DateOnly), column, d.Format(time.DateOnly), column, d.AddDate(0, 0, 1).Format(time.DateOnly))})
			}
			continue
		}
		var to sqlValue
		switch t.op {
		case "<=", "<":
			to = t.values[0]
		case "between":
			to = t.values[1]
		default:
			continue
		}
		end, bare, ok := dayOf(to)
		if !ok {
			continue
		}
		start, started := time.Time{}, false
		if t.op == "between" {
			start, _, started = dayOf(t.values[0])
		}
		for _, o := range tests {
			if o.op == ">=" && strings.EqualFold(o.column.name, t.column.name) && strings.EqualFold(o.column.table, t.column.table) {
				start, _, started = dayOf(o.values[0])
			}
		}
		if !started || !end.After(start) {
			continue
		}
		again := func(before time.Time) string {
			return fmt.Sprintf("Run it again with %s >= '%s' AND %s < '%s'.", column, start.Format(time.DateOnly), column, before.Format(time.DateOnly))
		}
		switch {
		case t.op == "<":
			// Up to the last day of a month and without it, unless the question names a day or stops short itself
			if next := end.AddDate(0, 0, 1); start.Day() == 1 && next.Day() == 1 && !stopsShort.MatchString(asked) {
				out = append(out, doubt{"period " + column, fmt.Sprintf("The period stops before %s and leaves out that day, the last of %s. %s", end.Format(dayWords), end.Format("January 2006"), again(next))})
			}
		case start.Day() == 1 && end.Day() == 1:
			if monthNamed[end.Month()-1].MatchString(asked) || strings.Contains(asked, end.Format(time.DateOnly)) || strings.Contains(asked, end.Format("2006-01")) {
				continue
			}
			out = append(out, doubt{"period " + column, fmt.Sprintf("The period runs on into %s, the day after %s ends. %s", end.Format(dayWords), end.AddDate(0, 0, -1).Format("January 2006"), again(end))})
		case moment && bare:
			out = append(out, doubt{"period " + column, fmt.Sprintf("%s holds a time of day, so the period stops at the first moment of %s and leaves out the rest of that day. %s", column, end.Format(dayWords), again(end.AddDate(0, 0, 1)))})
		}
	}
	return out
}

// String is the column as the statement names it.
func (c columnRef) String() string {
	if c.table != "" {
		return c.table + "." + c.name
	}
	return c.name
}

// String is the test as a statement writes it.
func (t columnTest) String() string {
	column := t.column.String()
	switch t.through {
	case "":
	case "day":
		column = "date(" + column + ")"
	default:
		column = t.through + "(" + column + ")"
	}
	values := make([]string, 0, len(t.values))
	for _, v := range t.values {
		if v.kind == tokString {
			values = append(values, "'"+strings.ReplaceAll(v.text, "'", "''")+"'")
		} else {
			values = append(values, v.text)
		}
	}
	switch t.op {
	case "in", "not in":
		return column + " " + strings.ToUpper(t.op) + " (" + strings.Join(values, ", ") + ")"
	case "between", "not between":
		return column + " " + strings.ToUpper(t.op) + " " + strings.Join(values, " AND ")
	case "null":
		return column + " IS NULL"
	case "not null":
		return column + " IS NOT NULL"
	case "true", "false":
		return column + " = " + t.op
	case "is not true", "is not false":
		return column + " " + strings.ToUpper(t.op)
	}
	op := strings.ToUpper(t.op)
	if t.anyCase {
		op = strings.Replace(op, "LIKE", "ILIKE", 1)
	}
	return column + " " + op + " " + strings.Join(values, ", ")
}

// leavesOut reports whether a test keeps what is not one of its values, so a row with no value is lost with them.
func (t columnTest) leavesOut() bool {
	return slices.Contains([]string{"<>", "not in", "not like", "false"}, t.op)
}

// ignoresCase are the providers whose databases compare text without regard to case unless told otherwise.
var ignoresCase = regexp.MustCompile(`(?i)mysql|mariadb|sql ?server|mssql|azure ?sql|tidb|singlestore|doris|starrocks`)

// bareWord is a value without its case, spaces and punctuation, as people and models get those wrong.
func bareWord(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// commentWords splits a column's description into what may be the values it lists.
var commentWords = regexp.MustCompile(`[\p{L}\p{N}]+(?:[_-][\p{L}\p{N}]+)*`)

const maxListedValues = 12

// unheld is the doubt that a filter names a text value its column does not hold. A value that is left out is looked for even when the query found rows, since nothing in the result would show that it left nothing out; a value that is kept only when the query found nothing.
func (r *reading) unheld(s *sqlSelect, t columnTest) (doubt, bool) {
	keeps := t.op == "=" || t.op == "in"
	if !keeps && t.op != "<>" && t.op != "not in" || t.through == "day" {
		return doubt{}, false
	}
	table, info, ok := r.column(s, t.column)
	if !ok || info.Type != "" && !isText(info) {
		return doubt{}, false
	}
	h := r.held(table, t.column.name)
	a := r.tables[strings.ToLower(table.name)]
	fold := t.through != "" || strings.Contains(strings.ToLower(info.Type), "citext") || a != nil && ignoresCase.MatchString(strings.Join(a.Providers, " "))
	same := func(a, b string) bool { return a == b || fold && strings.EqualFold(a, b) }
	described := commentWords.FindAllString(info.Comment, -1)
	var missing, unknown, meant []string
	certain := true
	for _, v := range t.values {
		if v.kind != tokString || v.text == "" {
			return doubt{}, false
		}
		if slices.ContainsFunc(h.seen, func(x string) bool { return same(x, v.text) }) || strings.Contains(info.Comment, v.text) {
			continue
		}
		near := func(x string) bool { return bareWord(x) == bareWord(v.text) }
		i := slices.IndexFunc(h.seen, near)
		switch {
		case i >= 0 && (h.whole || !strings.EqualFold(h.seen[i], v.text)):
			missing, meant = append(missing, v.text), append(meant, h.seen[i])
			certain = certain && h.whole
		case h.whole:
			missing = append(missing, v.text)
			// Many databases that ignore case ignore accents too
			certain = certain && !(fold && slices.ContainsFunc(h.seen, func(x string) bool { return withoutMarks(x) == withoutMarks(v.text) }))
		default:
			if i := slices.IndexFunc(described, near); i >= 0 {
				missing, meant = append(missing, v.text), append(meant, described[i])
				continue
			}
			unknown = append(unknown, v.text)
		}
	}
	// Of several values left out, each is there to leave something out, so one that was seen does not vouch for the rest
	column := table.short() + "." + t.column.name
	key := strings.ToLower(t.column.name)
	switch {
	case len(missing) > 0 && (len(meant) > 0 || len(missing) == len(t.values)):
		never, does := "never holds", map[bool]string{true: "finds nothing", false: "leaves nothing out"}[keeps]
		if !certain {
			never, does = "was not seen to hold", map[bool]string{true: "may find nothing", false: "may leave nothing out"}[keeps]
		}
		note := fmt.Sprintf("%s %s %s, so that condition %s.", column, never, quotedList(missing), does)
		if len(meant) > 0 {
			note += " " + heldValuesAre + " " + quotedList(meant) + "."
		} else if len(h.seen) > 0 {
			note += " " + heldValuesAre + " " + h.list() + "."
			if keeps {
				note += " Run the query again with the one that is meant, or look for the person's word"
				if others := a.textColumns(t.column.name); len(others) > 0 {
					note += " in another column of " + table.short() + ": " + strings.Join(others, ", ") + ", or"
				}
				return doubt{"value " + key, note + " in another table or source. If you find it nowhere, say so instead of giving 0."}, true
			}
		}
		return doubt{"value " + key, note + " Run the query again with the values the column holds."}, true
	case len(unknown) > 0 && !h.whole && (!keeps || r.empty && len(unknown) == len(t.values)):
		why := "nothing you read shows that the column holds " + quotedList(unknown) + ", and if it writes them another way this leaves nothing out"
		if keeps {
			why = "it found nothing, and nothing you read shows how the column writes " + quotedList(unknown)
		}
		if h.looked {
			return doubt{"look " + key, fmt.Sprintf("%s: %s. The column has too many values to list, so look for part of the word with LIKE.", t, why)}, true
		}
		if givenByWith(r.statement, table.name) {
			// Outside this statement there is no such table to read the values of
			return doubt{"look " + key, fmt.Sprintf("%s: %s. Look for part of the word with LIKE.", t, why)}, true
		}
		if r.heldBack(table, a, t.column.name) {
			return doubt{"look " + key, fmt.Sprintf("%s: %s. Its values may be sensitive, so do not list them: count the rows that hold part of the word with LIKE.", t, why)}, true
		}
		return doubt{"look " + key, fmt.Sprintf("%s: %s. Read its values with %s, then run your query again if they differ.", t, why, valuesOf(table, r.written(t.column.name)))}, true
	}
	return doubt{}, false
}

// heldValuesAre opens the part of a note that names values, which the note then came from too.
const heldValuesAre = "It holds"

// heldBack reports whether the values of a table's column would be kept from the turn, so that the model is not told to read them.
func (r *reading) heldBack(table tableRef, a *noteAsset, column string) bool {
	return !r.mayRead(table, a, column, false)
}

// mayRead reports whether the turn may go on with the values of a table's column, or with here set without another model.
func (r *reading) mayRead(table tableRef, a *noteAsset, column string, here bool) bool {
	if r.turn.mayHave == nil {
		return true
	}
	read := r.from.MRNs
	// A view the statement reads is not in the log, which has the tables under it
	if a != nil && a.MRN != "" && (slices.Contains(read, a.MRN) || !r.reads(table)) {
		read = []string{a.MRN}
	}
	return r.turn.mayHave(sensitivity.Origin{Kind: sensitivity.Rows, Source: r.source, Statement: valuesOf(table, column), Columns: []string{column, "count"}, MRNs: read}, here)
}

// valuesOf is the statement that lists a column's values.
func valuesOf(table tableRef, column string) string {
	return fmt.Sprintf("SELECT %s, count(*) FROM %s GROUP BY %s", column, table.name, column)
}

// list is the values a column was seen to hold, and whether some rows have none, which may be what the person means by a word such as waiting.
func (h *heldValues) list() string {
	switch {
	case h.blanks != "":
		return quotedList(h.seen) + ", and " + h.blanks + " rows have no value"
	case h.blank:
		return quotedList(h.seen) + ", and some rows have no value"
	}
	return quotedList(h.seen)
}

// matches reports whether a value fits a LIKE pattern.
func matches(pattern, value string, fold bool) bool {
	expr := strings.NewReplacer("%", ".*", "_", ".").Replace(regexp.QuoteMeta(pattern))
	if fold {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(`(?s)^(?:` + expr + `)$`)
	return err == nil && re.MatchString(value)
}

// unmatched is the doubt that a query found nothing because its LIKE is on a column that holds nothing like that, as with a town looked for in the names of branches. It is unheld for a pattern: a look at the column's values settles it, and when they show nothing like it that may be the answer.
func (r *reading) unmatched(s *sqlSelect, t columnTest) (doubt, bool) {
	if t.op != "like" || !r.empty || t.through == "day" {
		return doubt{}, false
	}
	pattern := t.values[0].text
	word := strings.Trim(pattern, "%_")
	table, info, ok := r.column(s, t.column)
	if !ok || bareWord(word) == "" || info.Type != "" && !isText(info) {
		return doubt{}, false
	}
	h := r.held(table, t.column.name)
	a := r.tables[strings.ToLower(table.name)]
	fold := t.anyCase || t.through != "" || strings.Contains(strings.ToLower(info.Type), "citext") || a != nil && ignoresCase.MatchString(strings.Join(a.Providers, " "))
	if slices.ContainsFunc(h.seen, func(v string) bool { return matches(pattern, v, fold) }) || matches("%"+word+"%", info.Comment, fold) {
		return doubt{}, false
	}
	key := strings.ToLower(t.column.name)
	column := table.short() + "." + t.column.name
	var near []string
	for _, v := range h.seen {
		if strings.Contains(bareWord(v), bareWord(word)) {
			near = append(near, v)
		}
	}
	switch {
	case len(near) > 0 && (h.whole || h.looked):
		return doubt{"value " + key, fmt.Sprintf("%s found nothing, and %s writes it another way. %s %s. Run the query again with the values the column holds.", t, column, heldValuesAre, quotedList(near))}, true
	case !h.whole && (h.looked || givenByWith(r.statement, table.name) || r.heldBack(table, a, t.column.name)):
		// Its values are too many to list, or the model cannot read them, so another look would show no more
		return doubt{}, false
	case !h.whole:
		return doubt{"look " + key, fmt.Sprintf("%s: it found nothing, and nothing you read shows that the column holds anything like it. Read its values with %s, then run your query again if they write it another way.", t, valuesOf(table, r.written(t.column.name)))}, true
	}
	note := fmt.Sprintf("%s never holds anything like %s, so that condition finds nothing.", column, quotedList([]string{pattern}))
	if len(h.seen) > 0 {
		note += " " + heldValuesAre + " " + h.list() + "."
	}
	if others := a.textColumns(t.column.name); len(others) > 0 {
		note += " The person's word may be in another column of " + table.short() + ": " + strings.Join(others, ", ") + ". Look there, and run the query again if it is."
	}
	return doubt{"value " + key, note + " It may be in another table or source too. If you find it nowhere, say so instead of giving 0."}, true
}

// textColumns are the names of a table's text columns but one.
func (a *noteAsset) textColumns(but string) []string {
	var out []string
	for _, c := range a.allColumns() {
		if isText(c) && !strings.EqualFold(c.Name, but) && len(out) < maxListedValues {
			out = append(out, c.Name)
		}
	}
	return out
}

// quotedList is a few values in quotes.
func quotedList(values []string) string {
	more := ""
	if len(values) > maxListedValues {
		more = fmt.Sprintf(" and %d more", len(values)-maxListedValues)
		values = values[:maxListedValues]
	}
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, "'"+truncate(catalogueLine(v), 60)+"'")
	}
	return strings.Join(quoted, ", ") + more
}

// losesBlanks reports whether a test drops rows with no value from a column that has some or may have, and how many when a result counted them. beside are the tests it stands with, one of which may be on that already.
func (r *reading) losesBlanks(s *sqlSelect, t columnTest, beside []columnTest) (blanks string, certain, ok bool) {
	if !t.leavesOut() {
		return "", false, false
	}
	for _, o := range beside {
		if (o.op == "null" || o.op == "not null") && strings.EqualFold(o.column.name, t.column.name) {
			return "", false, false
		}
	}
	table, info, found := r.column(s, t.column)
	if !found {
		return "", false, false
	}
	h := r.held(table, t.column.name)
	switch {
	case h.blank:
		return h.blanks, true, true
	case h.whole && !h.unsure, info.Nullable == nil, !*info.Nullable:
		return "", false, false
	}
	return "", false, true
}

// blanksLost is the doubt that a filter which leaves some values out loses the rows with no value as well.
func (r *reading) blanksLost(s *sqlSelect, t columnTest) (doubt, bool) {
	blanks, certain, ok := r.losesBlanks(s, t, s.tests())
	if !ok {
		return doubt{}, false
	}
	rows := "any rows"
	if certain {
		rows = "the rows"
	}
	if blanks != "" {
		rows = "the " + blanks + " rows"
	}
	return doubt{"blank " + strings.ToLower(t.column.name), fmt.Sprintf("%s also leaves out %s where %s has no value. Unless the person wants those left out, run it again with (%s OR %s IS NULL).", t, rows, t.column.name, t, t.column)}, true
}

// otherwise reports whether a statement narrows what it reads in a way the question's words do not account for, so it may be how the data says one of them. A period never is, and a condition on paid = false is accounted for by a question about what is not paid. words are the stems the question gives, less the one looked for.
func (r *reading) otherwise(words []string) bool {
	for _, s := range r.selects {
		if s.having || s.partial || slices.ContainsFunc(s.conditions(), func(c *condition) bool { return !c.known() }) {
			return true
		}
		for _, t := range s.tests() {
			if t.period() {
				continue
			}
			about := bareWord(t.column.name)
			for _, v := range t.values {
				about += " " + bareWord(v.text)
			}
			if !slices.ContainsFunc(words, func(w string) bool { return strings.Contains(about, bareWord(w)) }) {
				return true
			}
		}
	}
	return false
}

// period reports whether a test compares a column with days only.
func (t columnTest) period() bool {
	for _, v := range t.values {
		if _, _, ok := dayOf(v); !ok && v.kind != tokString {
			return false
		} else if !ok {
			if _, err := time.Parse(time.RFC3339, strings.Replace(v.text, " ", "T", 1)+"Z"); err != nil {
				return false
			}
		}
	}
	return len(t.values) > 0
}

var (
	// questionWord is a word of a question, or the punctuation between two.
	questionWord = regexp.MustCompile(`[\p{L}][\p{L}\p{N}'’_-]*|\d[\d.,-]*|[.,;:!?()"]`)
	// leftOut is a question that says to leave something out.
	leftOut = regexp.MustCompile(`(?i)\b(?:leav(?:e|ing) out|left out|exclud(?:e|es|ing)|except(?: for)?|not counting|don't count|do not count|ignor(?:e|ing)|apart from|other than)\b`)
	// anyKind are the words before a thing that do not say which kind of it is meant.
	anyKind = wordSet(`a an the this that these those each every all any some no many much more most less few fewer several both either such same other another
		our your their his her its my us we you they it is are was were be been do does did has have had can could will would should
		total average mean median typical usual overall whole entire full complete combined net gross sum count number amount
		single different unique distinct separate individual actual real certain particular specific given main own
		highest lowest biggest largest smallest longest shortest greatest least best worst top bottom maximum minimum max min
		cheapest expensive popular common busiest frequent rare big large small long short high low good bad great
		latest newest oldest earliest recent last first second third next previous past current present final
		new old daily weekly monthly quarterly yearly annual hourly today yesterday tomorrow day week month quarter year
		of in on at by for from to with without about per and or but than as if when where which what who how why whose
		counting count including include excluding exclude ignoring ignore leaving leave left except apart omitting omit skipping skip minus
		one two three four five six seven eight nine ten hundred thousand
		show list give tell find get make take bring brought see say handle handled register registered record recorded
		company customer business please just only also not never ever still yet already so far altogether together
		january february march april may june july august september october november december jan feb mar apr jun jul aug sep sept oct nov dec
		monday tuesday wednesday thursday friday saturday sunday`)
)

func wordSet(text string) map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(text) {
		out[w] = true
	}
	return out
}

// singular is a word in lower case without its plural ending.
func singular(w string) string {
	w = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(w, "'s"), "’s"))
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 4 && (strings.HasSuffix(w, "sses") || strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes")):
		return w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		return w[:len(w)-1]
	}
	return w
}

// wordRoot is what a word shares with its other forms, such as return for returned and returns.
func wordRoot(w string) string {
	w = singular(w)
	for _, end := range []string{"ing", "ed", "y"} {
		if s := strings.TrimSuffix(w, end); s != w && len(s) >= 4 {
			return s
		}
	}
	return w
}

// unfiltered is the doubt that a question names a kind of thing, as engine repairs, returned hires or a place, and nothing in the statement or its result says it, so the statement reads every one of them. A statement with a condition the question's other words do not account for is left alone, as that may be the same thing in the data's words.
func (r *reading) unfiltered(ctx context.Context, tr *transport, asked string, rows [][]string) []doubt {
	if asked == "" {
		return nil
	}
	tables := map[string]tableRef{}
	var known strings.Builder
	for _, s := range r.selects {
		for _, t := range s.tables {
			tables[singular(t.short())] = t
			parts := strings.Split(t.short(), "_")
			tables[singular(parts[len(parts)-1])] = t
			known.WriteString(" " + t.name)
			for _, c := range r.tables[strings.ToLower(t.name)].allColumns() {
				known.WriteString(" " + c.Name)
			}
		}
		for _, t := range s.tests() {
			known.WriteString(" " + t.String())
		}
	}
	for _, row := range rows {
		known.WriteString(" " + strings.Join(row, " "))
	}
	holds := strings.ToLower(known.String() + " " + r.source)
	words := questionWord.FindAllString(asked, -1)
	stems := func(but string) []string {
		var out []string
		for _, w := range words {
			if lower := strings.ToLower(w); len(w) >= 3 && lower != but && !anyKind[lower] {
				out = append(out, wordRoot(w))
			}
		}
		return out
	}
	var missing []string
	var about tableRef
	for i, w := range words {
		lower := strings.ToLower(w)
		if !unicode.IsLetter([]rune(w)[0]) || len(w) < 4 || anyKind[lower] || strings.Contains(holds, wordRoot(w)) || strings.ContainsAny(w, "'’") {
			continue
		}
		capital := func(i int) bool { return i >= 0 && i < len(words) && unicode.IsUpper([]rune(words[i])[0]) }
		var of tableRef
		kind := false
		if i+1 < len(words) && (i == 0 || !capital(i)) {
			of, kind = tables[singular(words[i+1])]
		}
		if !kind && i >= 3 && slices.Contains([]string{"were", "are", "was", "is", "got"}, strings.ToLower(words[i-1])) && slices.Contains([]string{"that", "which", "who"}, strings.ToLower(words[i-2])) {
			// hires that were returned
			of, kind = tables[singular(words[i-3])]
		}
		// A place, as in "in Ludlow", or a name a column was seen to hold. Any other name may be the company's own, as in "users of Acme Cloud"
		name := i > 0 && capital(i) && strings.ToUpper(w) != w && lower != "marmot" &&
			(slices.Contains([]string{"in", "at"}, strings.ToLower(words[i-1])) && !capital(i+1) || r.turn.sawValue(w))
		// "our Ludlow branch" is one branch, where "Acme customers" may be all of them
		if i > 0 && !name && capital(i) && !capital(i-1) && i+1 < len(words) && !capital(i+1) && strings.ToUpper(w) != w && lower != "marmot" && singular(words[i+1]) == words[i+1] {
			if t, a := r.thing(ctx, tr, words[i+1]); len(a.textColumns("")) > 0 {
				kind, of = true, t
				r.tables[strings.ToLower(t.name)] = a
			}
		}
		if !kind && !name || r.otherwise(stems(lower)) {
			continue
		}
		// Student complaints are about another table, not a kind of complaint
		if kind && !name && (r.turn.tableAsset(ctx, tr, r.source, tableRef{name: lower}) != nil || r.turn.tableAsset(ctx, tr, r.source, tableRef{name: lower + "s"}) != nil) {
			continue
		}
		if kind && !name {
			about = of
		}
		missing = append(missing, w)
	}
	if len(missing) > 1 {
		about = tableRef{}
	}
	if len(missing) == 1 && about.name != "" && !r.reads(about) {
		return []doubt{{"kind " + strings.ToLower(missing[0]), fmt.Sprintf("The question says '%s', and the statement has no condition for it, so the figures cover all the others too. The table %s has the text columns %s: join it and run the query again with a condition on the one that holds '%s'.", missing[0], about.name, strings.Join(r.tables[strings.ToLower(about.name)].textColumns(""), ", "), missing[0])}}
	}
	// Without a text column to look at there is nothing to tell the model to do
	if len(missing) > 0 && r.whereToLook(about) != "" {
		return []doubt{{"kind " + strings.ToLower(strings.Join(missing, " ")), fmt.Sprintf("The question says %s, and the statement has no condition for it, so the figures cover all the others too.%s", quotedList(missing), r.whereToLook(about))}}
	}
	if m := leftOut.FindString(asked); m != "" && !r.narrowed() && !setsApart(asked[strings.Index(asked, m)+len(m):], rows) && r.whereToLook(tableRef{}) != "" {
		return []doubt{{"exclusion", fmt.Sprintf("The question says %q, and the statement has no condition that leaves anything out.%s", strings.ToLower(m), r.whereToLook(tableRef{}))}}
	}
	return nil
}

// setsApart reports whether a result has a row for what a question leaves out, as one with a row for each status has for no-shows, so it can be left out from there.
func setsApart(left string, rows [][]string) bool {
	if len(rows) < 2 {
		return false
	}
	for _, w := range questionWord.FindAllString(left, -1) {
		if len(w) < 4 || anyKind[strings.ToLower(w)] {
			continue
		}
		root := bareWord(wordRoot(w))
		for _, row := range rows {
			if slices.ContainsFunc(row, func(cell string) bool { return strings.Contains(bareWord(cell), root) }) {
				return true
			}
		}
	}
	return false
}

// belongs matches "the vet's practice", the thing one thing belongs to.
var belongs = regexp.MustCompile(`(?i)\b(\pL+)['’]s (\pL+)`)

// unread is the doubt that a question says which of a thing it means by what it belongs to, as the vet's practice, and the statement joins that thing by some other way, as the pet's practice: it reads neither the table of vets nor a column named for one.
func (r *reading) unread(ctx context.Context, tr *transport, asked string) []doubt {
	read := map[string]tableRef{}
	names := strings.ToLower(r.statement)
	for _, s := range r.selects {
		for _, t := range s.tables {
			read[singular(t.short())] = t
		}
	}
	if len(read) < 2 {
		return nil
	}
	for _, m := range belongs.FindAllStringSubmatch(asked, -1) {
		owner, thing := singular(m[1]), singular(m[2])
		if _, ok := read[thing]; !ok || strings.Contains(names, owner) {
			continue
		}
		if of, a := r.thing(ctx, tr, owner); a != nil {
			return []doubt{{"through " + owner, fmt.Sprintf("The question asks about the %s's %s, and the statement does not read %s, so it finds the %s another way. Join %s through %s and run the query again.", owner, thing, of.name, thing, thing, of.name)}}
		}
	}
	// Said without the possessive, as "the vets at our Thornbury practice", the table the statement went through has to be one the question does not name and the one it names has to fit in its place
	said := map[string]bool{}
	words := questionWord.FindAllString(asked, -1)
	for _, w := range words {
		said[singular(w)] = true
	}
	for by, through := range read {
		for thing, of := range read {
			if said[by] || !said[thing] || !r.asset(through).points(thing) {
				continue
			}
			for _, w := range words {
				owner := singular(w)
				if _, ok := read[owner]; ok || len(owner) < 3 || anyKind[strings.ToLower(w)] || strings.Contains(names, owner) {
					continue
				}
				t, a := r.thing(ctx, tr, owner)
				if !a.points(thing) {
					continue
				}
				for base, from := range read {
					if base != by && base != thing && r.asset(from).points(owner) && r.asset(from).points(by) {
						return []doubt{{"through " + owner, fmt.Sprintf("The question speaks of %s and not of %s, and the statement finds %s through %s without reading %s. Join %s through %s and run the query again.", t.name, through.short(), of.short(), through.short(), t.name, of.short(), t.name)}}
					}
				}
			}
		}
	}
	return nil
}

// reads reports whether the statement reads a table.
func (r *reading) reads(t tableRef) bool {
	return slices.ContainsFunc(r.selects, func(s *sqlSelect) bool { return slices.Contains(s.tables, t) })
}

// asset is what the catalogue holds of a table the statement reads.
func (r *reading) asset(t tableRef) *noteAsset { return r.tables[strings.ToLower(t.name)] }

// thing is the table in the statement's source that holds a kind of thing, such as branches for a branch, or nil.
func (r *reading) thing(ctx context.Context, tr *transport, word string) (tableRef, *noteAsset) {
	word = strings.ToLower(word)
	for _, s := range r.selects {
		for _, t := range s.tables {
			if singular(t.short()) == word {
				return t, r.asset(t)
			}
		}
	}
	names := []string{word + "s", word, word + "es"}
	if stem, ok := strings.CutSuffix(word, "y"); ok {
		names = append(names, stem+"ies")
	}
	for _, name := range names {
		if a := r.turn.tableAsset(ctx, tr, r.source, tableRef{name: name}); a != nil {
			return tableRef{name: name}, a
		}
	}
	return tableRef{}, nil
}

// points reports whether a table has the id of a thing, as pets has practice_id.
func (a *noteAsset) points(thing string) bool {
	return slices.ContainsFunc(a.allColumns(), func(c asset.SchemaColumn) bool {
		m := idColumn.FindStringSubmatch(c.Name)
		return m != nil && strings.EqualFold(m[1]+m[2], thing)
	})
}

var (
	// forEach matches the thing a question asks a figure for each of.
	forEach = regexp.MustCompile(`(?i)\b(?:each|every)\s+(\pL{3,})`)
	// averaged is a question whose "each" may be the thing averaged over, as what each visit costs on average.
	averaged = regexp.MustCompile(`(?i)\b(?:average|avg|mean|median|typical(?:ly)?|usual(?:ly)?)\b`)
)

// ungrouped is the doubt that a question asks for a figure for each of a thing the statement has a column for, and the statement adds them all up into one row.
func (r *reading) ungrouped(asked string, rows [][]string) []doubt {
	m := forEach.FindStringSubmatch(asked)
	s := r.selects[0]
	if m == nil || len(r.selects) != 1 || len(rows) != 1 || s.grouped || s.star || s.limited || averaged.MatchString(asked) || len(s.columns) == 0 || slices.ContainsFunc(s.columns, func(it selectItem) bool { return it.column != nil }) {
		return nil
	}
	// A total beside a query that gave each one, or one of them looked at by itself
	if slices.ContainsFunc(r.turn.cards, func(c *QueryCard) bool {
		return c.reading != nil && slices.ContainsFunc(c.reading.selects, func(s *sqlSelect) bool { return s.grouped })
	}) {
		return nil
	}
	thing := singular(m[1])
	for _, t := range s.tables {
		for _, name := range []string{thing, thing + "_name", thing + "_id"} {
			c, ok := r.asset(t).column(name)
			if !ok || slices.ContainsFunc(s.tests(), func(t columnTest) bool { return strings.EqualFold(t.column.name, c.Name) }) {
				continue
			}
			return []doubt{{"each " + thing, fmt.Sprintf("The question asks for each %s, and the statement gives one row for all of them together. Run it again with %s in the select list and in GROUP BY.", thing, c.Name)}}
		}
	}
	return nil
}

// narrowed reports whether a statement has any condition other than a period.
func (r *reading) narrowed() bool { return r.otherwise(nil) }

// whereToLook names the text columns a missing condition may be on, those of the table it is about, or of every table the statement reads, or is empty when the catalogue has none.
func (r *reading) whereToLook(of tableRef) string {
	var columns, kept []string
	// A column the model in use may read comes first as the example, so that the turn moves to another model only for want of one
	example, elsewhere := "", ""
	for _, s := range r.selects {
		for _, t := range s.tables {
			if of.name != "" && t != of {
				continue
			}
			for _, c := range r.tables[strings.ToLower(t.name)].allColumns() {
				if isText(c) && len(columns) < maxListedValues && !slices.Contains(columns, t.short()+"."+c.Name) {
					columns = append(columns, t.short()+"."+c.Name)
					switch {
					case r.mayRead(t, r.asset(t), c.Name, true):
						example = cmp.Or(example, valuesOf(t, c.Name))
					case r.heldBack(t, r.asset(t), c.Name):
						kept = append(kept, t.short()+"."+c.Name)
					default:
						elsewhere = cmp.Or(elsewhere, valuesOf(t, c.Name))
					}
				}
			}
		}
	}
	if len(columns) == 0 {
		return ""
	}
	names := strings.Join(columns, ", ")
	example = cmp.Or(example, elsewhere)
	if example == "" {
		return fmt.Sprintf(" The text columns are %s. Their values may be sensitive, so do not list them: run the query again with a condition on the likeliest.", names)
	}
	note := fmt.Sprintf(" The text columns are %s. Read the values of the likeliest, as with %s, and run the query again with a condition on it.", names, example)
	if len(kept) > 0 {
		note += " Do not list the values of " + strings.Join(kept, ", ") + ", which may be sensitive."
	}
	return note
}

var (
	idColumn   = regexp.MustCompile(`^(?:(.*[^_])_)?(?i:id)$|^(.*[a-z])I[dD]$`)
	nameColumn = regexp.MustCompile(`(?i)^(?:(?:full|display)?_?name|title|label|.*_(?:name|title))$`)
	asksForID  = regexp.MustCompile(`(?i)\bids?\b|\bnumbers?\b|\bcodes?\b|\bidentifiers?\b|_id\b`)
)

// unnamed is the doubt that a result names things only by an id though the table the id belongs to holds their names, as Base 2 for Braunston.
func (r *reading) unnamed(ctx context.Context, tr *transport, asked string, columns []string, rows [][]string) []doubt {
	s := r.selects[0]
	if asked == "" || asksForID.MatchString(asked) || s.star || len(s.columns) != len(columns) || len(columns) < 2 || len(rows) == 0 {
		return nil
	}
	// Anything that is not a number already says which is which
	for _, row := range rows {
		for _, cell := range row {
			if _, err := strconv.ParseFloat(cell, 64); err != nil && cell != "" {
				return nil
			}
		}
	}
	for _, it := range s.columns {
		if it.column == nil {
			continue
		}
		m := idColumn.FindStringSubmatch(it.column.name)
		if m == nil {
			continue
		}
		thing := strings.ToLower(m[1] + m[2])
		if thing == "" {
			if t, _, ok := r.column(s, *it.column); ok {
				thing = singular(t.short())
			}
		}
		if thing == "" {
			continue
		}
		var of tableRef
		var a *noteAsset
		for _, t := range s.tables {
			if singular(t.short()) == thing {
				of, a = t, r.tables[strings.ToLower(t.name)]
			}
		}
		if a == nil {
			of, a = r.thing(ctx, tr, thing)
		}
		names := a.allColumns()
		i := slices.IndexFunc(names, func(c asset.SchemaColumn) bool {
			return nameColumn.MatchString(c.Name) && !strings.Contains(c.Name, ".") && (c.Type == "" || isText(c))
		})
		if i < 0 || r.heldBack(of, a, names[i].Name) {
			continue
		}
		return []doubt{{"name " + thing, fmt.Sprintf("The rows say which %s only by %s, which means nothing to the person. The table %s has %s: join it, run the query again with %s in place of the id, and answer with the names.", thing, it.column.name, of.short(), names[i].Name, names[i].Name)}}
	}
	return nil
}
