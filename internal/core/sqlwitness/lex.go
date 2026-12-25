package sqlwitness

import (
	"context"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type kind int

const (
	endToken kind = iota
	wordToken
	// quotedToken is a name in quotes.
	quotedToken
	stringToken
	numberToken
	opToken
	// paramToken is a value, a name or a part of one that is filled in later, whose text is not known.
	paramToken
	// tableToken is a table that a dbt template names, in parts.
	tableToken
	badToken
)

type token struct {
	kind kind
	// text is as written, without quotes, and low the same in small letters for a word and an operator.
	text, low  string
	parts      []string
	start, end int
	line       int
}

func (t token) is(low string) bool {
	return (t.kind == wordToken || t.kind == opToken) && t.low == low
}

func (t token) name() bool { return t.kind == wordToken || t.kind == quotedToken }

var (
	// psqlLine is a command to psql itself, such as \set.
	psqlLine     = regexp.MustCompile(`(?m)^\\[a-z].*$`)
	jinjaComment = regexp.MustCompile(`(?s)\{#.*?#\}`)
	jinjaSet     = regexp.MustCompile(`(?s)\{%-?\s*set\s+\w+\s*=[^%]*%\}`)
	// incremental is the part of a dbt model that a full run leaves out, so the model without it is one that is run.
	incremental = regexp.MustCompile(`(?s)\{%-?\s*if\s+is_incremental\(\)\s*-?%\}[^%]*\{%-?\s*endif\s*-?%\}`)
	jinjaTag    = regexp.MustCompile(`(?s)\{%.*?%\}`)
	jinjaConfig = regexp.MustCompile(`(?s)\{\{-?\s*config\(.*?\)\s*-?\}\}`)
	// optional is Metabase's [[ AND status = {{status}} ]], which is left out when nobody fills it in.
	optional  = regexp.MustCompile(`(?s)\[\[[^\[\]]*\{\{[^\[\]]*\]\]`)
	dbtRef    = regexp.MustCompile(`^-?\s*ref\(\s*(?:'(\w+)'|"(\w+)")\s*\)\s*-?$`)
	dbtSource = regexp.MustCompile(`^-?\s*source\(\s*(?:'(\w+)'|"(\w+)")\s*,\s*(?:'(\w+)'|"(\w+)")\s*\)\s*-?$`)
)

// withoutTemplates takes out what a template surely leaves out and marks every other tag, so that the statement around it is skipped. Lines stay where they were.
func withoutTemplates(text string, stop *stopper) string {
	blank := func(mark string) func(string) string {
		return func(s string) string { return mark + strings.Repeat("\n", strings.Count(s, "\n")) + " " }
	}
	if strings.Contains(text, `\`) {
		text = psqlLine.ReplaceAllString(text, "")
	}
	if strings.Contains(text, "{") {
		for _, r := range []*regexp.Regexp{jinjaComment, jinjaSet, incremental, jinjaConfig, optional} {
			stop.check()
			text = r.ReplaceAllStringFunc(text, blank(" "))
		}
		stop.check()
		text = jinjaTag.ReplaceAllStringFunc(text, blank("\x00"))
	}
	return text
}

// operators are those of more than one character, the longest first.
var operators = strings.Fields(`!~~* <=> !~* #>> ->> ~~* !~~ :: <= >= <> != || && -> #> @> <@ ~* !~ => ** ~~ @@ ?| ?& := << >>`)

type lexer struct {
	s       string
	i, line int
	d       Dialect
	out     []token
}

func lex(s string, d Dialect, stop *stopper) []token {
	l := &lexer{s: s, line: 1, d: d}
	for l.i < len(l.s) {
		if len(l.out) == maxAllTokens {
			// What is left is one statement that is skipped
			l.bad()
			break
		}
		stop.sometimes()
		l.next()
	}
	return l.out
}

func (l *lexer) add(k kind, text string, end int) {
	t := token{kind: k, text: text, start: l.i, end: end, line: l.line}
	if k == wordToken || k == opToken {
		t.low = strings.ToLower(text)
	}
	l.line += strings.Count(l.s[l.i:end], "\n")
	l.i = end
	l.out = append(l.out, t)
}

func (l *lexer) skipTo(end int) {
	l.line += strings.Count(l.s[l.i:end], "\n")
	l.i = end
}

// upTo is where what starts with open ends, past close, or -1.
func (l *lexer) upTo(open int, closing string) int {
	n := strings.Index(l.s[l.i+open:], closing)
	if n < 0 {
		return -1
	}
	return l.i + open + n + len(closing)
}

func (l *lexer) bad() { l.add(badToken, "", len(l.s)) }

func (l *lexer) has(prefix string) bool { return strings.HasPrefix(l.s[l.i:], prefix) }

func (l *lexer) comment() bool {
	line := l.has("--") && (l.d != MySQL || l.i+2 == len(l.s) || l.s[l.i+2] <= ' ') ||
		l.has("#") && (l.d == MySQL || l.d == BigQuery) || l.has("//") && l.d == Snowflake
	if line {
		if end := l.upTo(0, "\n"); end >= 0 {
			l.skipTo(end)
		} else {
			l.skipTo(len(l.s))
		}
		return true
	}
	if !l.has("/*") {
		return false
	}
	if end := l.upTo(2, "*/"); end >= 0 {
		l.skipTo(end)
	} else {
		l.bad()
	}
	return true
}

// quoted reads what stands between quotes from i on, where a doubled quote is one. It returns the end past the quote, or -1.
func (l *lexer) quoted(i int, quote byte, backslash bool) (string, int) {
	var b strings.Builder
	for i++; i < len(l.s); i++ {
		switch c := l.s[i]; {
		case c == '\\' && backslash && i+1 < len(l.s):
			b.WriteByte(c)
			i++
			b.WriteByte(l.s[i])
		case c == '\\' && l.d == "" && i+1 < len(l.s) && l.s[i+1] == quote:
			return "", -1
		case c == quote:
			if i+1 < len(l.s) && l.s[i+1] == quote {
				b.WriteByte(c)
				i++
				continue
			}
			return b.String(), i + 1
		default:
			b.WriteByte(c)
		}
	}
	return "", -1
}

// str reads a string whose quote is at i.
func (l *lexer) str(i int, prefix string) {
	quote := l.s[i]
	backslash := l.d == MySQL || l.d == Snowflake || l.d == BigQuery || prefix == "e"
	text, end := l.quoted(i, quote, backslash)
	switch {
	case end < 0:
		l.bad()
	case strings.Contains(text, "{{") || strings.Contains(text, "${"):
		l.add(paramToken, "", end)
	default:
		l.add(stringToken, text, end)
	}
}

func startsWord(r rune) bool { return r == '_' || unicode.IsLetter(r) }

func (l *lexer) wordEnd(i int) int {
	for i < len(l.s) {
		r, n := utf8.DecodeRuneInString(l.s[i:])
		if !startsWord(r) && !unicode.IsDigit(r) && r != '$' && (r != '#' || l.d != SQLServer) {
			break
		}
		i += n
	}
	return i
}

var (
	numberText = regexp.MustCompile(`^(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?`)
	dollarTag  = regexp.MustCompile(`^\$[A-Za-z_]*\$`)
)

func (l *lexer) next() {
	c := l.s[l.i]
	r, size := utf8.DecodeRuneInString(l.s[l.i:])
	switch {
	case unicode.IsSpace(r) || r == '\ufeff':
		l.skipTo(l.i + size)
	case l.comment():
	case c == '\'':
		l.str(l.i, "")
	case c == '"' && (l.d == MySQL || l.d == BigQuery):
		l.str(l.i, "")
	case c == '"' || c == '`':
		if text, end := l.quoted(l.i, c, false); end < 0 {
			l.bad()
		} else if strings.Contains(text, "{") || strings.Contains(text, "$") && c == '"' && l.d != SQLServer {
			l.add(paramToken, "", end)
		} else {
			l.add(quotedToken, text, end)
		}
	case c == '[' && l.d == SQLServer:
		if end := l.upTo(1, "]"); end < 0 {
			l.bad()
		} else {
			l.add(quotedToken, l.s[l.i+1:end-1], end)
		}
	case startsWord(r) || c == '#' && l.d == SQLServer:
		end := l.wordEnd(l.i + size)
		prefix := strings.ToLower(l.s[l.i:end])
		if end < len(l.s) && (l.s[end] == '\'' || l.s[end] == '"' && l.d == BigQuery) && slices.Contains([]string{"n", "e", "b", "x", "r", "rb", "br"}, prefix) {
			l.str(end, prefix)
		} else {
			l.add(wordToken, l.s[l.i:end], end)
		}
	case unicode.IsDigit(r) || c == '.' && l.i+1 < len(l.s) && l.s[l.i+1] >= '0' && l.s[l.i+1] <= '9' && !l.afterName():
		m := numberText.FindString(l.s[l.i:])
		if m == "" || l.wordEnd(l.i+len(m)) != l.i+len(m) {
			l.bad()
			return
		}
		l.add(numberToken, m, l.i+len(m))
	default:
		l.symbol(c)
	}
}

func (l *lexer) afterName() bool {
	n := len(l.out)
	return n > 0 && (l.out[n-1].name() || l.out[n-1].kind == paramToken) && l.out[n-1].end == l.i
}

// afterValue reports whether what stands before can end a value, so that an operator may follow and no value.
func (l *lexer) afterValue() bool {
	if len(l.out) == 0 {
		return false
	}
	switch t := l.out[len(l.out)-1]; t.kind {
	case wordToken:
		return !reserved[t.low]
	case opToken:
		return t.low == ")" || t.low == "]"
	default:
		return true
	}
}

// param is a value, a name or a part of one that is filled in later, as drivers, tools and templates write them.
var (
	param      = regexp.MustCompile(`^(?:\$\{[^{}]*\}|\{\w*\}|\$\w+|@@?[A-Za-z_]\w*|%s|%\(\w+\)s|\?|:(?:\w+|'[^']*'|"[^"]*"))`)
	macro      = regexp.MustCompile(`^\$__\w+\(`)
	anyBracket = "+-*/%=<>(),.[];:~^&|"
)

func (l *lexer) symbol(c byte) {
	rest := l.s[l.i:]
	if l.has("{{") {
		l.template()
		return
	}
	if name := macro.FindString(rest); name != "" {
		l.add(wordToken, name[:len(name)-1], l.i+len(name)-1)
		return
	}
	if tag := dollarTag.FindString(rest); tag != "" {
		if end := l.upTo(len(tag), tag); end >= 0 {
			l.add(stringToken, l.s[l.i+len(tag):end-len(tag)], end)
		} else {
			l.bad()
		}
		return
	}
	for _, op := range operators {
		if l.has(op) && !strings.HasPrefix(op, "@@") {
			l.add(opToken, op, l.i+len(op))
			return
		}
	}
	// Behind a value % is an operator, and : and ? as well in Snowflake and PostgreSQL
	if p := param.FindString(rest); p != "" && (strings.IndexByte("%?:", c) < 0 || c == ':' && l.d != Snowflake || !l.afterValue()) {
		l.add(paramToken, "", l.i+len(p))
		return
	}
	if strings.IndexByte(anyBracket, c) >= 0 {
		l.add(opToken, string(c), l.i+1)
		return
	}
	_, n := utf8.DecodeRuneInString(rest)
	l.add(badToken, "", l.i+n)
}

// template reads what stands between {{ and }}. dbt's ref and source name a table, and all else is filled in later.
func (l *lexer) template() {
	end := l.upTo(2, "}}")
	if end < 0 {
		l.bad()
		return
	}
	inside := strings.TrimSpace(l.s[l.i+2 : end-2])
	var parts []string
	for _, r := range []*regexp.Regexp{dbtRef, dbtSource} {
		if m := r.FindStringSubmatch(inside); m != nil {
			for _, p := range m[1:] {
				if p != "" {
					parts = append(parts, p)
				}
			}
		}
	}
	if parts == nil {
		l.add(paramToken, "", end)
		return
	}
	l.out = append(l.out, token{kind: tableToken, parts: parts, start: l.i, end: end, line: l.line})
	l.skipTo(end)
}

// Code is a text with blanks for what stands in its comments and strings, each thing at its place. After something that cannot be read there are only blanks.
func Code(text string, d Dialect) string {
	out := []byte(strings.Repeat(" ", len(text)))
	for _, t := range lex(text, d, &stopper{ctx: context.Background()}) {
		if t.kind != stringToken && t.kind != badToken {
			copy(out[t.start:t.end], text[t.start:t.end])
		}
	}
	return string(out)
}

// split parts tokens into statements, at semicolons and in SQL Server at GO on a line of its own and behind the short statements people leave without a semicolon.
func split(toks []token, d Dialect) [][]token {
	var out [][]token
	from := 0
	for i, t := range toks {
		if t.is(";") || d == SQLServer && t.is("go") && (i == 0 || toks[i-1].line < t.line) && (i+1 == len(toks) || toks[i+1].line > t.line) {
			out = append(out, toks[from:i])
			from = i + 1
		} else if d == SQLServer && i > from && toks[i-1].line < t.line && short[toks[from].low] && begins[t.low] && (toks[i-1].kind != opToken || toks[i-1].is(")")) && !toks[i-1].is("for") {
			out = append(out, toks[from:i])
			from = i
		}
	}
	return slices.DeleteFunc(append(out, toks[from:]), func(s []token) bool { return len(s) == 0 })
}

var (
	short  = wordSet(`use declare set print drop truncate`)
	begins = wordSet(`select with insert declare set use drop create truncate print if`)
)

// queryStart is where the query in a statement starts, or -1 when the statement is none. A query that fills a table or defines a view counts.
func queryStart(toks []token) int {
	first := 0
	for first < len(toks)-1 && toks[first].is("(") {
		first++
	}
	head := toks[first:min(first+12, len(toks))]
	has := func(words ...string) bool {
		return slices.ContainsFunc(head, func(t token) bool { return slices.ContainsFunc(words, t.is) })
	}
	switch head[0].low {
	case "select", "with":
		return 0
	case "create", "insert", "replace", "copy":
		if has("procedure", "function", "trigger", "proc", "rule", "event", "task") || !has("view", "table", "into", "overwrite") && head[0].low != "copy" {
			return -1
		}
	default:
		return -1
	}
	for i, t := range toks {
		at := func(n int, word string) bool { return i+n < len(toks) && toks[i+n].is(word) }
		// WITH stands before options too, as in WITH SCHEMABINDING AS SELECT
		if t.is("select") || t.is("with") && (at(1, "recursive") || at(2, "(") || at(2, "as") && at(3, "(")) {
			for toks[i-1].is("(") {
				i--
			}
			return i
		}
	}
	return -1
}

// fingerprint is the same for statements that differ only in their values, however many, blanks, capitals and comments. Commas and signs are left out, as they stand between values.
func fingerprint(toks []token) uint64 {
	h := fnv.New64a()
	last := ""
	for _, t := range toks {
		text := t.low
		switch {
		case t.is(","), t.is("-"), t.is("+"), t.kind == wordToken && typeWords[t.low]:
			continue
		case t.kind == stringToken, t.kind == numberToken, t.kind == paramToken, t.is("null"), t.is("true"), t.is("false"):
			text = "?"
		case text == "":
			text = strings.ToLower(t.text + strings.Join(t.parts, "."))
		}
		if text != "?" || last != "?" {
			h.Write([]byte(text + "\x00"))
		}
		last = text
	}
	return h.Sum64()
}
