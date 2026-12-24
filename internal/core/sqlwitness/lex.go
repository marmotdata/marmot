package sqlwitness

import (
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
func withoutTemplates(text string) string {
	blank := func(mark string) func(string) string {
		return func(s string) string { return mark + strings.Repeat("\n", strings.Count(s, "\n")) + " " }
	}
	if strings.Contains(text, `\`) {
		text = psqlLine.ReplaceAllString(text, "")
	}
	if strings.Contains(text, "{") {
		for _, r := range []*regexp.Regexp{jinjaComment, jinjaSet, incremental, jinjaConfig, optional} {
			text = r.ReplaceAllStringFunc(text, blank(" "))
		}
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

func lex(s string, d Dialect) []token {
	l := &lexer{s: s, line: 1, d: d}
	for l.i < len(l.s) {
		if len(l.out) == maxAllTokens {
			// What is left is one statement that is skipped
			l.bad()
			break
		}
		l.next()
	}
	return l.out
}

// partly is the text of a name of which some is written and some filled in later, as in orders_{{ year }}.
const partly = "\x00"

func (l *lexer) add(k kind, text string, end int) {
	t := token{kind: k, text: text, start: l.i, end: end, line: l.line}
	if k == wordToken || k == opToken {
		t.low = strings.ToLower(text)
	}
	l.line += strings.Count(l.s[l.i:end], "\n")
	l.i = end
	// What is written on to something filled in is one name with it, of which only a part is known
	if n := len(l.out); n > 0 && l.out[n-1].end == t.start && t.kind != badToken && !strings.ContainsRune("'\"`", rune(l.s[t.start])) {
		prev := &l.out[n-1]
		if prev.kind == paramToken && (t.kind == wordToken || t.kind == numberToken || t.kind == paramToken) || t.kind == paramToken && prev.kind == wordToken {
			prev.kind, prev.end, prev.text = paramToken, t.end, partly
			return
		}
	}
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
	// MySQL runs what stands in /*! */
	if l.has("/*!") {
		l.bad()
		return true
	}
	nested := l.d != MySQL && l.d != BigQuery && l.d != Snowflake && l.d != Trino
	depth, i := 1, l.i+2
	for ; i < len(l.s) && depth > 0; i++ {
		switch {
		case strings.HasPrefix(l.s[i:], "*/"):
			depth--
			i++
		case nested && strings.HasPrefix(l.s[i:], "/*"):
			depth++
			i++
		}
	}
	if depth > 0 {
		l.bad()
		return true
	}
	l.skipTo(i)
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
	if three := strings.Repeat(string(quote), 3); l.d == BigQuery && strings.HasPrefix(l.s[i:], three) {
		if n := strings.Index(l.s[i+3:], three); n >= 0 && !strings.Contains(l.s[i:i+3+n], `\`) {
			l.add(stringToken, l.s[i+3:i+3+n], i+6+n)
		} else {
			l.bad()
		}
		return
	}
	backslash := l.d == MySQL || l.d == Snowflake || l.d == BigQuery || prefix == "e"
	text, end := l.quoted(i, quote, backslash)
	switch {
	case end < 0 || prefix == "u&":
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
	percentArg = regexp.MustCompile(`^%(?:s|\(\w+\)s)`)
	braceName  = regexp.MustCompile(`^\{\w*\}`)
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
		if end < len(l.s) && l.s[end] == '&' && prefix == "u" && end+1 < len(l.s) && (l.s[end+1] == '\'' || l.s[end+1] == '"') {
			l.bad()
		} else if end < len(l.s) && (l.s[end] == '\'' || l.s[end] == '"' && l.d == BigQuery) && slices.Contains([]string{"n", "e", "b", "x", "r", "rb", "br"}, prefix) {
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

func (l *lexer) symbol(c byte) {
	rest := l.s[l.i:]
	following := func(n int) byte {
		if n < len(rest) {
			return rest[n]
		}
		return 0
	}
	letter := func(b byte) bool { return b == '_' || b|0x20 >= 'a' && b|0x20 <= 'z' }
	switch {
	case l.has("{{"):
		l.template()
	case l.has("${"):
		if end := l.upTo(2, "}"); end >= 0 {
			l.add(paramToken, "", end)
		} else {
			l.bad()
		}
	case c == '{' && braceName.MatchString(rest):
		l.add(paramToken, "", l.i+len(braceName.FindString(rest)))
	case c == '$':
		tag := dollarTag.FindString(rest)
		end := l.wordEnd(l.i + 1)
		switch {
		case tag != "" && (l.d == PostgreSQL || l.d == Snowflake || l.d == ""):
			if end := l.upTo(len(tag), tag); end >= 0 {
				l.add(stringToken, l.s[l.i+len(tag):end-len(tag)], end)
			} else {
				l.bad()
			}
		case strings.HasPrefix(rest, "$__") && end < len(l.s) && l.s[end] == '(':
			l.add(wordToken, l.s[l.i:end], end)
		case end > l.i+1:
			l.add(paramToken, "", end)
		default:
			l.bad()
		}
	case c == '%' && !l.afterValue() && percentArg.MatchString(rest):
		l.add(paramToken, "", l.i+len(percentArg.FindString(rest)))
	case c == '@' && (letter(following(1)) || following(1) == '@' && letter(following(2))):
		l.add(paramToken, "", l.wordEnd(l.i+2))
	case c == '?' && !l.afterValue():
		l.add(paramToken, "", l.i+1)
	case c == ':' && following(1) != ':' && following(1) != '=' && (l.d != Snowflake || !l.afterValue()):
		switch n := following(1); {
		case letter(n) || n >= '0' && n <= '9':
			l.add(paramToken, "", l.wordEnd(l.i+1))
		case n == '\'' || n == '"':
			if _, end := l.quoted(l.i+1, n, false); end >= 0 {
				l.add(paramToken, "", end)
				return
			}
			l.bad()
		default:
			l.add(opToken, ":", l.i+1)
		}
	default:
		for _, op := range operators {
			if l.has(op) {
				l.add(opToken, op, l.i+len(op))
				return
			}
		}
		if strings.IndexByte("+-*/%=<>(),.[];:~^&|", c) >= 0 {
			l.add(opToken, string(c), l.i+1)
			return
		}
		_, n := utf8.DecodeRuneInString(rest)
		l.add(badToken, "", l.i+n)
	}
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

// split parts tokens into statements, at semicolons and in SQL Server at GO on a line of its own and behind the short statements people leave without a semicolon.
func split(toks []token, d Dialect) [][]token {
	var out [][]token
	from := 0
	cut := func(to int) {
		if to > from {
			out = append(out, toks[from:to])
		}
	}
	for i, t := range toks {
		first := i == 0 || toks[i-1].line < t.line
		if t.is(";") || d == SQLServer && t.is("go") && first && (i+1 == len(toks) || toks[i+1].line > t.line) {
			cut(i)
			from = i + 1
			continue
		}
		if d == SQLServer && first && i > from && (short[toks[from].low] && begins[t.low] && toks[i-1].kind != opToken && !toks[i-1].is("for") || toks[from].is("use")) {
			cut(i)
			from = i
		}
	}
	cut(len(toks))
	return out
}

var (
	short  = wordSet(`use declare set print drop truncate`)
	begins = wordSet(`select with insert declare set use drop create truncate print if`)
)

// queryStart is where the query in a statement starts, or -1 when the statement is none. A query that fills a table or defines a view counts.
func queryStart(toks []token) int {
	first := 0
	for first < len(toks) && toks[first].is("(") {
		first++
	}
	if first == len(toks) {
		return -1
	}
	switch toks[first].low {
	case "select", "with":
		return 0
	case "copy":
		// COPY (SELECT …) TO
		if len(toks) > 2 && toks[1].is("(") {
			return 1
		}
		return -1
	case "create", "insert", "replace":
	default:
		return -1
	}
	made := slices.ContainsFunc(toks[:min(len(toks), 12)], func(t token) bool {
		return t.is("view") || t.is("table") || t.is("into") || t.is("overwrite")
	})
	routine := slices.ContainsFunc(toks[:min(len(toks), 6)], func(t token) bool {
		return t.is("procedure") || t.is("function") || t.is("trigger") || t.is("proc") || t.is("rule") || t.is("event") || t.is("task")
	})
	if !made || routine {
		return -1
	}
	depth := 0
	for i, t := range toks {
		switch {
		case t.is("("):
			depth++
			// CREATE TABLE t AS (SELECT
			if i+1 < len(toks) && (toks[i+1].is("select") || toks[i+1].is("with")) {
				return i
			}
		case t.is(")"):
			depth--
		case depth == 0 && t.is("select"), depth == 0 && t.is("with") && i+2 < len(toks) && (toks[i+1].is("recursive") || toks[i+1].name() && (toks[i+2].is("as") || toks[i+2].is("(")) && !toks[i+1].is("schema") && !toks[i+1].is("schemabinding")) && !toks[min(i+2, len(toks)-1)].is("no"):
			return i
		}
	}
	return -1
}

func fingerprint(toks []token) uint64 {
	h := fnv.New64a()
	is := func(i int, words ...string) bool {
		return i >= 0 && i < len(toks) && slices.ContainsFunc(words, func(w string) bool { return toks[i].is(w) })
	}
	isValue := func(i int) bool {
		if i < 0 || i >= len(toks) {
			return false
		}
		k := toks[i].kind
		return k == stringToken || k == numberToken || k == paramToken || is(i, "null", "true", "false") && !is(i-1, "is", "not")
	}
	value := false
	for i, t := range toks {
		// A sign or the word DATE before a value is part of it
		sign := is(i, "-", "+") && (i == 0 || toks[i-1].kind == opToken && !is(i-1, ")", "]") || toks[i-1].kind == wordToken && reserved[toks[i-1].low])
		if (sign || t.kind == wordToken && typeWords[t.low]) && isValue(i+1) {
			continue
		}
		if isValue(i) {
			// A longer list of values is the same statement
			if !value {
				h.Write([]byte("?\x00"))
			}
			value = true
			continue
		}
		if value && t.is(",") && (isValue(i+1) || is(i+1, "-", "+") || i+1 < len(toks) && typeWords[toks[i+1].low] && isValue(i+2)) {
			continue
		}
		value = false
		h.Write([]byte(strings.ToLower(t.text) + strings.ToLower(strings.Join(t.parts, ".")) + "\x00"))
	}
	return h.Sum64()
}
