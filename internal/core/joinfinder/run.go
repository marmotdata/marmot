package joinfinder

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

type finder struct {
	tables   []*table
	counter  Counter
	left     int
	perTable int
	// named are the tables that each stem looked for names.
	named map[string][]hit
}

type hit struct {
	*table
	fit fit
}

// table is a Table with what its names say.
type table struct {
	*Table
	columns []column
	thing   []string
	// tag is the word all of its columns begin with, which stands for the table elsewhere: cu in cu_id and cu_name, and in or_cu_id.
	tag string
	// asked is how many statements were run on its behalf, and unique what is known of its columns.
	asked  int
	unique map[string]bool
	failed bool
	// original is the table it is a copy of.
	original *table
}

type column struct {
	Name  string
	kind  kind
	words []string
	stem  []string
	keyed bool
	// own is whether it names the rows of its own table: id, or customer_id in customers.
	own bool
}

// rival is one table a column may point at.
type rival struct {
	Verdict
	from, to *table
	fit      fit
}

func read(t *Table) *table {
	out := &table{Table: t, thing: thing(t.Name), unique: map[string]bool{}}
	if len(t.Key) == 1 {
		out.unique[t.Key[0]] = true
	}
	shared := len(t.Columns) > 1
	for _, c := range t.Columns {
		ws := words(c.Name)
		out.columns = append(out.columns, column{Name: c.Name, kind: kindOf(c.Type), words: ws})
		shared = shared && len(ws) > 1 && ws[0] == out.columns[0].words[0]
	}
	if shared {
		out.tag = out.columns[0].words[0]
	}
	for i := range out.columns {
		c := &out.columns[i]
		if shared {
			c.words = c.words[1:]
		}
		c.stem, c.keyed = meant(c.words)
	}
	return out
}

// fit is how well a stem names the table, by its name or its tag.
func (t *table) fit(stem []string) fit {
	if t.tag != "" && len(stem) == 1 && stem[0] == singular(t.tag) {
		return exact
	}
	return fits(stem, t.thing)
}

func (t *table) isKey(column string) bool { return len(t.Key) == 1 && t.Key[0] == column }

func (t *table) column(name string) column {
	return t.columns[slices.IndexFunc(t.columns, func(c column) bool { return c.Name == name })]
}

var errLimit = errors.New("the limit of statements is reached")

// spend takes one statement on behalf of a table.
func (f *finder) spend(ctx context.Context, t *table) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.left == 0 || t.asked >= f.perTable {
		return errLimit
	}
	f.left--
	t.asked++
	return nil
}

func (f *finder) run(ctx context.Context) []Verdict {
	twins := f.twins()
	for _, t := range f.tables {
		t.original = f.original(t)
		for i := range t.columns {
			t.columns[i].own = f.own(t, t.columns[i].stem)
		}
	}
	var out []Verdict
	for _, t := range f.tables {
		if ctx.Err() != nil {
			break
		}
		var all [][]*rival
		for _, c := range t.columns {
			all = append(all, f.tested(ctx, f.propose(t, c, twins)))
		}
		for _, rs := range append(all, f.composites(ctx, t)...) {
			decide(rs)
			for _, r := range rs {
				out = append(out, r.Verdict)
			}
		}
	}
	return out
}

// own reports whether a column that says stem names the rows of its own table. In ticket_label a label_id does not when there is a table label.
func (f *finder) own(t *table, stem []string) bool {
	if len(stem) == 0 {
		return true
	}
	switch t.fit(stem) {
	case exact:
		return true
	case partly, short:
		return len(stem) <= len(t.thing) && !slices.ContainsFunc(f.naming(stem), func(o hit) bool { return o.Schema == t.Schema && o.fit == exact })
	default:
		return false
	}
}

// naming lists the tables that a stem names.
func (f *finder) naming(stem []string) []hit {
	key := strings.Join(stem, " ")
	out, ok := f.named[key]
	if !ok {
		for _, t := range f.tables {
			if fit := t.fit(stem); fit != noFit {
				out = append(out, hit{t, fit})
			}
		}
		f.named[key] = out
	}
	return out
}

// twins are the pairs of schemas that are copies of one another: at least two tables and half of the smaller have the same names.
func (f *finder) twins() map[[2]string]bool {
	names := map[string]map[string]bool{}
	for _, t := range f.tables {
		if names[t.Schema] == nil {
			names[t.Schema] = map[string]bool{}
		}
		names[t.Schema][strings.ToLower(t.Name)] = true
	}
	out := map[[2]string]bool{}
	for a, as := range names {
		for b, bs := range names {
			both := 0
			for n := range as {
				if bs[n] {
					both++
				}
			}
			out[[2]string{a, b}] = a != b && both >= 2 && 2*both >= min(len(as), len(bs))
		}
	}
	return out
}

