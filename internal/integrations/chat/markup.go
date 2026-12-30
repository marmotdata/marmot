package chat

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Format is how a piece of text looks.
type Format uint8

// Formats, which combine, except that code is never anything else as well.
const (
	Bold Format = 1 << iota
	Italic
	Strike
	Code
)

// Span is a run of text in one format. Text is what a reader sees, with no markup left in it: a platform escapes it and adds nothing.
type Span struct {
	Text   string
	Format Format
	// URL is a page under the LinkBase, or empty.
	URL string
}

// BlockKind is what a line of text is.
type BlockKind uint8

// Kinds of block.
const (
	Line BlockKind = iota
	Heading
	Quoted
	// Pre is a code block, or a table, which no platform draws in text.
	Pre
)

// Block is one line of text, or one code block.
type Block struct {
	Kind  BlockKind
	Spans []Span
	// Text and Lang are a code block's.
	Text string
	Lang string
}

// ParseOptions says how text is read.
type ParseOptions struct {
	// LinkBase is the one address text may link to.
	LinkBase string
	// Literal matches what this platform would turn into something live by itself, beyond addresses and mentions, such as a command. It is shown as code: the first group that matched when it has groups, so that it can look at what stands before.
	Literal *regexp.Regexp
}

// Parse reads the markup every message is written in: the common part of Markdown, which is bold, italic, struck out, inline code, code blocks, headings, quotes, lists and links, with a backslash before a character that is meant as it is. A table becomes a code block. What is left as text can start nothing on a platform that escapes it: an address outside LinkBase, a bare domain, an email address and an @mention are shown as code, because chat apps make those live wherever they stand, and invisible characters are dropped.
func Parse(text string, o ParseOptions) []Block {
	var out []Block
	base := linkBase(o.LinkBase)
	lines := strings.Split(clean(text), "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if n, lang, ok := fenceStart(line); ok {
			j := i + 1
			for j < len(lines) && !fenceEnd(lines[j], n) {
				j++
			}
			out = append(out, Block{Kind: Pre, Lang: lang, Text: strings.Join(lines[i+1:min(j, len(lines))], "\n")})
			i = j
			continue
		}
		if tableRow(line) {
			j := i
			var rows []string
			for ; j < len(lines) && tableRow(lines[j]); j++ {
				if !tableRule.MatchString(lines[j]) {
					rows = append(rows, unescape(strings.Trim(strings.TrimSpace(lines[j]), "|")))
				}
			}
			for k := range rows {
				rows[k] = strings.TrimSpace(strings.NewReplacer("`", "", "**", "").Replace(rows[k]))
			}
			out = append(out, Block{Kind: Pre, Text: strings.Join(rows, "\n")})
			i = j - 1
			continue
		}
		kind, lead, rest := linePrefix(line)
		p := &inline{base: base}
		spans := p.parse(rest, 0)
		if lead != "" {
			spans = append([]Span{{Text: lead}}, spans...)
		}
		out = append(out, Block{Kind: kind, Spans: neutralise(spans, base, o.Literal)})
	}
	return out
}

// Visible is the text a reader sees, without formatting.
func Visible(text, linkBase string) string {
	var b strings.Builder
	for i, bl := range Parse(text, ParseOptions{LinkBase: linkBase}) {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(bl.Text)
		for _, s := range bl.Spans {
			b.WriteString(s.Text)
		}
	}
	return b.String()
}

