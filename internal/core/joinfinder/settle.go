package joinfinder

import (
	"slices"
	"strings"
)

// Settle makes facts of the guesses that something else names as well, without another count. A guess whose values are missing stays one, and so does a column that is seen joined to two of the tables its name may mean, whatever the count said of them. The verdicts given are left as they are.
func Settle(verdicts []Verdict, seen []Seen) []Verdict {
	out := slices.Clone(verdicts)
	groups := map[string][]int{}
	for i, v := range out {
		of := strings.Join(append([]string{v.From.Schema, v.From.Name}, slices.Sorted(slices.Values(v.FromColumns))...), "\x00")
		groups[of] = append(groups[of], i)
	}
	for _, group := range groups {
		// The count alone says it
		if slices.ContainsFunc(group, func(i int) bool { return out[i].Standing == Fact }) {
			continue
		}
		var named []int
		for _, i := range group {
			if slices.ContainsFunc(seen, out[i].isIn) {
				named = append(named, i)
			}
		}
		if len(named) != 1 || !out[named[0]].AwaitsWitness() {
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
	return out
}

// isIn reports whether a seen join is the one of a verdict.
func (v Verdict) isIn(s Seen) bool {
	return (v.Compare == AsIs || s.Converted) && (v.is(s.A, s.B) || !s.Directed && v.is(s.B, s.A))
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
