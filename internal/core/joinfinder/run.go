package joinfinder

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

type finder struct {
	tables  []*table
	counter Counter
	line    Line
	wrong   func(Join) bool
	decided func(context.Context, []Verdict)
	// left is what is left of the statements of the run.
	statements, left, perTable int
	stopped                    bool
	try
	// named are the tables that each stem looked for names, and hits about how many they are in all.
	named map[string][]hit
	hits  int
	names index
	// twins are the pairs of schemas that are copies of one another, each by the number its names have in sameNames.
	twins     map[[2]int]bool
	sameNames map[string]int
}

// try is what becomes of the columns that are tried now.
type try struct {
	from *table
	// first means that nothing was asked before in this run, and fresh nothing for their table.
	first, fresh bool
	// failed are the errors of counts. short means that a limit stood in the way, and alone that these columns had used it up by themselves.
	failed       []error
	short, alone bool
}

type hit struct {
	*table
	fit fit
}

// table is a Table with what its names say.
type table struct {
	*Table
	// place is where it stands among the others.
	place   int
	columns []column
	thing   []string
	// tag is the word all of its columns begin with, which stands for the table elsewhere: cu in cu_id and cu_name, and in or_cu_id.
	tag string
	// asked is how many statements were run on its behalf, and unique what is known of its columns.
	asked  int
	unique map[string]bool
	failed error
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
	// nameless is set where the values alone chose To, so that any other table which holds them is as good.
	nameless bool
	// repeats is set when To's column is no key, though its name says so.
	repeats bool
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
	// A longer word is a thing of its own: order in order_id, order_score and order_comment
	shared = shared && len(out.columns[0].words[0]) <= 3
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
	if len(t.Key) == 1 && len(stem) > 0 && len(t.thing) > 0 {
		// The declared key may say more than the table: skip_serial and lorry_reg, for skips.skip_serial and lorries.reg
		k := t.column(t.Key[0]).stem
		if len(k) > 1 && k[0] == t.thing[len(t.thing)-1] && slices.Equal(stem, k) || len(k) > 0 && slices.Equal(stem, slices.Concat(t.thing, k)) {
			return exact
		}
	}
	return fits(stem, t.thing)
}

// sorts reports whether a column has one beside it that says which table each row means: item_type beside item_id.
func (t *table) sorts(name string) bool {
	stem := t.column(name).stem
	return len(stem) > 0 && slices.ContainsFunc(t.columns, func(c column) bool {
		n := len(c.stem) - 1
		return n > 0 && slices.Equal(c.stem[:n], stem) && slices.Contains(typeWords, c.stem[n])
	})
}

func (t *table) isKey(column string) bool { return len(t.Key) == 1 && t.Key[0] == column }

func (t *table) column(name string) column {
	return t.columns[slices.IndexFunc(t.columns, func(c column) bool { return c.Name == name })]
}

var errLimit = errors.New("the limit of statements is reached")

// spend takes one statement on behalf of a table.
func (f *finder) spend(ctx context.Context, t *table) error {
	switch {
	case ctx.Err() != nil || f.stopped:
		return errLimit
	case f.left == 0:
		f.alone = f.alone || f.first
		return errLimit
	case t.asked >= f.perTable:
		f.alone = f.alone || f.fresh && t == f.from
		return errLimit
	}
	f.left--
	t.asked++
	return nil
}

// setUp learns from all the names together what one table's do not say. Like inLine it may take long for thousands of wide tables, so it ends with the context and leaves it to run to count nothing then.
func (f *finder) setUp(ctx context.Context) {
	f.names = indexed(f.tables)
	f.findTwins(ctx)
	for _, t := range f.tables {
		if ctx.Err() != nil {
			return
		}
		t.original = f.original(t)
		for i := range t.columns {
			t.columns[i].own = f.own(t, t.columns[i].stem)
		}
	}
}

// over reports whether nothing can be counted any more in this run.
func (f *finder) over(ctx context.Context) bool { return ctx.Err() != nil || f.stopped || f.left == 0 }