// Escape writes one line of plain text so that Parse reads no markup in it.
func Escape(s string) string {
	var b strings.Builder
	for _, r := range oneLine(s) {
		if escapable(r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// CodeSpan writes a value as inline code, where a platform shows it exactly as it is.
func CodeSpan(s string) string {
	s = strings.ReplaceAll(oneLine(s), "`", "'")
	if strings.TrimSpace(s) == "" {
		return "` `"
	}
	return "`" + s + "`"
}

// CodeBlock writes text as a code block.
func CodeBlock(s string) string {
	return "```\n" + strings.ReplaceAll(strings.Trim(clean(s), "\n"), "```", "'''") + "\n```"
}

// linkEscaper keeps an address from ending its link early.
var linkEscaper = strings.NewReplacer("(", "%28", ")", "%29", " ", "%20", "<", "%3C", ">", "%3E", "\n", "")

// Link writes a link to one of this Marmot's pages. The label may come from data; the address is the server's own.
func Link(label, address string) string {
	return "[" + Escape(PlainText(label)) + "](" + linkEscaper.Replace(address) + ")"
}

// PlainText is a value as one line of plain text, for a place that shows no markup, such as a title or a label.
func PlainText(s string) string { return strings.TrimSpace(oneLine(s)) }

func oneLine(s string) string { return strings.ReplaceAll(clean(s), "\n", " ") }

// clean drops control and invisible characters, which can hide or reorder what is read. The joiners stay: scripts and emoji need them.
func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\u200d' || r == '\u200c':
			return r
		case r == '\t':
			return ' '
		case r == '\r' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			return '\n'
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

func escapable(r rune) bool {
	return r > ' ' && r < 0x7f && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && escapable(rune(s[i+1])) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

var (
	langPattern = regexp.MustCompile(`^[A-Za-z0-9+#_.-]{1,32}$`)
	tableRule   = regexp.MustCompile(`^\s*\|[\s|:-]*-[\s|:-]*$`)
	bullet      = regexp.MustCompile(`^( *)[-*+] +`)
	heading     = regexp.MustCompile(`^#{1,6} +`)
	quoteMark   = regexp.MustCompile(`^(?:> ?)+`)
)

// fenceStart reads the line that opens a code block: how many backticks, and the language.
func fenceStart(line string) (n int, lang string, ok bool) {
	t := strings.TrimSpace(line)
	rest := strings.TrimLeft(t, "`")
	n = len(t) - len(rest)
	if n < 3 || strings.Contains(rest, "`") {
		return 0, "", false
	}
	if f := strings.Fields(rest); len(f) > 0 && langPattern.MatchString(f[0]) {
		lang = f[0]
	}
	return n, lang, true
}

func fenceEnd(line string, n int) bool {
	t := strings.TrimSpace(line)
	return len(t) >= n && strings.Trim(t, "`") == ""
}

func tableRow(line string) bool {
	t := strings.TrimSpace(line)
	return len(t) > 2 && t[0] == '|' && t[len(t)-1] == '|'
}

// linePrefix takes off what makes a line a heading, a quote or a list item. lead is shown in place of a list marker.
func linePrefix(line string) (kind BlockKind, lead, rest string) {
	if m := heading.FindString(line); m != "" {
		return Heading, "", strings.TrimRight(line[len(m):], "# ")
	}
	if m := quoteMark.FindString(line); m != "" {
		kind, line = Quoted, line[len(m):]
	}
	if m := bullet.FindStringSubmatch(line); m != nil {
		return kind, m[1] + "• ", line[len(m[0]):]
	}
	return kind, "", line
}

// piece is a stretch of a line's source that belongs together, for cutting a line without breaking its markup.
type piece struct {
	start, end int
	// open and close are the marks around it. Empty means that it is never cut.
	open, close string
}

// inline reads one line.
type inline struct {
	base   *url.URL
	pieces []piece
	// unclosed is where the first mark that was opened and not closed stands, plus one; 0 when every mark is closed.
	unclosed int
	// steps counts the characters looked at, looks ahead included, so that a test can tell that reading stays linear.
	steps int
}

func (p *inline) open(at int) {
	if p.unclosed == 0 || at+1 < p.unclosed {
		p.unclosed = at + 1
	}
}

func (p *inline) parse(s string, at int) []Span { return p.span(s, at, 0) }

// span reads s, which starts at offset at of the line, inside the formats in f. A mark whose end was once looked for in vain is not looked for again, which keeps reading a line linear.
func (p *inline) span(s string, at int, f Format) []Span {
	var out []Span
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			out = append(out, Span{Text: text.String(), Format: f})
			text.Reset()
		}
	}
	missing := map[string]bool{}
	for i := 0; i < len(s); {
		p.steps++
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && escapable(rune(s[i+1])):
			p.pieces = append(p.pieces, piece{start: at + i, end: at + i + 2})
			text.WriteByte(s[i+1])
			i += 2
			continue
		case c == '\\' && i+1 == len(s):
			p.open(at + i)
		case c == '`':
			n := 1
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			mark := s[i : i+n]
			end := -1
			if !missing[mark] {
				end = p.closeCode(s, i+n, n)
			}
			if end < 0 {
				missing[mark] = true
				p.open(at + i)
				text.WriteString(mark)
				i += n
				continue
			}
			flush()
			out = append(out, Span{Text: s[i+n : end], Format: Code})
			p.pieces = append(p.pieces, piece{start: at + i, end: at + end + n, open: mark, close: mark})
			i = end + n
			continue
		case c == '[':
			label, target, end, cut := p.readLink(s, i)
			if cut {
				p.open(at + i)
			}
			if end > 0 {
				flush()
				out = append(out, p.link(unescape(label), target, f)...)
				p.pieces = append(p.pieces, piece{start: at + i, end: at + end})
				i = end
				continue
			}
		case c == '*' || c == '_' || c == '~':
			run := i
			for run < len(s) && s[run] == c {
				run++
			}
			if run-i > 3 {
				// A longer run is a rule or a drawing.
				text.WriteString(s[i:run])
				i = run
				continue
			}
			mark, format := s[i:i+1], Italic
			if i+1 < len(s) && s[i+1] == c {
				mark, format = s[i:i+2], Bold
				if c == '~' {
					format = Strike
				}
			} else if c == '~' {
				break
			}
			if f&format != 0 || !opens(s, i, len(mark)) {
				if i+len(mark) == len(s) && !wordByte(s, i-1) {
					p.open(at + i)
				}
				text.WriteString(mark)
				i += len(mark)
				continue
			}
			end := -1
			if !missing[mark] {
				end = p.closeMark(s, i+len(mark), mark)
			}
			if end < 0 {
				missing[mark] = true
				p.open(at + i)
				text.WriteString(mark)
				i += len(mark)
				continue
			}
			flush()
			p.pieces = append(p.pieces, piece{start: at + i, end: at + end + len(mark), open: mark, close: mark})
			out = append(out, p.span(s[i+len(mark):end], at+i+len(mark), f|format)...)
			i = end + len(mark)
			continue
		}
		text.WriteByte(c)
		i++
	}
	flush()
	return out
}

// link shows a link to a page of this Marmot as one, and any other as its label with the address beside it.
func (p *inline) link(label, target string, f Format) []Span {
	if strings.TrimSpace(label) == "" {
		label = target
	}
	if to := under(p.base, target); to != "" {
		return []Span{{Text: label, Format: f, URL: to}}
	}
	if label == target {
		return []Span{{Text: target, Format: Code}}
	}
	return []Span{{Text: label + " (", Format: f}, {Text: target, Format: Code}, {Text: ")", Format: f}}
}

func (p *inline) closeCode(s string, from, n int) int {
	for i := from; i < len(s); {
		p.steps++
		if s[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '`' {
			j++
		}
		if j-i == n && i > from {
			return i
		}
		i = j
	}
	return -1
}

// readLink reads [label](address) at i. end is 0 when it is not a link, and cut is true when the text stops before that is known.
func (p *inline) readLink(s string, i int) (label, target string, end int, cut bool) {
	j := i + 1
	for ; j < len(s) && s[j] != ']'; j++ {
		p.steps++
		if s[j] == '[' {
			return "", "", 0, false
		}
		if s[j] == '\\' {
			j++
		}
	}
	if j+1 >= len(s) {
		return "", "", 0, true
	}
	if s[j+1] != '(' {
		return "", "", 0, false
	}
	label = s[i+1 : j]
	k := j + 2
	for ; k < len(s) && s[k] != ')'; k++ {
		p.steps++
		if s[k] == ' ' || s[k] == '(' || s[k] == '<' {
			return "", "", 0, false
		}
	}
	if k >= len(s) {
		return "", "", 0, true
	}
	if k == j+2 {
		return "", "", 0, false
	}
	return label, s[j+2 : k], k + 1, false
}

func wordByte(s string, i int) bool {
	return i >= 0 && i < len(s) && (s[i] >= 0x80 || s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z')
}

func opens(s string, i, n int) bool {
	run := i
	for run < len(s) && s[run] == s[i] {
		run++
	}
	return (run-i == n || run-i == 3 && n == 2) && run < len(s) && s[run] != ' ' && !wordByte(s, i-1)
}

func (p *inline) closeMark(s string, from int, mark string) int {
	n := len(mark)
	for i := from; i+n <= len(s); i++ {
		p.steps++
		switch {
		case s[i] == '\\':
			i++
		case s[i] == '`':
			j := i
			for j < len(s) && s[j] == '`' {
				j++
			}
			if end := p.closeCode(s, j, j-i); end >= 0 && end-j < 4096 {
				i = end + (j - i) - 1
			} else {
				i = j - 1
			}
		case s[i:i+n] == mark:
			run := i
			for run < len(s) && s[run] == mark[0] {
				run++
			}
			// The end of a longer run closes the inner mark first, as in ***both***.
			if (run-i == n || run-i == 3) && i > from && s[i-1] != ' ' && !wordByte(s, run) {
				if run-i == 3 && n == 2 {
					return i + 1
				}
				return i
			}
			i = run - 1
		}
	}
	return -1
}

func linkBase(raw string) *url.URL {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if raw == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil
	}
	return u
}

// under returns the whole address of target when it is a page under base, and nothing otherwise.
func under(base *url.URL, target string) string {
	if base == nil || strings.ContainsAny(target, "\\\"<>|` ") {
		return ""
	}
	u, err := url.Parse(target)
	if err != nil || u.User != nil || u.Opaque != "" {
		return ""
	}
	if u.Scheme == "" && u.Host == "" {
		if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
			return ""
		}
		target = base.String() + target
		if u, err = url.Parse(target); err != nil {
			return ""
		}
	}
	if u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) || slices.Contains(strings.Split(u.Path, "/"), "..") {
		return ""
	}
	if base.Path != "" && u.Path != base.Path && !strings.HasPrefix(u.Path, base.Path+"/") {
		return ""
	}
	return target
}

