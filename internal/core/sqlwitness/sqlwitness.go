// Package sqlwitness reads SQL that somebody or something already wrote and says what it tells about the tables: which columns are put equal and which values go with a table. It asks no model and no database. A statement it cannot read as a whole is skipped, and nothing is said of a table or a column the catalogue does not know.
package sqlwitness

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
)

// Dialect is how a statement is written, which decides what quotes, comments and backslashes mean. Any other name, or none, is read by what the dialects share.
type Dialect string

const (
	PostgreSQL Dialect = "postgresql"
	MySQL      Dialect = "mysql"
	BigQuery   Dialect = "bigquery"
	Snowflake  Dialect = "snowflake"
	SQLServer  Dialect = "sqlserver"
	Trino      Dialect = "trino"
)

// Bounds on what is read, past what people write. A statement over one is skipped.
const (
	maxText       = 1 << 20
	maxStatement  = 200_000
	maxTokens     = 20_000
	maxAllTokens  = 200_000
	maxStatements = 5_000
	maxDepth      = 100
	maxRelations  = 100
	// maxSteps is how many look-ups one statement may cost, which ends one made to be slow.
	maxSteps = 50_000
	// maxAllSteps is how many one text may cost.
	maxAllSteps = 1_000_000
	// maxValues is the most values one condition may list.
	maxValues = 20
)

// Column is a column of a catalogued table.
type Column struct {
	Name string
	// Type is what its source calls the type, or empty.
	Type string
	// Values says that the column holds a few harmless values, such as a status, so that those a statement compares it with may be kept. Without it they are dropped.
	Values bool
	// Held says that the column is sensitive, so that no value beside it is kept whatever else is set.
	Held bool
}

// Table is a table as the catalogue has it.
type Table struct {
	// ID is what the caller knows it by, such as its MRN.
	ID string
	// Path is its name with those above it, the outermost first, such as shop, public, orders.
	Path    []string
	Columns []Column
}

// Side is one side of a join.
type Side struct {
	Table   string
	Columns []string
}

// Join says that the columns of two tables, or of a table and itself, were put equal, pair by pair. One column of a table put equal to itself in another row is left out, since no key follows from it. The sides are in the order of their names and say nothing of which holds the key.
type Join struct {
	Left, Right Side
	// Converted is set when a value was cast or changed before it was compared, so the columns do not hold the same as they are.
	Converted bool
	// More is set when something else ties the two tables as well, such as a range of dates, so these columns alone may not be enough.
	More bool

	text string
}

// Condition is one that all the rows read of a table had to meet, or all in one role where a statement reads the table in two, such as employees and their managers.
type Condition struct {
	Table, Column string
	// Op is =, <>, <, <=, >, >=, IN, NOT IN, IS NULL, IS NOT NULL, IS TRUE, IS NOT TRUE, IS FALSE or IS NOT FALSE.
	Op string
	// Values are as SQL writes them, text in quotes.
	Values []string

	text string
}

// The String forms are one short line each, with the names the catalogue has. Two that read the same say the same.
func (j Join) String() string {
	s := j.text
	if j.Converted {
		s += " converted"
	}
	if j.More {
		s += " more"
	}
	return s
}
func (c Condition) String() string { return c.text }

// Place is where a statement stands.
type Place struct {
	// Name is a query's id, a file's path or a dashboard's name, and Line where in it the statement starts.
	Name string
	Line int
	// Writer tells apart who or what wrote it: two statements of one writer are one opinion.
	Writer string
	// At is when it was run or last changed.
	At time.Time
}

// Said is what one statement says.
type Said struct {
	Place
	// Print is the same for statements that differ only in their values, blanks, capitals and comments.
	Print uint64
	// Text is the same also where PostgreSQL gives a statement back in its own words, as it does for a view: with more brackets, casts and whole names.
	Text uint64
	// Tables are the IDs of the known tables it reads.
	Tables     []string
	Joins      []Join
	Conditions []Condition
}

// Reading is what a text says. Other counts statements that are no query, such as a migration's, and Skipped queries that could not be read.
type Reading struct {
	Said           []Said
	Other, Skipped int
}