// original is the table that t is a copy of: one whose name is t's without some words at an end, and that has the same columns.
func (f *finder) original(t *table) *table {
	for _, o := range f.tables {
		n := o.thing
		if o.Schema == t.Schema && len(n) > 0 && len(n) < len(t.thing) && (slices.Equal(n, t.thing[:len(n)]) || slices.Equal(n, t.thing[len(t.thing)-len(n):])) && alike(t, o) {
			return o
		}
	}
	return nil
}

// alike reports whether two tables share most of their columns.
func alike(a, b *table) bool {
	same := 0
	for _, c := range a.columns {
		if slices.ContainsFunc(b.columns, func(k column) bool { return strings.EqualFold(k.Name, c.Name) }) {
			same++
		}
	}
	return same >= 2 && 5*same >= 4*min(len(a.columns), len(b.columns))
}

// propose lists the tables a column may point at by its name and type, the best fit first and those of its own schema before others.
func (f *finder) propose(t *table, c column, twins map[[2]string]bool) []*rival {
	if c.kind == other || c.own {
		return nil
	}
	var out []*rival
	near := f.naming(c.stem)
	if slices.Equal(c.stem, []string{"parent"}) {
		near = append(slices.Clone(near), hit{t, exact})
	}
	for _, to := range near {
		if to.original != nil || twins[[2]string{t.Schema, to.Schema}] {
			continue
		}
		keyKind := other
		if len(to.Key) == 1 {
			keyKind = typeOf(to.Table, to.Key[0])
		}
		for _, k := range to.columns {
			// Of a table's own names the one of the column's type is meant
			if to.table == t && k.Name == c.Name || !k.own && !to.isKey(k.Name) || len(to.Key) > 1 && slices.Contains(to.Key, k.Name) || !comparable(c.kind, k.kind) || c.kind != k.kind && c.kind == keyKind {
				continue
			}
			out = append(out, newRival(t, to.table, []string{c.Name}, []string{k.Name}, to.fit))
		}
	}
	return sorted(out)
}

func newRival(from, to *table, a, b []string, fit fit) *rival {
	return &rival{Verdict: Verdict{Join: Join{From: from.Table, To: to.Table, FromColumns: a, ToColumns: b}}, from: from, to: to, fit: fit}
}

// away is 1 for a table in another schema.
func away(r *rival) int { return len(slices.Compact([]string{r.from.Schema, r.to.Schema})) - 1 }

func sorted(rs []*rival) []*rival {
	slices.SortStableFunc(rs, func(a, b *rival) int {
		if c := cmp.Compare(a.fit, b.fit); c != 0 {
			return c
		}
		return cmp.Compare(away(a), away(b))
	})
	return rs
}

// tested counts the rivals for one column, first whether the other column has one row for each value where no key says so.
func (f *finder) tested(ctx context.Context, rs []*rival) []*rival {
	for _, r := range rs {
		switch unique, known := f.isUnique(ctx, r); {
		case !known:
			r.Standing, r.Reason = NotChecked, "not known whether the other column is unique"
			continue
		case !unique:
			r.Standing, r.Reason = Dropped, "the other column repeats values or lacks some"
			continue
		}
		how := AsIs
		if typeOf(r.From, r.FromColumns[0]) != typeOf(r.To, r.ToColumns[0]) {
			how = AsText
		}
		f.match(ctx, r, how)
	}
	return rs
}

func (f *finder) isUnique(ctx context.Context, r *rival) (unique, known bool) {
	t, name := r.to, r.ToColumns[0]
	if u, ok := t.unique[name]; ok || t.failed {
		return u, ok
	}
	// All columns of the table that anything may point at are counted at once
	var columns []string
	for _, c := range t.columns {
		if _, ok := t.unique[c.Name]; !ok && c.kind != other && (c.own || c.keyed) {
			columns = append(columns, c.Name)
		}
	}
	if f.spend(ctx, r.from) != nil {
		return false, false
	}
	rows, held, err := f.counter.Hold(ctx, t.Table, columns)
	if err != nil || len(held) != len(columns) {
		t.failed = true
		return false, false
	}
	for i, h := range held {
		t.unique[columns[i]] = rows > 0 && h.Filled == rows && h.Distinct == rows
	}
	return t.unique[name], true
}

