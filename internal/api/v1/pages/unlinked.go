package pages

import (
	"bytes"
	"html"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/safetext"
)

// octet is one of the four parts of a machine's number.
const octet = `(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)`

var (
	// linkTarget is where a link by name leads, which Markdown allows inside a quote or a list and over two lines. Anything after the address but a title makes it plain text.
	linkTarget = regexp.MustCompile(`(?m)^[ \t>*+-]*\[([^\[\]\n]+)\]:[ \t]*(?:\n[ \t>]*)?(?:<[^<>\n]*>|\S+)[ \t]*(?:\n?[ \t]*(?:"[^"\n]*"|'[^'\n]*'|\([^()\n]*\)))?[ \t]*$`)
	// linkTag is HTML that holds an address.
	linkTag = regexp.MustCompile(`(?is)<(?:a|area|img|image|iframe|link|form|object|embed|video|audio|source|script|base|button|input|use|track)\b[^<>]*>`)
	// bareLink is an address in the text: with its scheme, a share of files, or a host by www, with a port or a path.
	bareLink = regexp.MustCompile("(?i)<?(?:\\b(?:[a-z][a-z0-9+.-]*:(?://|\\\\\\\\)|mrn:[/a-z]|jdbc:|arn:[a-z]|(?:s3|gs):[/a-z]|mailto:|www\\.|(?:[a-z0-9-]+\\.)+[a-z][a-z0-9-]+(?::\\d{2,5}\\b|/)|\\d{1,3}(?:\\.\\d{1,3}){3}(?::\\d{2,5}\\b|/)|localhost(?::\\d{2,5}\\b|/)|[a-z][a-z0-9-]*:\\d{4,5}/[a-z])|\\\\\\\\[a-z0-9.-]+\\\\)[^\\s<>)\\]\"'`*”’]*>?")
	// barePath is a path of two parts and more, which "and/or", "1/2", "km/h" and "/week" are not.
	barePath = regexp.MustCompile("(^|[^\\p{L}\\p{N}\\p{Sc}/.…%)])\\.{0,2}/{1,2}\\p{L}[\\p{L}\\p{N}._~%-]*(?:/[^\\s()\"'`|*<>\\]”’]+)+")
	// escaped is a character of an address that a backslash hides.
	escaped = regexp.MustCompile(`([\p{L}\p{N}])\\([.@/:_-])`)
	// marked is an address whose host is written in bold and the like.
	marked = regexp.MustCompile("([\\p{L}\\p{N}][*_~`]*@)[*_~`]+")
	// unseen are characters that take no room and that safetext leaves, since some writing needs them.
	unseen = regexp.MustCompile("[\u034F\u115F\u1160\u17B4\u17B5\u3164\uFFA0\uFE00-\uFE0F]")
	// innerHost is a machine by its number, or by a name of three parts and more or with an ending that only a company's own network has. A table by its full name reads the same and is no less from inside.
	innerHost = regexp.MustCompile(`(?i)\b(?:` + octet + `(?:\.` + octet + `){3}|(?:[a-z0-9_-]{2,}\.){2,}[a-z][a-z0-9_-]+|[a-z0-9-]+\.(?:internal|intranet|local|localdomain|corp|lan))\b(?::\d{2,5}\b)?`)
	// signIn is who signs in to a machine that was taken out.
	signIn = regexp.MustCompile(`[^\s@…]+@…`)
	// grouped is a large amount with dots between its thousands, which can read like the number of a machine.
	grouped = regexp.MustCompile(`^\d{1,3}(?:\.\d{3}){3}$`)
	// ofTime is an amount for each of something, such as Leeds:12000/day, which reads like a machine, a port and a path.
	ofTime = regexp.MustCompile(`(?i)^[a-z][a-z0-9-]*:\d+/(?:s|sec|min|h|hr|hour|d|day|w|wk|week|month|quarter|y|yr|year|t|kg|g|km|m|l|unit|item|order|parcel|person|head)[.,;!?]*$`)
	// shortAddress is an email address at a host without a dot, or one that signs in to a repository.
	shortAddress = regexp.MustCompile(`([\p{L}\p{N}][\p{L}\p{N}._%+-]*)@\p{L}[\p{L}\p{N}.-]*`)
)

// unlinked is a text of Markdown as someone outside may have it: without links and addresses, which may name what is inside. A link keeps its words, a bare address becomes an ellipsis, and an email address only its name.
func unlinked(s string) string {
	// As it reads on the screen, so that nothing hides in how it is written
	s = unseen.ReplaceAllString(safetext.Clean(decoded(s)), "")
	s = escaped.ReplaceAllString(s, "$1$2")
	s = marked.ReplaceAllString(s, "$1")
	named := map[string]bool{}
	for _, m := range linkTarget.FindAllStringSubmatch(s, -1) {
		named[strings.ToLower(m[1])] = true
	}
	s = linkTarget.ReplaceAllString(s, "")
	s = withoutLinks(s, named)
	s = linkTag.ReplaceAllString(s, "")
	s = bareLink.ReplaceAllStringFunc(s, func(found string) string {
		if ofTime.MatchString(found) {
			return found
		}
		return "…"
	})
	s = innerHost.ReplaceAllStringFunc(s, func(found string) string {
		if grouped.MatchString(found) && !strings.HasPrefix(found, "192.168.") {
			return found
		}
		return "…"
	})
	s = signIn.ReplaceAllString(s, "…")
	s = barePath.ReplaceAllString(s, "$1…")
	s = shortAddress.ReplaceAllString(sensitivity.NoAddress(s), "$1")
	// What is left of a link that was not read as one above, and must not be one on the screen either
	return strings.ReplaceAll(s, "](", "] (")
}

// decoded is s with every character that HTML writes by name or number as itself, also where the & of one is written that way.
func decoded(s string) string {
	for range 5 {
		plain := html.UnescapeString(s)
		if plain == s {
			return s
		}
		s = plain
	}
	return strings.ReplaceAll(s, "&", "& ")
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
