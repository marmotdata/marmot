package alation

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// richText is an Alation rich text field, such as a description or a document's body, which Alation stores as HTML, parsed once for its Markdown and its plain text. Adapted from plugins/bookstack.
type richText struct {
	root *html.Node
}

func parseHTML(s string) richText {
	nodes, err := html.ParseFragment(strings.NewReader(s), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	if err == nil {
		for _, n := range nodes {
			root.AppendChild(n)
		}
	}
	return richText{root: root}
}

// markdown converts the text to Markdown: headings, paragraphs, emphasis, links, images, code, lists, quotes and simple tables. Anything else keeps its text.
func (c richText) markdown() string {
	m := &mdWriter{}
	m.blocks(c.root, "")
	out := dropQuoteTrailers(m.b.String())
	return strings.TrimSpace(collapseBlankLines.ReplaceAllString(out, "\n\n"))
}

// firstParagraph is the text's first paragraph as plain text, on one line and capped. Text with no paragraph markup is taken whole.
func (c richText) firstParagraph() string {
	var found string
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		if n.Type == html.ElementNode && (n.DataAtom == atom.P || isHeading(n)) {
			if t := oneLine(textOf(n)); t != "" {
				found = t
				return true
			}
			return false
		}
		if n.Type == html.ElementNode && (n.DataAtom == atom.Aside || n.DataAtom == atom.Blockquote || n.DataAtom == atom.Pre) {
			return false
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			if walk(ch) {
				return true
			}
		}
		return false
	}
	walk(c.root)
	if found == "" {
		found = oneLine(textOf(c.root))
	}
	return capText(found, maxDescription)
}

var (
	collapseBlankLines = regexp.MustCompile(`\n{3,}`)
	spaces             = regexp.MustCompile(`\s+`)
	bareQuote          = regexp.MustCompile(`^[> ]*>$`)
)

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for c := range strings.FieldsSeq(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func isHeading(n *html.Node) bool {
	switch n.DataAtom {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		return true
	}
	return false
}

// textOf is the text inside n, without markup.
func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch {
		case n.Type == html.TextNode:
			b.WriteString(n.Data)
		case n.Type == html.ElementNode && n.DataAtom == atom.Br:
			b.WriteString("\n")
		case n.Type == html.ElementNode && (n.DataAtom == atom.Script || n.DataAtom == atom.Style):
		default:
			for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
				walk(ch)
			}
		}
	}
	walk(n)
	return stripControl(b.String())
}

type mdWriter struct {
	b strings.Builder
}

// blocks writes n's children as Markdown blocks, each line prefixed, for quotes and list items.
func (m *mdWriter) blocks(n *html.Node, prefix string) {
	var inline strings.Builder
	flush := func() {
		if t := strings.TrimSpace(inline.String()); t != "" {
			m.para(prefix, t)
		}
		inline.Reset()
	}
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.ElementNode && isBlock(ch) {
			flush()
			m.block(ch, prefix)
			continue
		}
		inline.WriteString(inlineMD(ch))
	}
	flush()
}

func (m *mdWriter) para(prefix, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		m.b.WriteString(strings.TrimRight(prefix+strings.TrimSpace(line), " ") + "\n")
	}
	m.b.WriteString(strings.TrimRight(prefix, " ") + "\n")
}

func isBlock(n *html.Node) bool {
	switch n.DataAtom {
	case atom.P, atom.Div, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Ul, atom.Ol, atom.Pre,
		atom.Blockquote, atom.Aside, atom.Table, atom.Hr, atom.Details, atom.Summary, atom.Section, atom.Article, atom.Header, atom.Footer:
		return true
	}
	return false
}

func (m *mdWriter) block(n *html.Node, prefix string) {
	switch n.DataAtom {
	case atom.P, atom.Summary:
		if t := strings.TrimSpace(inlineChildren(n)); t != "" {
			m.para(prefix, t)
		}
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		level, _ := strconv.Atoi(n.Data[1:])
		if t := oneLine(inlineChildren(n)); t != "" {
			m.para(prefix, strings.Repeat("#", level)+" "+t)
		}
	case atom.Hr:
		m.para(prefix, "---")
	case atom.Pre:
		lang := ""
		code := n
		if c := n.FirstChild; c != nil && c.Type == html.ElementNode && c.DataAtom == atom.Code {
			code = c
			for cl := range strings.FieldsSeq(attr(c, "class")) {
				for _, prefix := range []string{"language-", "lang-"} {
					if l, ok := strings.CutPrefix(cl, prefix); ok && l != "auto" && l != "plaintext" {
						lang = l
					}
				}
			}
		}
		text := strings.TrimRight(textOf(code), "\n")
		fence := "```"
		for strings.Contains(text, fence) {
			fence += "`"
		}
		m.para(prefix, fence+lang+"\n"+text+"\n"+fence)
	case atom.Ul, atom.Ol:
		m.list(n, prefix)
	case atom.Blockquote:
		m.blocks(n, prefix+"> ")
	case atom.Table:
		m.table(n, prefix)
	default:
		m.blocks(n, prefix)
	}
}

