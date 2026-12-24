package pages

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

var (
	// linkTarget is where a link by name leads, which Markdown allows inside a quote or a list and over two lines. Anything after the address but a title makes it plain text.
	linkTarget = regexp.MustCompile(`(?m)^[ \t>*+-]*\[([^\[\]\n]+)\]:[ \t]*(?:\n[ \t>]*)?(?:<[^<>\n]*>|\S+)[ \t]*(?:\n?[ \t]*(?:"[^"\n]*"|'[^'\n]*'|\([^()\n]*\)))?[ \t]*$`)
	// linkTag is HTML that holds an address.
	linkTag = regexp.MustCompile(`(?is)<[a-z][a-z0-9-]*\b[^<>]*\b(?:href|src|action|data)\s*=[^<>]*>`)
	// bareLink is an address in the text: with its scheme, of a host by www or with a port, or a path of two parts and more.
	bareLink = regexp.MustCompile("(?i)<?\\b(?:[a-z][a-z0-9+.-]*:(?://|\\\\\\\\)|www\\.|(?:[a-z0-9-]+\\.)*[a-z0-9-]+:\\d{2,5}/)[^\\s<>)\\]\"'`]*>?")
	barePath = regexp.MustCompile("(^|[\\s(\"'`|])/{1,2}[\\p{L}][\\p{L}\\p{N}._~%-]*(?:/[^\\s()\"'`|]+)+")
	entity   = regexp.MustCompile(`(?i)&#(?:x0*(?:3a|2f|28|29|5b|5d)|0*(?:58|47|40|41|91|93));?|&(?:colon|sol|lpar|rpar|lbrack|lsqb|rbrack|rsqb);`)
)

// entities are the characters links are made of, by how HTML can write them.
var entities = map[string]string{"3a": ":", "58": ":", "colon": ":", "2f": "/", "47": "/", "sol": "/", "28": "(", "40": "(", "lpar": "(", "29": ")", "41": ")", "rpar": ")", "5b": "[", "91": "[", "lbrack": "[", "lsqb": "[", "5d": "]", "93": "]", "rbrack": "]", "rsqb": "]"}

// unlinked is a text of Markdown as someone outside may have it: without links and addresses, which may name what is inside. A link keeps its words, a bare address becomes an ellipsis, and an email address only its name.
func unlinked(s string) string {
	s = entity.ReplaceAllStringFunc(s, func(e string) string {
		name := strings.ToLower(strings.Trim(e, "&;"))
		if n, ok := strings.CutPrefix(name, "#"); ok {
			name = strings.TrimLeft(strings.TrimPrefix(n, "x"), "0")
		}
		return entities[name]
	})
	named := map[string]bool{}
	for _, m := range linkTarget.FindAllStringSubmatch(s, -1) {
		named[strings.ToLower(m[1])] = true
	}
	s = linkTarget.ReplaceAllString(s, "")
	s = withoutLinks(s, named)
	s = linkTag.ReplaceAllString(s, "")
	s = bareLink.ReplaceAllString(s, "…")
	s = barePath.ReplaceAllString(s, "$1…")
	return sensitivity.NoAddress(s)
}

// withoutLinks puts the words of each link in its place. named are the links that lead somewhere by name.
func withoutLinks(s string, named map[string]bool) string {
	l := linkReader{s: s, named: named, square: closings(s, '[', ']'), round: closings(s, '(', ')'), out: make([]byte, 0, len(s))}
	l.read(0, len(s))
	return string(l.out)
}

// linkReader goes over a text once, with where each bracket closes found before, so that a text of nothing but brackets takes no longer than another.
type linkReader struct {
	s             string
	named         map[string]bool
	square, round map[int]int
	out           []byte
}

func (l *linkReader) read(i, end int) {
	for i < end {
		if l.s[i] == '\\' && i+1 < end {
			l.out = append(l.out, l.s[i:i+2]...)
			i += 2
			continue
		}
		closed, ok := l.square[i]
		if !ok {
			l.out = append(l.out, l.s[i])
			i++
			continue
		}
		after := closed + 1
		isLink := l.leads(i, closed)
		if to, ok := l.round[after]; ok {
			isLink, after = true, to+1
		} else if to, ok := l.square[after]; ok && (isLink || l.leads(after, to)) {
			isLink, after = true, to+1
		}
		if !isLink {
			l.out = append(l.out, '[')
			i++
			continue
		}
		// A picture
		l.out = bytes.TrimSuffix(l.out, []byte("!"))
		l.read(i+1, closed)
		i = after
	}
}

// leads reports whether what is between two brackets is the name of a link.
func (l *linkReader) leads(from, to int) bool {
	return len(l.named) > 0 && to-from < 1000 && l.named[strings.ToLower(l.s[from+1:to])]
}

// closings is where each bracket that opens closes. One without its end is left out, and one behind a backslash is a character like any other.
func closings(s string, opens, closes byte) map[int]int {
	at := map[int]int{}
	var open []int
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case opens:
			open = append(open, i)
		case closes:
			if n := len(open); n > 0 {
				at[open[n-1]] = i
				open = open[:n-1]
			}
		}
	}
	return at
}