func (f *finder) run(ctx context.Context) []Verdict {
	f.setUp(ctx)
	var out []Verdict
	left := f.statements / aside
	line := f.inLine(ctx)
	// It grows by those that are put off
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c.nameless && c.due != Lapses && left <= 0 {
			c.nameless = false
			line = append(line, c)
			continue
		}
		before := f.left
		// Of those it has not come to only a caller without a line hears
		if ctx.Err() != nil || f.line != nil && f.over(ctx) {
			break
		}
		f.try = try{from: c.from, first: f.left == f.statements, fresh: c.from.asked == 0}
		rs := c.test(ctx, out)
		decide(rs)
		for _, r := range rs {
			out = append(out, r.Verdict)
		}
		// Columns that need more than a limit allows would come no further the next time
		if f.line != nil && (len(f.failed) > 0 || !f.short || f.alone) {
			f.line.Tried(c.from.Table, c.columns, errors.Join(f.failed...))
		}
		if f.decided != nil {
			f.decided(ctx, out)
		}
		if c.nameless {
			left -= before - f.left
		}
	}
	return out
}

// candidate is some columns of a table that may refer to others, and test counts whether they do.
type candidate struct {
	from    *table
	columns []string
	last    time.Time
	due     Due
	// nameless means that the names tell no table.
	nameless bool
	test     func(ctx context.Context, before []Verdict) []*rival
}

// inLine lists what is due, what lapses before the rest, the longest ago first and otherwise in the order of the tables, with the columns whose names tell no table at the end.
func (f *finder) inLine(ctx context.Context) []candidate {
	var out []candidate
	add := func(from *table, columns []string, nameless bool, test func(context.Context, []Verdict) []*rival) {
		c := candidate{from: from, columns: columns, nameless: nameless, test: test}
		if f.line != nil {
			if c.last, c.due = f.line.Turn(from.Table, columns); c.due == NotDue {
				return
			}
		}
		out = append(out, c)
	}
	for _, t := range f.tables {
		if ctx.Err() != nil {
			return nil
		}
		for _, c := range t.columns {
			if len(f.propose(t, c, true)) > 0 {
				// They are named again when it comes to it, as all of them together may be millions
				add(t, []string{c.Name}, false, func(ctx context.Context, _ []Verdict) []*rival { return f.tested(ctx, f.propose(t, c, false)) })
			}
		}
		for _, rs := range f.composites(t) {
			add(t, rs[0].FromColumns, false, func(ctx context.Context, _ []Verdict) []*rival {
				for _, r := range rs {
					f.match(ctx, r)
				}
				return rs
			})
		}
	}
	nameless := &nameless{finder: f, shared: map[idKey][]idKey{}}
	for _, t := range f.tables {
		if ctx.Err() != nil {
			return nil
		}
		for _, c := range t.columns {
			if c.kind == id && !c.own && len(f.naming(c.stem)) == 0 {
				add(t, []string{c.Name}, true, func(ctx context.Context, before []Verdict) []*rival { return nameless.tested(ctx, t, c, before) })
			}
		}
	}
	slices.SortStableFunc(out, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.due/Lapses, a.due/Lapses), a.last.Compare(b.last))
	})
	return out
}

// nameless looks for the tables of identifiers whose names tell none, such as a teacher_id that is of a user. The values settle it, since a uuid is found nowhere by chance: the tables most pointed to come first, and the first one that holds them is taken, unless another shares its uuids.
type nameless struct {
	*finder
	keys []idKey
	// shared are the keys that have a uuid in common with one, as accounts may with users.
	shared map[idKey][]idKey
}

// idKey is the column of a table that holds its own uuids.
type idKey struct {
	*table
	column string
}

func (n *nameless) keysNow(ctx context.Context, before []Verdict) []idKey {
	if n.keys != nil {
		return n.keys
	}
	pointed, named := map[*Table]int{}, map[*Table]int{}
	for _, v := range before {
		if v.Standing == Fact || v.Standing == Guess {
			pointed[v.To]++
		}
	}
	for _, t := range n.tables {
		if ctx.Err() != nil {
			return nil
		}
		for _, c := range t.columns {
			if c.kind == id && !c.own {
				for _, to := range n.naming(c.stem) {
					named[to.Table]++
				}
			}
		}
		for _, k := range t.columns {
			if k.kind == id && k.own && t.original == nil && !t.stale() {
				n.keys = append(n.keys, idKey{t, k.Name})
			}
		}
	}
	slices.SortStableFunc(n.keys, func(a, b idKey) int {
		return cmp.Or(cmp.Compare(pointed[b.Table], pointed[a.Table]), cmp.Compare(named[b.Table], named[a.Table]))
	})
	return n.keys
}