func (m *mdWriter) list(n *html.Node, prefix string) {
	i := 0
	for li := n.FirstChild; li != nil; li = li.NextSibling {
		if li.Type != html.ElementNode || li.DataAtom != atom.Li {
			continue
		}
		i++
		marker := "- "
		if n.DataAtom == atom.Ol {
			marker = strconv.Itoa(i) + ". "
		}
		var inline strings.Builder
		var nested []*html.Node
		for ch := li.FirstChild; ch != nil; ch = ch.NextSibling {
			if ch.Type == html.ElementNode && isBlock(ch) {
				if ch.DataAtom == atom.P {
					inline.WriteString(inlineChildren(ch) + " ")
					continue
				}
				nested = append(nested, ch)
				continue
			}
			inline.WriteString(inlineMD(ch))
		}
		m.b.WriteString(prefix + marker + oneLine(inline.String()) + "\n")
		inner := &mdWriter{}
		for _, ch := range nested {
			inner.block(ch, prefix+strings.Repeat(" ", len(marker)))
		}
		if s := strings.TrimRight(inner.b.String(), "\n "); s != "" {
			m.b.WriteString(s + "\n")
		}
	}
	m.b.WriteString(strings.TrimRight(prefix, " ") + "\n")
}

func (m *mdWriter) table(n *html.Node, prefix string) {
	var rows [][]string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == atom.Tr {
			var row []string
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && (c.DataAtom == atom.Td || c.DataAtom == atom.Th) {
					row = append(row, strings.ReplaceAll(oneLine(inlineChildren(c)), "|", `\|`))
				}
			}
			rows = append(rows, row)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	if len(rows) == 0 {
		return
	}
	width := 0
	for _, r := range rows {
		width = max(width, len(r))
	}
	var b strings.Builder
	for i, r := range rows {
		for len(r) < width {
			r = append(r, "")
		}
		b.WriteString("| " + strings.Join(r, " | ") + " |\n")
		if i == 0 {
			b.WriteString("|" + strings.Repeat(" --- |", width) + "\n")
		}
	}
	m.para(prefix, strings.TrimRight(b.String(), "\n"))
}

func inlineChildren(n *html.Node) string {
	var b strings.Builder
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		b.WriteString(inlineMD(ch))
	}
	return b.String()
}

// inlineMD converts inline HTML to Markdown on one line, line breaks kept.
func inlineMD(n *html.Node) string {
	switch n.Type {
	case html.TextNode:
		return spaces.ReplaceAllString(stripControl(n.Data), " ")
	case html.ElementNode:
	default:
		return ""
	}
	if isBlock(n) {
		return " " + strings.TrimSpace(inlineChildren(n)) + " "
	}
	switch n.DataAtom {
	case atom.Br:
		return "\n"
	case atom.Strong, atom.B:
		return wrap("**", inlineChildren(n))
	case atom.Em, atom.I:
		return wrap("_", inlineChildren(n))
	case atom.Del, atom.S, atom.Strike:
		return wrap("~~", inlineChildren(n))
	case atom.Code:
		t := textOf(n)
		fence := "`"
		for strings.Contains(t, fence) {
			fence += "`"
		}
		return fence + t + fence
	case atom.A:
		text := strings.TrimSpace(inlineChildren(n))
		href := attr(n, "href")
		if href == "" {
			return text
		}
		if text == "" {
			// A heading's anchor link holds no text and points within the page.
			if hasClass(n, "anchor") || strings.HasPrefix(href, "#") {
				return ""
			}
			return "<" + href + ">"
		}
		return "[" + text + "](" + href + ")"
	case atom.Img:
		if hasClass(n, "emoji") {
			return attr(n, "alt")
		}
		return "![" + attr(n, "alt") + "](" + attr(n, "src") + ")"
	case atom.Script, atom.Style, atom.Svg:
		return ""
	}
	return inlineChildren(n)
}

func wrap(mark, s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return s
	}
	lead := s[:len(s)-len(strings.TrimLeft(s, " "))]
	trail := s[len(strings.TrimRight(s, " ")):]
	return lead + mark + t + mark + trail
}

// dropQuoteTrailers blanks the bare > line a quote ends with, where the next line leaves the quote.
func dropQuoteTrailers(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for i, l := range lines {
		if bareQuote.MatchString(l) {
			next := ""
			if i+1 < len(lines) {
				next = lines[i+1]
			}
			if !strings.HasPrefix(next, strings.TrimRight(l, " ")) || bareQuote.MatchString(next) && len(next) < len(l) {
				l = ""
			}
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// stripControl drops control characters other than newlines and tabs, and invalid UTF-8.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// oneLine keeps a title or name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}

// capText cuts s to at most n bytes, on a character boundary.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// plainText turns a rich text value into plain text on one line, capped at n bytes. Plain text without markup comes through unchanged but for whitespace.
func plainText(s string, n int) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	if !strings.ContainsAny(s, "<&") {
		return capText(oneLine(s), n)
	}
	return capText(oneLine(textOf(parseHTML(s).root)), n)
}
