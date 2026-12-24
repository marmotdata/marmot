package sqlwitness

import (
	"slices"
	"strings"
)

// textprint is fingerprint without what PostgreSQL adds to a view: brackets, casts, AS and INNER. Of a table's name it takes the end, as only one of the two may say the database.
func textprint(toks []token) uint64 {
	var out []token
	is := func(i int, words ...string) bool { return i < len(toks) && slices.ContainsFunc(words, toks[i].is) }
	// pastType is the last place of the type that starts at i, such as character varying(20)
	pastType := func(i int) int {
		for is(i, "character", "double") {
			i++
		}
		if is(i+1, "(") && i+2 < len(toks) && toks[i+2].kind == numberToken {
			for i++; i < len(toks) && !toks[i].is(")"); i++ {
			}
		}
		if is(i+1, "with", "without") && is(i+2, "time") && is(i+3, "zone") {
			i += 3
		}
		return i
	}
	table, casts := false, 0
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t.is("("), t.is(")"), t.is("["), t.is("]"), t.is("inner"), t.is("any"), t.is("array"):
			continue
		case t.is("cast"):
			casts++
			continue
		case t.is("::"), t.is("as") && casts > 0:
			if t.is("as") {
				casts--
			}
			i = pastType(i + 1)
			continue
		case t.is("as"):
			continue
		case t.name() && is(i+1, ".") && (table || is(i+3, ".")):
			i++
			continue
		case t.is("in"):
			t.low = "="
		case t.is("!="):
			t.low = "<>"
		case t.kind == quotedToken:
			t.low = strings.ToLower(t.text)
		}
		out = append(out, t)
		table = t.is("from") || t.is("join")
	}
	return fingerprint(out)
}
