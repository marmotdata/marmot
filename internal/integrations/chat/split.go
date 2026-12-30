package chat

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// minSplit is the smallest part Split makes: less has no room for the marks that close and reopen a code block.
const minSplit = 64

// Split cuts text into at most n parts of at most limit each, as size counts them, and says whether there was more. It cuts between paragraphs where it can, then between lines, then between words. A code block or a format that a cut falls inside is closed in one part and opened again in the next, and a link or an escaped character is never cut. n of 0 or less means as many parts as it takes.
func Split(text string, limit, n int, size func(string) int) (parts []string, more bool) {
	rest := strings.Trim(clean(text), "\n")
	limit = max(limit, minSplit)
	for strings.TrimSpace(rest) != "" {
		if n > 0 && len(parts) == n {
			return parts, true
		}
		// A long text is measured from its start first, since most of it need not be read to know that it is over.
		if head := runeStart(rest, 4*limit); (head == len(rest) || size(rest[:head]) <= limit) && size(rest) <= limit {
			return append(parts, rest), false
		}
		head, tail := cut(rest, limit, size)
		if strings.TrimSpace(head) != "" {
			parts = append(parts, head)
		}
		rest = tail
	}
	return parts, false
}

// cut takes the longest first part of s that fits, moved back to the best place to stop.
func cut(s string, limit int, size func(string) int) (head, tail string) {
	// The longest prefix that fits, found by halving: size grows with the text, or near enough, and what is chosen is measured again below.
	lo, hi := 0, min(limit, len(s))
	for hi < len(s) {
		if h, _ := cutAt(s, runeStart(s, hi)); size(h) > limit {
			break
		}
		lo, hi = runeStart(s, hi), min(hi*2, len(s))
	}
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		at := runeStart(s, mid)
		if at <= lo {
			at = mid
			for at < len(s) && !utf8.RuneStart(s[at]) {
				at++
			}
			if at > hi {
				break
			}
		}
		if h, _ := cutAt(s, at); size(h) <= limit {
			lo = at
		} else {
			hi = runeStart(s, mid-1)
			if hi < lo {
				hi = lo
			}
		}
	}
	for _, at := range []int{lastParagraph(s[:lo]), lastLine(s[:lo], true), lastLine(s[:lo], false), lastSpace(s[:lo])} {
		// A stop too early wastes most of a message, so a finer one is used instead.
		if at < lo/3 || at == 0 {
			continue
		}
		if h, t := cutAt(s, at); size(h) <= limit && len(t) < len(s) && strings.TrimSpace(h) != "" {
			return h, t
		}
	}
	for at, tries := wholeRune(s, lo), 0; at > 0 && tries < 200; at, tries = wholeRune(s, runeStart(s, at-1)), tries+1 {
		if h, t := cutAt(s, at); size(h) <= limit && len(t) < len(s) && strings.TrimSpace(h) != "" {
			return h, t
		}
	}
	// Only a mark that never ends within a whole message is left, so it is cut as plain text would be.
	at := runeStart(s, min(limit/2, len(s)))
	for at > utf8.UTFMax && size(s[:at]) > limit {
		at = runeStart(s, at/2)
	}
	return s[:at], s[at:]
}