func point(from *table, column string, to idKey) *rival {
	r := newRival(from, to.table, []string{column}, []string{to.column}, exact)
	r.nameless = true
	return r
}

// sharing are the keys that have a uuid in common with one. Where there are too many to ask it is one of them, which nobody knows to have none.
func (n *nameless) sharing(ctx context.Context, k idKey) (out []idKey, known bool) {
	if out, ok := n.shared[k]; ok {
		return out, true
	}
	others := slices.DeleteFunc(slices.Clone(n.keys), func(o idKey) bool { return o.table == k.table || o.Database != k.Database || n.areTwins(o.Schema, k.Schema) })
	if len(others) > maxSharing {
		return others[:1], false
	}
	for _, o := range others {
		// One that is not known says as much as all that are not
		if n.over(ctx) && len(out) > 0 {
			break
		}
		r := point(o.table, o.column, k)
		if n.match(ctx, r); r.Match.RowsFound > 0 || r.Standing == NotChecked {
			out = append(out, o)
		}
	}
	n.shared[k] = out
	return out, true
}

func (n *nameless) tested(ctx context.Context, t *table, c column, before []Verdict) []*rival {
	// unknown are the rivals not checked, which are told of also when none of the others holds the values
	var found, unknown []*rival
	for _, k := range n.keysNow(ctx, before) {
		if k.Schema != t.Schema {
			continue
		}
		r := point(t, c.Name, k)
		if n.isWrong(r) {
			continue
		}
		rs := n.finder.tested(ctx, []*rival{r})
		if r.Standing == NotChecked {
			unknown = append(unknown, r)
			// Every other one would be as unknown, and there may be thousands for each of thousands of columns
			if n.over(ctx) || t.asked >= n.perTable {
				break
			}
		}
		if r.Match.Share() >= nearly {
			others, known := n.sharing(ctx, k)
			for _, o := range others {
				r := point(t, c.Name, o)
				if !known {
					r.Standing, r.Reason = NotChecked, "too many tables to ask whether another has the same uuids"
					rs = append(rs, r)
					continue
				}
				if n.isWrong(r) {
					continue
				}
				rs = append(rs, n.finder.tested(ctx, []*rival{r})...)
			}
			found = rs
			break
		}
	}
	return append(found, unknown...)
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
		return len(stem) <= len(t.thing) && !slices.ContainsFunc(f.naming(stem), func(o hit) bool { return o.Schema == t.Schema && o.fit == exact && o.table != t.original })
	default:
		return false
	}
}

// index finds the tables that a stem may name, so that not every one has to be tried for every column.
type index struct {
	// by are the places of tables by the last word of what they are, and also by all of it, by their tag and by what their key says.
	by, whole, tag, key map[string][]int
	// lasts are those last words by the letter they begin with.
	lasts map[byte][]string
}

func indexed(tables []*table) index {
	x := index{by: map[string][]int{}, whole: map[string][]int{}, tag: map[string][]int{}, key: map[string][]int{}, lasts: map[byte][]string{}}
	for i, t := range tables {
		if t.tag != "" {
			x.tag[singular(t.tag)] = append(x.tag[singular(t.tag)], i)
		}
		if len(t.thing) == 0 {
			continue
		}
		if len(t.Key) == 1 {
			k := t.column(t.Key[0]).stem
			for _, stem := range [][]string{k, slices.Concat(t.thing, k)} {
				said := strings.Join(stem, " ")
				x.key[said] = append(x.key[said], i)
			}
		}
		last, whole := t.thing[len(t.thing)-1], strings.Join(t.thing, "")
		if x.by[last] == nil {
			x.lasts[last[0]] = append(x.lasts[last[0]], last)
		}
		x.by[last] = append(x.by[last], i)
		x.whole[whole] = append(x.whole[whole], i)
	}
	return x
}

// maxHits is about how many hits are kept so as not to look them up again.
const maxHits = 1 << 20

