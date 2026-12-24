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
	// twins are the pairs of schemas that are copies of one another.
	twins map[[2]string]bool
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
	f.twins = f.findTwins()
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
			all = append(all, f.tested(ctx, f.propose(t, c)))
		}
		for _, rs := range append(all, f.composites(ctx, t)...) {
			decide(rs)
			for _, r := range rs {
				out = append(out, r.Verdict)
			}
		}
	}
	return append(out, f.nameless(ctx, out)...)
}

// nameless looks for the tables of identifiers whose names tell none, such as a teacher_id that is of a user. The values settle it, since a uuid is found nowhere by chance: the tables most pointed to come first, and the first one that holds them is taken, unless another shares its uuids.
func (f *finder) nameless(ctx context.Context, found []Verdict) []Verdict {
	pointed := map[*Table]int{}
	for _, v := range found {
		if v.Standing == Fact || v.Standing == Guess {
			pointed[v.To]++
		}
	}
	type key struct {
		*table
		column string
	}
	var keys []key
	for _, t := range f.tables {
		for _, k := range t.columns {
			if k.kind == id && k.own && t.original == nil && !t.stale() {
				keys = append(keys, key{t, k.Name})
			}
		}
	}
	slices.SortStableFunc(keys, func(a, b key) int { return cmp.Compare(pointed[b.Table], pointed[a.Table]) })
	point := func(from *table, column string, to key) *rival {
		r := newRival(from, to.table, []string{column}, []string{to.column}, exact)
		r.nameless = true
		return r
	}
	// sharing are the keys that have a uuid in common with one, as accounts may with users
	shared := map[key][]key{}
	sharing := func(k key) []key {
		if _, ok := shared[k]; !ok {
			shared[k] = []key{}
			for _, o := range keys {
				if r := point(o.table, o.column, k); o.table != k.table && !f.twins[[2]string{o.Schema, k.Schema}] {
					if f.match(ctx, r); r.Match.RowsFound > 0 || r.Standing == NotChecked {
						shared[k] = append(shared[k], o)
					}
				}
			}
		}
		return shared[k]
	}
	var out []Verdict
	for _, t := range f.tables {
		for _, c := range t.columns {
			if c.kind != id || c.own || len(f.naming(c.stem)) > 0 {
				continue
			}
			// unknown are the rivals not checked, which are told of also when none of the others holds the values
			var found, unknown []*rival
			for _, k := range keys {
				if k.Schema != t.Schema {
					continue
				}
				r := point(t, c.Name, k)
				rs := f.tested(ctx, []*rival{r})
				if r.Standing == NotChecked {
					unknown = append(unknown, r)
				}
				if r.Match.Share() >= nearly {
					for _, o := range sharing(k) {
						rs = append(rs, f.tested(ctx, []*rival{point(t, c.Name, o)})...)
					}
					found = rs
					break
				}
			}
			found = append(found, unknown...)
			decide(found)
			for _, r := range found {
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
		return len(stem) <= len(t.thing) && !slices.ContainsFunc(f.naming(stem), func(o hit) bool { return o.Schema == t.Schema && o.fit == exact && o.table != t.original })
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

// findTwins gives the pairs of schemas that are copies of one another: at least two tables and half of the smaller have the same names.
func (f *finder) findTwins() map[[2]string]bool {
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

// stale reports whether a table's name says that it is not the one in use.
func (t *table) stale() bool {
	return slices.ContainsFunc(words(t.Name), func(w string) bool { return slices.Contains(staleWords, w) })
}

// original is the table that t is a copy of: one whose name is t's without a word at an end that says so, and that has the same columns.
func (f *finder) original(t *table) *table {
	for _, o := range f.tables {
		n := len(o.thing)
		if o.Schema != t.Schema || n == 0 || n >= len(t.thing) || !alike(t, o) {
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

// propose lists the tables a column may point at by its name and type, the best fit first and those of its own schema before others.
func (f *finder) propose(t *table, c column) []*rival {
	if c.kind == other || c.own {
		return nil
	}
	var out []*rival
	for _, to := range f.naming(c.stem) {
		if to.original != nil || to.stale() || f.twins[[2]string{t.Schema, to.Schema}] {
			continue
		}
		for _, k := range to.columns {
			if to.table == t && k.Name == c.Name || !k.own && !to.isKey(k.Name) || len(to.Key) > 1 && slices.Contains(to.Key, k.Name) || !comparable(c.kind, k.kind) {
				continue
			}
			r := newRival(t, to.table, []string{c.Name}, []string{k.Name}, to.fit)
			if c.kind != k.kind {
				r.Compare = AsText
			}
			out = append(out, r)
		}
	}
	return sorted(out)
}

func newRival(from, to *table, a, b []string, fit fit) *rival {
	return &rival{Verdict: Verdict{Join: Join{From: from.Table, To: to.Table, FromColumns: a, ToColumns: b}}, from: from, to: to, fit: fit}
}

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
				c.Compare = r.Compare
				f.match(ctx, c)
				out = append(out, c)
			}
		}
	}
	return out
}

func (f *finder) isUnique(ctx context.Context, r *rival) (unique, known bool) {
	t, name := r.to, r.ToColumns[0]
	if u, ok := t.unique[name]; ok || t.failed {
		return u, ok
	}
	// All columns of the table that anything may point at are counted at once
	var columns []string
	for _, c := range t.columns {
		if _, ok := t.unique[c.Name]; !ok && c.kind != other && c.own {
			columns = append(columns, c.Name)
		}
	}
	if f.spend(ctx, t) != nil {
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

func (f *finder) match(ctx context.Context, r *rival) {
	r.At = time.Now()
	if err := f.spend(ctx, r.from); err != nil {
		r.Standing, r.Reason = NotChecked, "not run within the limits"
		return
	}
	m, err := f.counter.Match(ctx, r.Join, r.Compare)
	switch {
	case err != nil:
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

// composites tests declared keys of several columns against a table that has all of them: each under the same name, or the key's own id under the name of its table.
func (f *finder) composites(ctx context.Context, from *table) [][]*rival {
	var out [][]*rival
	at := map[string]int{}
	for _, to := range f.tables {
		if len(to.Key) < 2 || to.original != nil || from.Schema != to.Schema {
			continue
		}
		for _, r := range pairUp(from, to) {
			f.match(ctx, r)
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
