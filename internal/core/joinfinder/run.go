package joinfinder

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

type answer int

const (
	unknown answer = iota
	yes
	no
)

type finder struct {
	tables   []*Table
	counter  Counter
	left     int
	perTable int
	asked    map[*Table]int
	unique   map[*Table]map[string]answer
	copyOf   map[*Table]*Table
}

// rival is one table a column may point at.
type rival struct {
	Verdict
	fit fit
}

var errLimit = errors.New("the limit of statements is reached")

// spend takes one statement on behalf of a table.
func (f *finder) spend(ctx context.Context, t *Table) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.left == 0 || f.asked[t] >= f.perTable {
		return errLimit
	}
	f.left--
	f.asked[t]++
	return nil
}

func (f *finder) run(ctx context.Context) []Verdict {
	for _, t := range f.tables {
		f.copyOf[t] = f.original(t)
	}
	var columns [][]*rival
	for _, t := range f.tables {
		for _, c := range t.Columns {
			if rs := f.proposed(t, c); len(rs) > 0 {
				columns = append(columns, rs)
			}
		}
	}
	for i, rs := range columns {
		columns[i] = f.targets(ctx, rs)
		for _, r := range columns[i] {
			f.count(ctx, r)
		}
	}
	var out []Verdict
	columns = append(columns, f.composites(ctx)...)
	for _, rs := range columns {
		f.decide(rs, columns)
		for _, r := range rs {
			out = append(out, r.Verdict)
		}
	}
	return out
}