// naming lists the tables that a stem names.
func (f *finder) naming(stem []string) []hit {
	if len(stem) == 0 {
		return nil
	}
	key := strings.Join(stem, " ")
	out, ok := f.named[key]
	if !ok {
		last := stem[len(stem)-1]
		at := slices.Concat(f.names.by[last], f.names.whole[strings.Join(stem, "")], f.names.tag[key], f.names.key[key])
		for _, w := range f.names.lasts[last[0]] {
			if shortFor(last, w) {
				at = append(at, f.names.by[w]...)
			}
		}
		slices.Sort(at)
		for _, i := range slices.Compact(at) {
			if fit := f.tables[i].fit(stem); fit != noFit {
				out = append(out, hit{f.tables[i], fit})
			}
		}
		// Thousands of tables of one name have as many hits for each stem that ends in it
		if f.hits += len(out) + 1; f.hits > maxHits {
			clear(f.named)
			f.hits = len(out) + 1
		}
		f.named[key] = out
	}
	return out
}

// findTwins finds the pairs of schemas that are copies of one another: at least two tables and half of the smaller have the same names.
func (f *finder) findTwins(ctx context.Context) {
	names := map[string]map[string]bool{}
	for _, t := range f.tables {
		if names[t.Schema] == nil {
			names[t.Schema] = map[string]bool{}
		}
		names[t.Schema][strings.ToLower(t.Name)] = true
	}
	// Hundreds of schemas may each have the same tables, one for every tenant, and are compared once
	f.twins, f.sameNames = map[[2]int]bool{}, map[string]int{}
	numbers := map[string]int{}
	var sets []map[string]bool
	for schema, of := range names {
		all := strings.Join(slices.Sorted(maps.Keys(of)), "\x00")
		if _, ok := numbers[all]; !ok {
			numbers[all] = len(sets)
			sets = append(sets, of)
		}
		f.sameNames[schema] = numbers[all]
	}
	for a, as := range sets {
		if ctx.Err() != nil {
			return
		}
		for b, bs := range sets {
			if len(as) < 2 || len(bs) < 2 {
				continue
			}
			both := 0
			for n := range as {
				if bs[n] {
					both++
				}
			}
			if both >= 2 && 2*both >= min(len(as), len(bs)) {
				f.twins[[2]int{a, b}] = true
			}
		}
	}
}

func (f *finder) areTwins(a, b string) bool {
	return a != b && f.twins[[2]int{f.sameNames[a], f.sameNames[b]}]
}

// stale reports whether a table's name says that it is not the one in use.
func (t *table) stale() bool {
	return slices.ContainsFunc(words(t.Name), func(w string) bool { return slices.Contains(staleWords, w) })
}

// original is the table that t is a copy of: one whose name is t's without a word at an end that says so, and that has the same columns.
func (f *finder) original(t *table) *table {
	var at []int
	for n := 1; n < len(t.thing); n++ {
		front, back := t.thing[:n], t.thing[len(t.thing)-n:]
		if ofCopy(t.thing[n:]) {
			at = append(at, f.names.whole[strings.Join(front, "")]...)
		}
		if ofCopy(t.thing[:len(t.thing)-n]) {
			at = append(at, f.names.whole[strings.Join(back, "")]...)
		}
	}
	slices.Sort(at)
	for _, i := range slices.Compact(at) {
		o := f.tables[i]
		n := len(o.thing)
		if o.Schema != t.Schema || n >= len(t.thing) || !alike(t, o) {
			continue
		}
		if slices.Equal(o.thing, t.thing[:n]) && ofCopy(t.thing[n:]) || slices.Equal(o.thing, t.thing[len(t.thing)-n:]) && ofCopy(t.thing[:len(t.thing)-n]) {
			return o
		}
	}
	return nil
}