func runeStart(s string, i int) int {
	i = max(min(i, len(s)), 0)
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// wholeRune moves back from the middle of a character that several runes make up.
func wholeRune(s string, i int) int {
	for range 16 {
		if i <= 0 || i >= len(s) {
			break
		}
		next, _ := utf8.DecodeRuneInString(s[i:])
		last, n := utf8.DecodeLastRuneInString(s[:i])
		if !unicode.In(next, unicode.Mn, unicode.Me, unicode.Mc, unicode.Cf) && last != '\u200d' && (next < 0x1F3FB || next > 0x1F3FF) {
			break
		}
		i -= n
	}
	return i
}

// lastParagraph is where the last paragraph begins that starts outside a code block.
func lastParagraph(s string) int {
	at := 0
	eachLine(s, func(start int, line string, fence int, _ string) {
		if fence == 0 && start > 0 && strings.TrimSpace(line) == "" {
			at = start
		}
	})
	return at
}

// lastLine is where the last line begins, outside a code block when outside is set.
func lastLine(s string, outside bool) int {
	at := 0
	eachLine(s, func(start int, _ string, fence int, _ string) {
		if fence == 0 || !outside {
			at = start
		}
	})
	return at
}

func lastSpace(s string) int { return strings.LastIndexByte(s, ' ') + 1 }

// eachLine calls f with where each line starts and the code block it is inside of, whose opening line counts as outside and whose closing line as inside.
func eachLine(s string, f func(start int, line string, fence int, lang string)) {
	linesUpTo(s, len(s), f)
}

// linesUpTo is eachLine for the lines that start at or before i.
func linesUpTo(s string, i int, f func(start int, line string, fence int, lang string)) {
	fence, lang := 0, ""
	for start := 0; start <= i; {
		end := strings.IndexByte(s[start:], '\n')
		if end < 0 {
			end = len(s)
		} else {
			end += start
		}
		line := s[start:end]
		f(start, line, fence, lang)
		if fence > 0 {
			if fenceEnd(line, fence) {
				fence, lang = 0, ""
			}
		} else if n, l, ok := fenceStart(line); ok {
			fence, lang = n, l
		}
		start = end + 1
	}
}

// cutAt cuts s at i, or a little before when i is inside something that stays whole, closing what the cut leaves open and opening it again after.
func cutAt(s string, i int) (head, tail string) {
	if i >= len(s) {
		return s, ""
	}
	start, line, fence, lang := 0, "", 0, ""
	linesUpTo(s, i, func(at int, l string, f int, la string) { start, line, fence, lang = at, l, f, la })
	if fence > 0 {
		mark := strings.Repeat("`", fence)
		if i > start && fenceEnd(line, fence) {
			i = start
		}
		body := strings.TrimRight(s[:i], "\n")
		rest := strings.TrimPrefix(s[i:], "\n")
		if fenceEnd(strings.SplitN(rest, "\n", 2)[0], fence) {
			// Only the closing line is left, so the block ends here.
			_, after, _ := strings.Cut(rest, "\n")
			return body + "\n" + mark, strings.TrimLeft(after, "\n")
		}
		return body + "\n" + mark, mark + lang + "\n" + rest
	}
	if _, _, ok := fenceStart(line); ok && i > start {
		if start > 0 {
			i = start
		} else {
			// The block's own first line is never cut from its first line of code.
			i = min(len(line)+1, len(s))
		}
		return strings.TrimRight(s[:i], "\n"), s[i:]
	}
	if i == start {
		return strings.TrimRight(s[:i], "\n "), strings.TrimLeft(s[i:], "\n")
	}
	kind, _, rest := linePrefix(line)
	lead := len(line) - len(rest)
	if kind == Heading {
		lead = len(heading.FindString(line))
		rest = line[lead:]
	}
	if i-start <= lead {
		return strings.TrimRight(s[:start], "\n "), s[start:]
	}
	p := &inline{}
	p.parse(rest, start+lead)
	var closing, opening string
	for again := true; again; {
		again, closing, opening = false, "", ""
		for _, pc := range p.pieces {
			if i <= pc.start || i >= pc.end {
				continue
			}
			from, to := pc.start+len(pc.open), pc.end-len(pc.close)
			if pc.open == "" || i <= from || strings.TrimSpace(s[from:i]) == "" {
				i, again = pc.start, true
				break
			}
			if i >= to || strings.TrimSpace(s[i:to]) == "" {
				// Nothing but the closing mark is left.
				i, again = pc.end, true
				break
			}
			opening += pc.open
			closing = pc.close + closing
		}
	}
	if i <= start+lead {
		return strings.TrimRight(s[:start], "\n "), s[start:]
	}
	prefix := ""
	switch kind {
	case Heading:
		prefix = line[:lead]
	case Quoted:
		prefix = "> "
	}
	tail = strings.TrimLeft(s[i:], " ")
	if opening == "" && kind != Heading {
		first, _, _ := strings.Cut(tail, "\n")
		if k, mark, _ := linePrefix(first); k != Line || mark != "" || tableRow(first) {
			// What stood in the middle of a line is not to become a list or a quote at the start of one.
			prefix += "\\"
		}
	}
	return strings.TrimRight(s[:i], " ") + closing, prefix + opening + tail
}

// Settled drops the end of text that is still being written when showing it would flash markup: the first characters of a code block's fence, and inline code, a link or a format that is not closed yet. The next piece of text brings it back.
func Settled(text string) string {
	text = clean(text)
	start, line, fence := 0, "", 0
	eachLine(text, func(at int, l string, f int, _ string) { start, line, fence = at, l, f })
	if t := strings.TrimSpace(line); t != "" && (strings.Trim(t, "`") == "" || fence == 0 && strings.HasPrefix(t, "```")) {
		if fence == 0 || len(t) < fence {
			return text[:start]
		}
		return text
	}
	if fence > 0 {
		return text
	}
	_, _, rest := linePrefix(line)
	p := &inline{}
	p.parse(rest, len(text)-len(rest))
	// A mark left open far back is a stray character rather than one about to close.
	if at := p.unclosed - 1; at >= 0 && len(text)-at < 400 {
		return text[:at]
	}
	return text
}