func (f *finder) match(ctx context.Context, r *rival, how Compare) {
	r.At = time.Now()
	if err := f.spend(ctx, r.from); err != nil {
		r.Standing, r.Reason = NotChecked, "not run within the limits"
		return
	}
	m, err := f.counter.Match(ctx, r.Join, how)
	switch {
	case err != nil:
		r.Standing, r.Reason = NotChecked, "the count failed"
	case m.Rows == 0:
		r.Standing, r.Reason = NotChecked, "no values to look for"
	default:
		r.Match, r.Compare = m, how
	}
}

// decide gives every rival for the same columns its standing. At most one is a fact or a guess.
func decide(rs []*rival) {
	var held, lacking []*rival
	open := false
	for _, r := range rs {
		switch {
		case r.Standing == NotChecked:
			open = true
		case r.Standing == Dropped:
			lacking = append(lacking, r)
		case r.Match.Share() < nearly:
			r.Standing, r.Reason = Dropped, "values are missing on the other side"
			lacking = append(lacking, r)
		default:
			held = append(held, r)
		}
	}
	if len(held) == 0 {
		return
	}
	best, second := held[0], (*rival)(nil)
	for _, r := range held[1:] {
		r.Standing, r.Reason = Dropped, "another table fits as well or better"
		if r.to.Schema == best.to.Schema || best.to.Schema != best.from.Schema {
			second = r
		}
	}
	switch {
	case second != nil:
		best.Standing, best.Reason = Guess, "several tables fit the name and hold the values"
	case open:
		best.Standing, best.Reason = Guess, "another table that fits the name was not checked"
	case slices.ContainsFunc(lacking, func(r *rival) bool { return r.fit < best.fit || r.to != best.to && alike(r.to, best.to) }):
		best.Standing, best.Reason = Guess, "a table that fits as well lacks some of the values"
	default:
		best.Standing, best.Reason = best.judged()
	}
}

// judged is the standing of the one join left for its columns.
func (r *rival) judged() (Standing, string) {
	switch {
	case r.Compare == AsText:
		return Guess, "the values are written differently on the two sides"
	case r.Match.Share() < holds || float64(r.Match.ValuesFound) < nearly*float64(r.Match.Values):
		return Guess, "some values are missing on the other side"
	case r.Match.chance() > unlikely:
		return Guess, "so few values, or numbers this close together, match by chance"
	case r.from.original != nil:
		return Guess, "the table is a copy"
	}
	return Fact, "the name fits and the values are there"
}

// composites tests declared keys of several columns against a table that has all of them: each under the same name, or the key's own id under the name of its table.
func (f *finder) composites(ctx context.Context, from *table) [][]*rival {
	var out [][]*rival
	at := map[string]int{}
	for _, to := range f.tables {
		if len(to.Key) < 2 || to.original != nil || from.Schema != to.Schema {
			continue
		}
		for _, r := range pairUp(from, to) {
			f.match(ctx, r, AsIs)
			key := strings.Join(slices.Sorted(slices.Values(r.FromColumns)), "\x00")
			i, ok := at[key]
			if !ok {
				i = len(out)
				at[key] = i
				out = append(out, nil)
			}
			out[i] = append(out[i], r)
		}
	}
	for _, rs := range out {
		sorted(rs)
	}
	return out
}

func pairUp(from, to *table) []*rival {
	same := make([]string, len(to.Key))
	// part is the place of the key's own id
	part := -1
	var own column
	for i, name := range to.Key {
		k := to.column(name)
		if len(k.stem) == 0 || k.own && from == to {
			part, own = i, k
			continue
		}
		at := slices.IndexFunc(from.columns, func(c column) bool { return c.kind != other && c.kind == k.kind && slices.Equal(c.words, k.words) })
		if at < 0 {
			return nil
		}
		same[i] = from.columns[at].Name
	}
	if part < 0 {
		// A part of the key has to name the other table's rows and not the column's own: screen_no of screens
		for i, k := range to.Key {
			if to.column(k).own && !from.column(same[i]).own {
				return []*rival{newRival(from, to, same, to.Key, exact)}
			}
		}
		return nil
	}
	var out []*rival
	for _, c := range from.columns {
		if c.own || c.kind != own.kind || slices.Contains(same, c.Name) {
			continue
		}
		fit := to.fit(c.stem)
		if from == to && slices.Equal(c.stem, []string{"parent"}) {
			fit = exact
		}
		if fit != noFit {
			columns := slices.Clone(same)
			columns[part] = c.Name
			out = append(out, newRival(from, to, columns, to.Key, fit))
		}
	}
	return out
}