// live matches what chat apps turn into a link or a mention by themselves: an address with a scheme, anything around an @, a domain and an IP address.
var live = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^\s<>"]+|(?:mailto|tel|sms|tg):[^\s<>"]+|[^\s@<>()\[\]"',;]*[@＠][^\s@＠<>()\[\]"',;]+|(?:[\p{L}\p{M}\p{N}_-]+[.。．｡])+(?:xn--[a-z0-9-]+|\p{L}{2,})(?::\d+)?(?:[/?#][^\s<>"]*)?|\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?(?:/[^\s<>"]*)?`)

// neutralise shows as code whatever a chat app would make live by itself. It looks at what a reader sees rather than at each span, since an app does the same and @**name** reads as a mention.
func neutralise(spans []Span, base *url.URL, literal *regexp.Regexp) []Span {
	var out []Span
	for i := 0; i < len(spans); {
		if spans[i].Format&Code != 0 || spans[i].URL != "" {
			if spans[i].Text != "" {
				out = append(out, spans[i])
			}
			i++
			continue
		}
		j := i
		var b strings.Builder
		for j < len(spans) && spans[j].Format&Code == 0 && spans[j].URL == "" {
			b.WriteString(spans[j].Text)
			j++
		}
		out = append(out, cutLive(spans[i:j], b.String(), base, literal)...)
		i = j
	}
	return out
}

func cutLive(spans []Span, text string, base *url.URL, literal *regexp.Regexp) []Span {
	type mark struct {
		start, end int
		url        string
	}
	var marks []mark
	find := func(re *regexp.Regexp, from, to int) {
		// Each search begins where the last match ends, so that two matches side by side are both found.
		for from < to {
			m := re.FindStringSubmatchIndex(text[from:to])
			if m == nil {
				return
			}
			s, e := from+m[0], from+m[1]
			for g := 2; g < len(m); g += 2 {
				if m[g] >= 0 {
					s, e = from+m[g], from+m[g+1]
					break
				}
			}
			from = max(e, from+1)
			if e = s + len(strings.TrimRight(text[s:e], ".,;:!?)'")); e > s {
				m := mark{start: s, end: e}
				if re == live {
					// A platform's own pattern, such as that of a command, matches no address
					m.url = under(base, text[s:e])
				}
				marks = append(marks, m)
			}
		}
	}
	find(live, 0, len(text))
	if literal != nil {
		from := 0
		for _, m := range slices.Clone(marks) {
			find(literal, from, m.start)
			from = m.end
		}
		find(literal, from, len(text))
		slices.SortFunc(marks, func(a, b mark) int { return a.start - b.start })
	}
	if len(marks) == 0 {
		return spans
	}
	var out []Span
	at, k := 0, 0
	for _, s := range spans {
		end := at + len(s.Text)
		for at < end {
			for k < len(marks) && marks[k].end <= at {
				k++
			}
			stop := end
			if k < len(marks) && marks[k].start <= at {
				// The whole match is shown at once, wherever its formats change.
				m := marks[k]
				if at == m.start {
					piece := Span{Text: text[m.start:m.end], Format: Code}
					if m.url != "" {
						piece = Span{Text: piece.Text, URL: m.url}
					}
					out = append(out, piece)
				}
				at = min(m.end, end)
				continue
			}
			if k < len(marks) {
				stop = min(stop, marks[k].start)
			}
			out = append(out, Span{Text: text[at:stop], Format: s.Format})
			at = stop
		}
	}
	return out
}
