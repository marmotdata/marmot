package dataquery

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
)

const (
	// maxAlike is how many tables are offered when none has what was searched for.
	maxAlike = 5
	// alikeRead is how many the database gives to choose those from: it goes by the letters two names share, which half the names of a large source do.
	alikeRead = 200
)

// closest is those of tables whose names are what was searched for but for a slip of the pen, closest first, each marked as Alike.
func closest(search string, tables []SourceTable, limit int) []SourceTable {
	type near struct {
		table SourceTable
		slips int
	}
	var found []near
	for _, t := range tables {
		if n, ok := slips(search, t.Schema, t.Name); ok {
			t.Alike = true
			found = append(found, near{t, n})
		}
	}
	slices.SortStableFunc(found, func(a, b near) int { return cmp.Compare(a.slips, b.slips) })
	out := make([]SourceTable, 0, min(len(found), limit, maxAlike))
	for _, n := range found[:cap(out)] {
		out = append(out, n.table)
	}
	return out
}

// slips is how many letters what was searched for is away from a table's name, and whether that is few enough to mean it: each of its words is close to one in the name or is in the schema, or the whole is close to the whole.
func slips(search, schema, name string) (int, bool) {
	asked, has, in := wordsOf(search), wordsOf(name), wordsOf(schema)
	if len(asked) == 0 {
		return 0, false
	}
	sum, inName := 0, false
	for _, w := range asked {
		best := -1
		for _, h := range has {
			if n := distance(w, h); n <= allowed(w) && (best < 0 || n < best) {
				best = n
			}
		}
		switch {
		case best >= 0:
			inName = true
			sum += best
		case !slices.Contains(in, w):
			// One word is not in it, but the name may be written without what divides them
			whole := strings.Join(asked, "")
			n := distance(whole, strings.Join(has, ""))
			return n, n <= max(allowed(whole), min(1, len([]rune(whole))/3))
		}
	}
	return sum, inName
}

// allowed is how many slips a word may have: a short one with any is another word.
func allowed(word string) int {
	switch n := len([]rune(word)); {
	case n < 4:
		return 0
	case n < 8:
		return 1
	}
	return 2
}

// wordsOf is a name's words in lower case: orderItems and order_items are both order and items.
func wordsOf(name string) []string {
	var b strings.Builder
	last := ' '
	for _, r := range name {
		if unicode.IsUpper(r) && unicode.IsLower(last) {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(r))
		last = r
	}
	return strings.FieldsFunc(b.String(), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// distance is how many letters to add, leave out, change or swap with the next one it takes to make a of b.
func distance(a, b string) int {
	s, t := []rune(a), []rune(b)
	rows := make([][]int, len(s)+1)
	for i := range rows {
		rows[i] = make([]int, len(t)+1)
		rows[i][0] = i
	}
	for j := range rows[0] {
		rows[0][j] = j
	}
	for i := 1; i <= len(s); i++ {
		for j := 1; j <= len(t); j++ {
			change := rows[i-1][j-1]
			if s[i-1] != t[j-1] {
				change++
			}
			rows[i][j] = min(change, rows[i-1][j]+1, rows[i][j-1]+1)
			if i > 1 && j > 1 && s[i-1] == t[j-2] && s[i-2] == t[j-1] {
				rows[i][j] = min(rows[i][j], rows[i-2][j-2]+1)
			}
		}
	}
	return rows[len(s)][len(t)]
}