func ofCopy(ws []string) bool {
	return slices.ContainsFunc(ws, func(w string) bool {
		return w[0] >= '0' && w[0] <= '9' || slices.Contains(staleWords, w) || slices.Contains(copyWords, w)
	})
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

// propose lists the tables a column may point at by its name and type, the best fit first and those of its own schema before others. any gives no more than one.
func (f *finder) propose(t *table, c column, any bool) []*rival {
	if c.kind == other || c.own {
		return nil
	}
	var out []*rival
	for _, to := range f.naming(c.stem) {
		if to.original != nil || to.stale() || f.areTwins(t.Schema, to.Schema) {
			continue
		}
		for _, k := range to.columns {
			if to.table == t && k.Name == c.Name || !k.own && !to.isKey(k.Name) || len(to.Key) > 1 && slices.Contains(to.Key, k.Name) || !comparable(c.kind, k.kind) {
				continue
			}
			r := newRival(t, to.table, []string{c.Name}, []string{k.Name}, to.fit)
			if f.isWrong(r) {
				continue
			}
			if c.kind != k.kind {
				r.Compare = AsText
			}
			if out = append(out, r); any {
				return out
			}
		}
	}
	return f.best(out)
}

// best are the first of some rivals by how well they fit and one more than may be counted, which then stands for the rest.
func (f *finder) best(rs []*rival) []*rival {
	if rs = sorted(rs); len(rs) > f.perTable+1 {
		return slices.Clone(rs[:f.perTable+1])
	}
	return rs
}

func newRival(from, to *table, a, b []string, fit fit) *rival {
	return &rival{Verdict: Verdict{Join: Join{From: from.Table, To: to.Table, FromColumns: a, ToColumns: b}}, from: from, to: to, fit: fit}
}

func (f *finder) isWrong(r *rival) bool { return f.wrong != nil && f.wrong(r.Join) }

// away is 1 for a table in another schema.
func away(r *rival) int { return len(slices.Compact([]string{r.from.Schema, r.to.Schema})) - 1 }

// ending is 1 where the two columns end in different words: employee_id and employee_key.
func ending(r *rival) int {
	a, b := r.from.column(r.FromColumns[0]).words, r.to.column(r.ToColumns[0]).words
	if len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		return 0
	}
	return 1
}

func sorted(rs []*rival) []*rival {
	slices.SortStableFunc(rs, func(a, b *rival) int {
		return cmp.Or(cmp.Compare(away(a), away(b)), cmp.Compare(a.fit, b.fit), cmp.Compare(a.Compare, b.Compare), cmp.Compare(ending(a), ending(b)))
	})
	return rs
}

// tested counts the rivals for one column, first whether the other column has one row for each value where no key says so, and after them the copies of their tables, which may be what is in use.
func (f *finder) tested(ctx context.Context, rs []*rival) []*rival {
	var out []*rival
	// same are the tables with a unique column of the same type, whose other columns are not looked at
	same := map[*table]bool{}
	for _, r := range rs {
		if r.Compare == AsText && same[r.to] {
			continue
		}
		out = append(out, r)
		switch unique, known := f.isUnique(ctx, r); {
		case !known:
			r.Standing, r.Reason = NotChecked, "not known whether the other column is unique"
		case !unique:
			r.repeats, r.Standing, r.Reason = true, Dropped, "the other column repeats values or lacks some"
		default:
			same[r.to] = r.Compare == AsIs
			f.match(ctx, r)
		}
	}
	for _, r := range out {
		if r.Match.Share() < nearly {
			continue
		}
		for _, t := range f.tables {
			if t.original == r.to && typeOf(t.Table, r.ToColumns[0]) == typeOf(r.To, r.ToColumns[0]) && t != r.from {
				c := newRival(r.from, t, r.FromColumns, r.ToColumns, r.fit)
				if c.Compare = r.Compare; f.isWrong(c) {
					continue
				}
				f.match(ctx, c)
				out = append(out, c)
			}
		}
	}
	return out
}

func (f *finder) isUnique(ctx context.Context, r *rival) (unique, known bool) {
	t, name := r.to, r.ToColumns[0]
	if u, ok := t.unique[name]; ok || t.failed != nil {
		if !ok {
			f.fail(t.failed)
		}
		return u, ok
	}
	// All columns of the table that anything may point at are counted at once
	var columns []string
	for _, c := range t.columns {
		if _, ok := t.unique[c.Name]; !ok && c.kind != other && c.own {
			columns = append(columns, c.Name)
		}
	}
	if err := f.spend(ctx, t); err != nil {
		f.fail(err)
		return false, false
	}
	rows, held, err := f.counter.Hold(ctx, t.Table, columns)
	if err == nil && len(held) != len(columns) {
		err = errors.New("the counts are not those of the columns")
	}
	if err != nil {
		t.failed = err
		f.fail(err)
		return false, false
	}
	for i, h := range held {
		t.unique[columns[i]] = rows > 0 && h.Filled == rows && h.Distinct == rows
	}
	return t.unique[name], true
}

// fail notes why a count was not made.
func (f *finder) fail(err error) {
	switch {
	case errors.Is(err, ErrStop):
		f.stopped, f.short = true, true
	case errors.Is(err, errLimit):
		f.short = true
	case !errors.Is(err, ErrMayNot):
		f.failed = append(f.failed, err)
	}
}

