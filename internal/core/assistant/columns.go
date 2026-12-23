package assistant

import (
	"strings"
	"unicode"
)

// catalogueLine is catalogue text on one line, with characters nobody can see dropped, so nothing written into the catalogue can start a line of its own and pass for a heading.
func catalogueLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