// Catalogue is the tables a text may speak of: only those of the source it is for, since names are looked up by themselves.
type Catalogue struct {
	byName map[string][]*table
}

type table struct {
	Table
	// said is the shortest end of its path that no other table has.
	said    string
	path    []string
	columns map[string]*Column
}

// NewCatalogue takes the tables a text may speak of. A name two of them share is only understood where the text says which is meant.
func NewCatalogue(tables []Table) *Catalogue {
	c := &Catalogue{byName: map[string][]*table{}}
	for _, t := range tables {
		if len(t.Path) == 0 {
			continue
		}
		k := &table{Table: t, columns: map[string]*Column{}}
		for _, p := range t.Path {
			k.path = append(k.path, strings.ToLower(p))
		}
		for i, col := range t.Columns {
			name := strings.ToLower(col.Name)
			if _, twice := k.columns[name]; twice {
				// Two columns that differ in their capitals alone cannot be told apart here
				k.columns[name] = nil
				continue
			}
			k.columns[name] = &t.Columns[i]
		}
		name := k.path[len(k.path)-1]
		c.byName[name] = append(c.byName[name], k)
	}
	for _, same := range c.byName {
		for _, t := range same {
			for n := 1; n <= len(t.path); n++ {
				t.said = strings.Join(t.Path[len(t.Path)-n:], ".")
				end := t.path[len(t.path)-n:]
				if !slices.ContainsFunc(same, func(o *table) bool { return o != t && endsIn(o.path, end) }) {
					break
				}
			}
		}
	}
	return c
}

// endsIn reports whether a path ends in another. An empty part, as in SQL Server's shop..orders or one a template fills in, matches any.
func endsIn(path, end []string) bool {
	if len(end) > len(path) {
		return false
	}
	for i, p := range end {
		if p != "" && path[len(path)-len(end)+i] != p {
			return false
		}
	}
	return true
}

// find is the one table a path means, or nil when none or several could be meant.
func (c *Catalogue) find(path []string) *table {
	low := make([]string, len(path))
	for i, p := range path {
		low[i] = strings.ToLower(p)
	}
	var found *table
	for _, t := range c.byName[low[len(low)-1]] {
		if endsIn(t.path, low) {
			if found != nil {
				return nil
			}
			found = t
		}
	}
	return found
}

// Read says what each statement in a text says of the tables. at is the place of the text, and each statement's line is counted from the line there.
func (c *Catalogue) Read(text string, d Dialect, at Place) Reading {
	out, _ := c.ReadContext(context.Background(), text, d, at)
	return out
}

// ReadContext is Read that ends soon after its context does, in the middle of a statement too. It then says nothing but the context's error.
func (c *Catalogue) ReadContext(ctx context.Context, text string, d Dialect, at Place) (out Reading, err error) {
	if len(text) > maxText {
		out.Skipped++
		return out, nil
	}
	stop := &stopper{ctx: ctx}
	defer func() {
		if r := recover(); r != nil {
			if _, ours := r.(stopped); !ours {
				panic(r)
			}
			out, err = Reading{}, ctx.Err()
		}
	}()
	stop.check()
	at.Line = max(at.Line, 1)
	sc := &script{made: map[string]bool{}, stop: stop}
	for i, s := range split(lex(withoutTemplates(text, stop), d, stop), d) {
		stop.check()
		if i == maxStatements {
			out.Skipped++
			break
		}
		said, what := c.read(s, d, sc)
		sc.after(s)
		switch what {
		case isOther:
			out.Other++
		case isSkipped:
			out.Skipped++
		case isRead:
			said.Place = at
			said.Line += s[0].line - 1
			out.Said = append(out.Said, said)
		}
	}
	return out, nil
}

// stopper ends a reading whose context is done.
type stopper struct {
	ctx context.Context
	n   int
}

// stopped is what a stopper panics with, as the parser does over what it cannot read.
type stopped struct{}

func (s *stopper) check() {
	if s.ctx.Err() != nil {
		panic(stopped{})
	}
}