func (f *finder) match(ctx context.Context, r *rival) {
	r.At = time.Now()
	if err := f.spend(ctx, r.from); err != nil {
		f.fail(err)
		r.Standing, r.Reason = NotChecked, "not run within the limits"
		return
	}
	m, err := f.counter.Match(ctx, r.Join, r.Compare)
	switch {
	case err != nil:
		f.fail(err)
		r.Standing, r.Reason = NotChecked, "the count failed"
	case m.Rows == 0:
		r.Standing, r.Reason = NotChecked, "no values to look for"
	default:
		r.Match = m
	}
}

// decide gives every rival for the same columns its standing. At most one is a fact or a guess.
func decide(rs []*rival) {
	var held, lacking, copies []*rival
	open := false
	for _, r := range rs {
		switch {
		case r.Standing == NotChecked:
			open = true
		case r.to.original != nil:
			copies = append(copies, r)
			r.Standing, r.Reason = Dropped, "the table is a copy of another"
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
	best, several := held[0], false
	for _, r := range held[1:] {
		several = several || r.nameless || r.fit < best.fit || r.Match.RowsFound > best.Match.RowsFound || r.to.Schema == best.to.Schema || best.to.Schema != best.from.Schema
	}
	for _, r := range held {
		r.Doubts = r.doubts()
		if several || r != best {
			r.Doubts = append(r.Doubts, SeveralFit)
		}
		if open {
			r.Doubts = append(r.Doubts, RivalNotChecked)
		}
		if slices.ContainsFunc(lacking, func(o *rival) bool {
			return o.fit < r.fit || o.to != r.to && (o.Match.Share() > 0.5 || r.Match.chance() > unlikely) || o.repeats && o.fit == r.fit && (o.to != r.to || ending(o) < ending(r))
		}) {
			r.Doubts = append(r.Doubts, RivalLacks)
		}
		if slices.ContainsFunc(copies, func(o *rival) bool { return o.to.original == r.to && o.Match.RowsFound > r.Match.RowsFound }) {
			r.Doubts = append(r.Doubts, CopyHoldsMore)
		}
		switch {
		case r != best:
			r.Standing, r.Reason = Dropped, "another table fits as well or better"
		case len(r.Doubts) > 0:
			r.Standing, r.Reason = Guess, string(r.Doubts[0])
		default:
			r.Standing, r.Reason = Fact, "the name fits and the values are there"
		}
	}
}

// doubts are those about a join that holds, whatever else its columns may point at.
func (r *rival) doubts() []Doubt {
	var out []Doubt
	if r.Match.Share() < holds {
		out = append(out, SomeMissing)
	}
	if r.from.sorts(r.FromColumns[0]) && (r.Match.RowsFound < r.Match.Rows || r.Match.chance() > unlikely) {
		out = append(out, TypeBeside)
	}
	if r.Compare == AsText {
		out = append(out, OtherType)
	}
	if r.Match.chance() > unlikely && (r.fit != exact || !r.Match.follows()) || r.Match.ValuesFound < few || r.fit != exact && r.Match.ValuesFound < more {
		out = append(out, ByChance)
	}
	if r.from.original != nil {
		out = append(out, FromCopy)
	}
	return out
}

// composites pairs declared keys of several columns with a table that has all of them: each under the same name, or the key's own id under the name of its table.
func (f *finder) composites(from *table) [][]*rival {
	var out [][]*rival
	at := map[string]int{}
	// One of the columns has to name the other table
	named := map[*table]bool{}
	var tos []*table
	for _, c := range from.columns {
		for _, to := range f.naming(c.stem) {
			if len(to.Key) > 1 && to.original == nil && from.Schema == to.Schema && !named[to.table] {
				named[to.table] = true
				tos = append(tos, to.table)
			}
		}
	}
	slices.SortFunc(tos, func(a, b *table) int { return cmp.Compare(a.place, b.place) })
	for _, to := range tos {
		for _, r := range pairUp(from, to) {
			if f.isWrong(r) {
				continue
			}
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
	for i, rs := range out {
		out[i] = f.best(rs)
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
			if part >= 0 {
				return nil
			}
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
			if to.fit(to.column(k).stem) == exact && !from.column(same[i]).own {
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
		if fit := to.fit(c.stem); fit != noFit {
			columns := slices.Clone(same)
			columns[part] = c.Name
			out = append(out, newRival(from, to, columns, to.Key, fit))
		}
	}
	return out
}
