package joinfinder

import (
	"slices"
	"strings"
)

// Settle holds the verdicts against what something else names, without another count, and leaves those given as they are.
//
// A guess that is named as well becomes a fact, one that rests on very few values only where two places name it, since a single one may be a mistake that the count could not show. One whose values are missing stays a guess, and so does a column that is seen joined to two of the tables its name may mean, whatever the count said of them.
//
// A fact becomes a guess when its column is seen joined elsewhere and nowhere to its own table, and a guess has that for one more doubt.
func Settle(verdicts []Verdict, seen []Seen) []Verdict {
	out := slices.Clone(verdicts)
	groups := map[string][]int{}
	for i, v := range out {
		of := strings.Join(append([]string{v.From.Schema, v.From.Name}, slices.Sorted(slices.Values(v.FromColumns))...), "\x00")
		groups[of] = append(groups[of], i)
	}
	for _, group := range groups {
		// The count alone says it, or did
		if slices.ContainsFunc(group, func(i int) bool { return out[i].Standing == Fact || slices.Contains(out[i].Doubts, JoinedElsewhere) }) {
			continue
		}
		var named []int
		for _, i := range group {
			if slices.ContainsFunc(seen, out[i].isIn) {
				named = append(named, i)
			}
		}
		if len(named) != 1 || !out[named[0]].AwaitsWitness() || out[named[0]].Match.ValuesFound < few && !out[named[0]].isInTwo(seen) {
			continue
		}
		for _, i := range group {
			if v := &out[i]; i == named[0] {
				v.Witness = &seen[slices.IndexFunc(seen, v.isIn)]
				v.Standing, v.Reason = Fact, "also joined this way in "+v.Witness.Where
			} else if v.Standing == Guess {
				v.Standing, v.Reason = Dropped, "another table is the one that is joined"
			}
		}
	}
	for i := range out {
		if v := &out[i]; v.Standing == Fact && !slices.ContainsFunc(seen, v.isIn) && slices.ContainsFunc(seen, func(s Seen) bool { return v.isAgainst(s, out) }) {
			v.Standing, v.Reason, v.Doubts = Guess, string(JoinedElsewhere), []Doubt{JoinedElsewhere}
		} else if v.Standing == Guess && !slices.Contains(v.Doubts, JoinedElsewhere) && !slices.ContainsFunc(seen, v.isIn) && slices.ContainsFunc(seen, func(s Seen) bool {
			// One that joins the same two tables in another way leads nowhere else
			return s.A.Table != v.To.ID && s.B.Table != v.To.ID && v.isAgainst(s, out)
		}) {
			v.Doubts = append(slices.Clone(v.Doubts), JoinedElsewhere)
		}
	}
	return out
}

// isAgainst reports whether a seen join takes a verdict's columns elsewhere. Two tables that refer to the same one are often joined to each other, and a column that refers to one may itself be referred to, so neither is against it, not even where the count only guesses so.
func (v Verdict) isAgainst(s Seen, all []Verdict) bool {
	of, to := Side{v.From.ID, v.FromColumns}, Side{v.To.ID, v.ToColumns}
	other := s.B
	if !s.A.same(of) {
		if other = s.A; !s.B.same(of) {
			return false
		}
	}
	return !other.same(of) && !slices.ContainsFunc(all, func(o Verdict) bool {
		leads := Side{o.To.ID, o.ToColumns}
		return (o.Standing == Fact || o.Standing == Guess) && other.same(Side{o.From.ID, o.FromColumns}) && (leads.same(of) || leads.same(to))
	})
}

// same reports whether two sides are the same columns of one table, in any order.
func (s Side) same(o Side) bool {
	return s.Table != "" && s.Table == o.Table && slices.Equal(slices.Sorted(slices.Values(s.Columns)), slices.Sorted(slices.Values(o.Columns)))
}

// isIn reports whether a seen join is the one of a verdict.
func (v Verdict) isIn(s Seen) bool {
	return (v.Compare == AsIs || s.Converted) && (v.is(s.A, s.B) || !s.Directed && v.is(s.B, s.A))
}

// isInTwo reports whether more than one place has the join of a verdict.
func (v Verdict) isInTwo(seen []Seen) bool {
	first := slices.IndexFunc(seen, v.isIn)
	return first >= 0 && slices.ContainsFunc(seen, func(s Seen) bool { return (s.Asset != seen[first].Asset || s.Where != seen[first].Where) && v.isIn(s) })
}

// is reports whether two sides are those of a join, with the same pairs of columns in any order.
func (j Join) is(from, to Side) bool {
	pairs := func(a, b []string) []string {
		var out []string
		for i := range min(len(a), len(b)) {
			out = append(out, a[i]+"\x00"+b[i])
		}
		slices.Sort(out)
		return out
	}
	return from.Table != "" && from.Table == j.From.ID && to.Table == j.To.ID && len(from.Columns) == len(to.Columns) &&
		slices.Equal(pairs(from.Columns, to.Columns), pairs(j.FromColumns, j.ToColumns))
}
