// Package safetext cleans text that came from outside Marmot, such as what a plugin or a source system wrote, of the characters a reader cannot see: the ones that hide instructions, reorder what is shown or pass for a line of their own.
package safetext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Clean drops invisible characters and turns every kind of line break into a newline, so what is stored is what a person sees. Text that is not valid UTF-8 has its broken bytes replaced.
func Clean(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return Scrub(s, '\n')
}

// Line is Clean for a value that belongs on one line, such as a name or a tag: line breaks and tabs become spaces and the ends are trimmed.
func Line(s string) string {
	s = Clean(s)
	if strings.ContainsAny(s, "\n\t") {
		s = strings.Join(strings.Fields(s), " ")
	}
	return strings.TrimSpace(s)
}

// Truncate cuts s to at most n bytes on a rune boundary.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Scrub drops characters that hide or reorder text without being seen (Unicode tag characters, bidirectional controls, zero-width characters and other format or control characters) and replaces line breaks other than a newline with breakAs. A zero-width joiner or non-joiner stays where it sits between two letters or emoji and one of them is an emoji or a letter of a script that uses joiners, such as Arabic or Devanagari, since there it is spelling or part of an emoji, and a run of variation selectors keeps only its first, since more than one after a character can carry hidden bytes.
func Scrub(s string, breakAs rune) string {
	if isPlain(s) {
		return s
	}
	runes := []rune(strings.ReplaceAll(s, "\r\n", "\n"))
	var b strings.Builder
	b.Grow(len(s))
	var last rune
	emit := func(r rune) {
		b.WriteRune(r)
		last = r
	}
	for i, r := range runes {
		switch {
		case r == '\n' || r == '\t':
			emit(r)
		case r == '\r' || r == '\v' || r == '\f' || r == 0x85 || r == 0x2028 || r == 0x2029:
			emit(breakAs)
		case r == 0x200C || r == 0x200D:
			if i+1 < len(runes) && joins(last) && joins(runes[i+1]) && (needsJoiner(last) || needsJoiner(runes[i+1])) {
				emit(r)
			}
		case r >= 0xFE00 && r <= 0xFE0F:
			if !isSelector(last) {
				emit(r)
			}
		case invisible(r):
		default:
			emit(r)
		}
	}
	return b.String()
}

// joins reports a character a zero-width joiner or non-joiner may sit beside: a letter, a combining mark (which includes the emoji presentation selector) or a symbol such as an emoji or a skin tone.
func joins(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.In(r, unicode.So, unicode.Sk)
}

// needsJoiner reports an emoji or a letter or mark of a script that writes with joiners, which leaves out Latin and the marks and symbols every script shares.
func needsJoiner(r rune) bool {
	return unicode.In(r, unicode.So, unicode.Sk) || (r >= 0x80 && joins(r) && !unicode.In(r, unicode.Latin, unicode.Inherited, unicode.Common))
}

func isSelector(r rune) bool { return r >= 0xFE00 && r <= 0xFE0F }

// isPlain reports text with nothing for Scrub to change, which is most of it, so the common case costs one pass and no copy.
func isPlain(s string) bool {
	for _, r := range s {
		if r < 0x20 && r != '\n' && r != '\t' {
			return false
		}
		if r >= 0x7F && (invisible(r) || r == 0x85 || r == 0x2028 || r == 0x2029 || (r >= 0xFE00 && r <= 0xFE0F)) {
			return false
		}
	}
	return true
}

// invisible reports a character a reader can't see: a control or format character such as a tag character, bidirectional control or zero-width character, anything else in the tag block or a supplementary variation selector.
func invisible(r rune) bool {
	switch {
	case r >= 0xE0000 && r <= 0xE007F, r >= 0xE0100 && r <= 0xE01EF:
		return true
	case r == '\n' || r == '\t':
		return false
	}
	return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r)
}
