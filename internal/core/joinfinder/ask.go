package joinfinder

import "slices"

// WorthAsking reports whether a guess is good enough to take a person's time. The rule was set before it was measured: the values of at least 99 of 100 rows are found in a column that holds each once, the column's name is that of the other table, and nothing speaks against it but that so few values, or numbers that count up, match by chance. So no other table fits as well, lacks some or went unchecked.
func (v Verdict) WorthAsking() bool {
	if v.Standing != Guess || v.Match.Share() < holds || !slices.Equal(v.Doubts, []Doubt{ByChance}) {
		return false
	}
	from, to := read(v.From), read(v.To)
	return slices.ContainsFunc(v.FromColumns, func(c string) bool { return to.fit(from.column(c).stem) == exact })
}

// TooFew reports whether what was found rests on so few values that this alone leaves it open.
func (m Match) TooFew() bool { return m.ValuesFound < few }