// proposed lists the tables a column may point at by its name and type, the best fit first.
func (f *finder) proposed(t *Table, c Column) []*rival {
	stem, _ := meant(c.Name)
	if len(stem) == 0 || kindOf(c.Type) == other || f.own(t, c.Name) {
		return nil
	}
	whole := words(c.Name)
	var out []*rival
	for _, to := range f.tables {
		if f.copyOf[to] != nil || !f.reachable(t, to) {
			continue
		}
		entity := fits(stem, thing(to.Name))
		if to == t && slices.Equal(stem, []string{"parent"}) {
			entity = exact
		}
		for _, k := range to.Columns {
			if to == t && k.Name == c.Name || !comparable(c.Type, k.Type) || differ(c.Type, k.Type) && len(to.Key) == 1 && k.Name != to.Key[0] && !differ(c.Type, typeOf(to, to.Key[0])) || len(to.Key) > 1 && slices.Contains(to.Key, k.Name) {
				continue
			}
			fit := entity
			if !f.own(to, k.Name) && !isKey(to, k.Name) {
				fit = noFit
			}
			// patient_nhs_number and nhs_number in patients
			if _, keyed := meant(k.Name); keyed && slices.Equal(whole, append(thing(to.Name), words(k.Name)...)) {
				fit = exact
			}
			if fit == noFit && to != t && slices.Equal(words(c.Name), words(k.Name)) {
				fit = sameName
			}
			if fit != noFit {
				out = append(out, &rival{Verdict: Verdict{Join: Join{From: t, To: to, FromColumns: []string{c.Name}, ToColumns: []string{k.Name}}}, fit: fit})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *rival) int { return cmp.Compare(a.fit, b.fit) })
	return out
}

// own reports whether a column names the rows of its own table: id, or customer_id in customers. In ticket_label a label_id does not when there is a table label.
func (f *finder) own(t *Table, column string) bool {
	stem, _ := meant(column)
	if len(stem) == 0 {
		return true
	}
	name := thing(t.Name)
	switch fits(stem, name) {
	case exact:
		return true
	case partly, short:
		return len(stem) <= len(name) && !slices.ContainsFunc(f.tables, func(o *Table) bool { return o.Schema == t.Schema && fits(stem, thing(o.Name)) == exact })
	default:
		return false
	}
}

func isKey(t *Table, column string) bool { return len(t.Key) == 1 && t.Key[0] == column }

// reachable keeps joins inside one copy of a schema.
func (f *finder) reachable(from, to *Table) bool {
	return from.Schema == to.Schema || !f.twins(from.Schema, to.Schema)
}

// twins reports whether two schemas are copies of one another: at least two tables and half of the smaller have the same names.
func (f *finder) twins(a, b string) bool {
	names := map[string]bool{}
	var na, nb, both int
	for _, t := range f.tables {
		if t.Schema == a {
			names[strings.ToLower(t.Name)] = true
			na++
		}
	}
	for _, t := range f.tables {
		if t.Schema == b {
			nb++
			if names[strings.ToLower(t.Name)] {
				both++
			}
		}
	}
	return both >= 2 && 2*both >= min(na, nb)
}

// original is the table that t is a copy of: one whose name is t's without some words at an end, and that has most of its columns.
func (f *finder) original(t *Table) *Table {
	name := thing(t.Name)
	for _, o := range f.tables {
		if o == t || o.Schema != t.Schema {
			continue
		}
		n := thing(o.Name)
		if len(n) == 0 || len(n) >= len(name) || !slices.Equal(n, name[:len(n)]) && !slices.Equal(n, name[len(name)-len(n):]) {
			continue
		}
		same := 0
		for _, c := range t.Columns {
			if slices.ContainsFunc(o.Columns, func(k Column) bool { return strings.EqualFold(k.Name, c.Name) }) {
				same++
			}
		}
		if same >= 2 && 5*same >= 4*min(len(t.Columns), len(o.Columns)) {
			return o
		}
	}
	return nil
}

// targets keeps the rivals whose column has one row for each value, and counts that where no key says so.
func (f *finder) targets(ctx context.Context, rs []*rival) []*rival {
	var out []*rival
	for _, r := range rs {
		// A table named for the thing settles it, so tables that only share the column's name are not looked at
		if r.fit == sameName && len(out) > 0 && out[0].fit < loosely && out[0].Standing == "" {
			break
		}
		switch f.isUnique(ctx, r.From, r.To, r.ToColumns[0]) {
		case yes:
			out = append(out, r)
		case unknown:
			r.Standing, r.Reason = NotChecked, "not known whether the other column is unique"
			out = append(out, r)
		case no:
		}
	}
	for i, r := range out {
		if i >= maxRivals && r.Standing == "" {
			r.Standing, r.Reason = NotChecked, "too many tables fit the name"
		}
	}
	return out
}

func (f *finder) isUnique(ctx context.Context, from, t *Table, column string) answer {
	if isKey(t, column) {
		return yes
	}
	if a, ok := f.unique[t][column]; ok {
		return a
	}
	// All columns of the table that anything may point at are counted at once
	var columns []string
	for _, c := range t.Columns {
		if kindOf(c.Type) != other && !slices.Contains(t.Key, c.Name) && f.wanted(t, c) {
			columns = append(columns, c.Name)
		}
	}
	f.unique[t] = map[string]answer{column: unknown}
	for _, c := range columns {
		f.unique[t][c] = unknown
	}
	if f.spend(ctx, from) != nil {
		return unknown
	}
	rows, held, err := f.counter.Hold(ctx, t, columns)
	if err != nil || len(held) != len(columns) {
		return unknown
	}
	for i, h := range held {
		f.unique[t][columns[i]] = no
		if rows > 0 && h.Filled == rows && h.Distinct == rows {
			f.unique[t][columns[i]] = yes
		}
	}
	return f.unique[t][column]
}

func (f *finder) wanted(t *Table, c Column) bool {
	if f.own(t, c.Name) {
		return true
	}
	for _, o := range f.tables {
		for _, k := range o.Columns {
			if o != t && slices.Equal(words(k.Name), words(c.Name)) {
				return true
			}
		}
	}
	return false
}

// count tests one join.
func (f *finder) count(ctx context.Context, r *rival) {
	if r.Standing != "" {
		return
	}
	how := AsIs
	if differs(r.Join) {
		how = AsText
	}
	f.match(ctx, r, how)
	if r.Standing == "" && how == AsIs && r.fit < loosely && r.Match.Share() < 0.5 && r.Match.Rows > 0 && kindOf(typeOf(r.From, r.FromColumns[0])) == text {
		f.match(ctx, r, AsText)
	}
}

func (f *finder) match(ctx context.Context, r *rival, how Compare) {
	r.At = time.Now()
	if err := f.spend(ctx, r.From); err != nil {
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

// decide gives every rival for one column its standing. At most one is a fact or a guess.
func (f *finder) decide(rs []*rival, all [][]*rival) {
	var held []*rival
	open := false
	for _, r := range rs {
		switch {
		case r.Standing == NotChecked:
			open = true
		case r.Match.Share() < nearly:
			r.Standing, r.Reason = Dropped, "values are missing on the other side"
		default:
			held = append(held, r)
		}
	}
	if len(held) == 0 {
		return
	}
	best, alone := f.best(held, all)
	for _, r := range held {
		if r != best {
			r.Standing, r.Reason = Dropped, "another table fits better"
		}
	}
	best.Standing = Guess
	switch {
	case !alone:
		best.Reason = "several tables fit the name and hold the values"
	case open:
		best.Reason = "another table that fits the name was not checked"
	case slices.ContainsFunc(rs, func(r *rival) bool { return r.Standing == Dropped && r.fit < min(best.fit, sameName) && !slices.Contains(held, r) }):
		best.Reason = "the table that fits the name best lacks some of the values"
	default:
		best.Standing, best.Reason = f.standing(best)
	}
}

// standing judges the one join left for a column or a set of columns.
func (f *finder) standing(r *rival) (Standing, string) {
	switch {
	case r.Compare == AsText:
		return Guess, "the values are written differently on the two sides"
	case r.Match.Share() < holds:
		return Guess, "some values are missing on the other side"
	case r.Match.chance() > unlikely:
		return Guess, "numbers this close together match by chance"
	case f.copyOf[r.From] != nil:
		return Guess, "the table is a copy"
	case r.fit == sameName && f.stranger(r):
		return Guess, "the name means a thing that the other table is not named for"
	case r.Match.Values < few && f.elsewhere(r):
		return Guess, "too few values for a table that is named for something else"
	}
	return Fact, "the name fits and the values are there"
}

// stranger reports whether columns that share only their names with the other table's name a thing which that table is not: customer_id in customer_settings. A bare code such as sku names itself.
func (f *finder) stranger(r *rival) bool {
	if len(r.ToColumns) > 1 {
		return !slices.ContainsFunc(r.ToColumns, func(c string) bool { return f.own(r.To, c) })
	}
	_, keyed := meant(r.FromColumns[0])
	return keyed
}

// elsewhere reports whether the other table's name says that it is about something other than what the column's table is about: ticket_statuses for the status of an order.
func (f *finder) elsewhere(r *rival) bool {
	if r.fit == loosely {
		return true
	}
	name, from := thing(r.To.Name), thing(r.From.Name)
	stem, _ := meant(r.FromColumns[len(r.FromColumns)-1])
	if r.fit == exact || len(name) <= len(stem) {
		return false
	}
	about := name[:len(name)-len(stem)]
	return !contains(from, about) && slices.ContainsFunc(f.tables, func(t *Table) bool { return slices.Equal(thing(t.Name), about) })
}

func contains(all, some []string) bool {
	return !slices.ContainsFunc(some, func(w string) bool { return !slices.Contains(all, w) })
}

// best picks among joins of one column that all hold, and reports whether something sets it apart from the rest.
func (f *finder) best(held []*rival, all [][]*rival) (*rival, bool) {
	if held[0].fit != sameName {
		held = slices.DeleteFunc(slices.Clone(held), func(r *rival) bool { return r.fit == sameName })
	}
	if slices.ContainsFunc(held, func(r *rival) bool { return r.From.Schema == r.To.Schema }) {
		held = slices.DeleteFunc(slices.Clone(held), func(r *rival) bool { return r.From.Schema != r.To.Schema })
	}
	if len(held) == 1 {
		return held[0], true
	}
	// The parent is the one whose values hold those of the others and not the other way round
	for _, r := range held {
		if !slices.ContainsFunc(held, func(o *rival) bool { return o != r && (!within(all, o, r) || within(all, r, o)) }) {
			return r, true
		}
	}
	return held[0], false
}

// within reports whether a's target column was counted to hold only values of b's.
func within(all [][]*rival, a, b *rival) bool {
	for _, rs := range all {
		for _, r := range rs {
			if r.From == a.To && slices.Equal(r.FromColumns, a.ToColumns) && r.To == b.To && slices.Equal(r.ToColumns, b.ToColumns) {
				return r.Match.Share() >= holds
			}
		}
	}
	return false
}

// composites tests declared keys of several columns against tables that have all of them: each under the same name, or the key's own id under the name of its table. Rivals are those for the same columns.
func (f *finder) composites(ctx context.Context) [][]*rival {
	var out [][]*rival
	for _, from := range f.tables {
		at := map[string]int{}
		for _, to := range f.tables {
			if len(to.Key) < 2 || f.copyOf[to] != nil || from.Schema != to.Schema {
				continue
			}
			for _, r := range f.pairUp(from, to) {
				f.match(ctx, r, AsIs)
				columns := slices.Sorted(slices.Values(r.FromColumns))
				key := strings.Join(columns, "\x00")
				if i, ok := at[key]; ok {
					out[i] = append(out[i], r)
					continue
				}
				at[key] = len(out)
				out = append(out, []*rival{r})
			}
		}
	}
	for _, rs := range out {
		slices.SortStableFunc(rs, func(a, b *rival) int { return cmp.Compare(a.fit, b.fit) })
	}
	return out
}

func (f *finder) pairUp(from, to *Table) []*rival {
	// options are the columns of from that may stand for each part of the key
	var same []string
	part := -1
	for i, k := range to.Key {
		stem, _ := meant(k)
		at := slices.IndexFunc(from.Columns, func(c Column) bool { return slices.Equal(words(c.Name), words(k)) && !differ(c.Type, typeOf(to, k)) })
		if len(stem) == 0 || from == to {
			if len(stem) == 0 || f.own(to, k) {
				part = i
				at = -1
			}
		}
		if at < 0 && part != i {
			return nil
		}
		if at >= 0 {
			same = append(same, from.Columns[at].Name)
		} else {
			same = append(same, "")
		}
	}
	join := func(columns []string, fit fit) *rival {
		return &rival{Verdict: Verdict{Join: Join{From: from, To: to, FromColumns: columns, ToColumns: to.Key}}, fit: fit}
	}
	if part < 0 {
		if from == to || len(from.Key) == len(to.Key) && !slices.ContainsFunc(same, func(c string) bool { return !slices.Contains(from.Key, c) }) {
			return nil
		}
		return []*rival{join(same, sameName)}
	}
	var out []*rival
	for _, c := range from.Columns {
		stem, _ := meant(c.Name)
		if len(stem) == 0 || slices.Contains(same, c.Name) || f.own(from, c.Name) || differ(c.Type, typeOf(to, to.Key[part])) {
			continue
		}
		fit := fits(stem, thing(to.Name))
		if from == to && slices.Equal(stem, []string{"parent"}) {
			fit = exact
		}
		if fit != noFit {
			columns := slices.Clone(same)
			columns[part] = c.Name
			out = append(out, join(columns, fit))
		}
	}
	return out
}

type kind int

const (
	other kind = iota
	number
	text
	id
)

// kindOf sorts the types keys have. Dates, fractions and flags are none, since a calendar holds every date.
func kindOf(typ string) kind {
	t := strings.ToLower(typ)
	t, _, _ = strings.Cut(t, "(")
	switch strings.TrimSpace(t) {
	case "integer", "int", "bigint", "smallint", "int2", "int4", "int8", "int64", "int32", "serial", "bigserial", "mediumint", "tinyint", "hugeint", "ubigint", "uinteger", "uint32", "uint64":
		return number
	case "numeric", "decimal", "number":
		if _, scale, ok := strings.Cut(typ, ","); !ok || strings.TrimRight(strings.TrimSpace(scale), ") ") == "0" {
			return number
		}
	case "text", "varchar", "character varying", "char", "character", "bpchar", "string", "nvarchar", "nchar", "fixedstring", "citext":
		return text
	case "uuid":
		return id
	}
	return other
}

func differ(a, b string) bool { return kindOf(a) != kindOf(b) }

// comparable reports whether values of two types may be the same thing: a number or an identifier may also be kept as text.
func comparable(a, b string) bool {
	x, y := kindOf(a), kindOf(b)
	return x != other && y != other && (x == y || x == text || y == text)
}

func differs(j Join) bool {
	for i := range j.FromColumns {
		if differ(typeOf(j.From, j.FromColumns[i]), typeOf(j.To, j.ToColumns[i])) {
			return true
		}
	}
	return false
}

func typeOf(t *Table, column string) string {
	for _, c := range t.Columns {
		if c.Name == column {
			return c.Type
		}
	}
	return ""
}