// sometimes looks at the context once in many calls, for what is done very often.
func (s *stopper) sometimes() {
	if s.n++; s.n%1024 == 0 {
		s.check()
	}
}

type outcome int

const (
	isRead outcome = iota
	isSkipped
	isOther
)

func (c *Catalogue) read(toks []token, d Dialect, sc *script) (said Said, what outcome) {
	start := queryStart(toks)
	if start < 0 {
		return said, isOther
	}
	last := toks[len(toks)-1]
	if sc.steps > maxAllSteps || len(toks) > maxTokens || last.end-toks[0].start > maxStatement {
		return said, isSkipped
	}
	r := &reader{catalogue: c, script: sc, joins: map[string]Join{}, conditions: map[string]Condition{}, tables: map[string]bool{}}
	defer func() {
		sc.steps += r.steps
		if r := recover(); r != nil {
			if _, ours := r.(unreadable); !ours {
				panic(r)
			}
			said, what = Said{}, isSkipped
		}
	}()
	p := &parser{toks: toks, i: start, dialect: d, stop: sc.stop}
	q := p.query()
	// INSERT, CREATE and COPY may have something of their own behind it
	if end := p.at(); end.kind != endToken && (start == 0 || !end.is("on") && !end.is("returning") && !end.is("to") && !end.is("with")) {
		p.fail()
	}
	r.bind(q, nil, nil)
	r.readQuery(q, false)
	return Said{
		Print:      fingerprint(toks[start:]),
		Text:       textprint(toks[start:]),
		Tables:     sortedKeys(r.tables),
		Joins:      sortedValues(r.joins),
		Conditions: sortedValues(r.conditions),
	}, isRead
}

// script is what the statements of a text did before the one that is read.
type script struct {
	stop  *stopper
	steps int
	// made are the names of tables and views the text itself fills, which are not those of the catalogue.
	made map[string]bool
	// used are the databases and schemas it said to use, all of which a table must be in unless its whole name is given.
	used []string
}

func (s *script) means(path []string, t *table) bool {
	return !s.made[strings.ToLower(path[len(path)-1])] && (len(path) == len(t.path) || !slices.ContainsFunc(s.used, func(name string) bool { return !slices.Contains(t.path[:len(t.path)-1], name) }))
}

func (s *script) after(toks []token) {
	is := func(i int, words ...string) bool {
		return i < len(toks) && slices.ContainsFunc(words, toks[i].is)
	}
	if is(0, "use") && !is(1, "role", "warehouse") || is(0, "set") && (is(1, "search_path", "schema") || is(2, "search_path", "schema")) {
		s.used = append(s.used, strings.ToLower(toks[len(toks)-1].text))
		return
	}
	for i := range toks {
		if is(0, "create") && i < 8 && is(i, "table", "view") || is(0, "select", "with") && is(i, "into") {
			for i++; is(i, "temp", "temporary", "unlogged", "table", "if", "not", "exists"); i++ {
			}
			for i+2 < len(toks) && toks[i+1].is(".") {
				i += 2
			}
			if i < len(toks) {
				s.made[strings.ToLower(toks[i].text)] = true
			}
			return
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func sortedValues[V any](m map[string]V) []V {
	var out []V
	for _, k := range sortedKeys(m) {
		out = append(out, m[k])
	}
	return out
}

// newJoin puts the sides and their columns in the order of their names.
func newJoin(a, b *table, columns [][2]string, converted, more bool) Join {
	slices.SortFunc(columns, func(x, y [2]string) int { return cmp.Or(cmp.Compare(x[0], y[0]), cmp.Compare(x[1], y[1])) })
	columns = slices.Compact(columns)
	left, right := Side{Table: a.ID}, Side{Table: b.ID}
	for _, c := range columns {
		left.Columns, right.Columns = append(left.Columns, c[0]), append(right.Columns, c[1])
	}
	say := func(t *table, s Side) string { return t.said + "(" + strings.Join(s.Columns, ", ") + ")" }
	return Join{Left: left, Right: right, Converted: converted, More: more, text: say(a, left) + " = " + say(b, right)}
}
