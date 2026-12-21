package productboard

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	// maxExcerpt bounds the start of a description kept as an asset's one-line description.
	maxExcerpt = 500
	// maxDocBytes bounds the description text attached as documentation, as the Notion, Atlassian and Zendesk plugins do.
	maxDocBytes = 128 << 10
)

// excerpt is the start of a description's text on one line, without heading marks, capped at maxExcerpt bytes on a word boundary.
func excerpt(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if t := strings.TrimLeft(l, "#"); len(t) < len(l) && strings.HasPrefix(t, " ") {
			lines[i] = t
		}
	}
	text = oneLine(strings.Join(lines, " "))
	if len(text) <= maxExcerpt {
		return text
	}
	cut := capText(text, maxExcerpt)
	if i := strings.LastIndex(cut, " "); i > maxExcerpt/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

// htmlToText turns the HTML of a description into plain text with light Markdown: headings as #, list items as -, links as [text](url) for https links, and paragraphs on lines of their own. Scripts, styles and every attribute but an https href are dropped.
func htmlToText(src string) string {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	skip := 0
	var href string
	var linkText strings.Builder
	inLink := false
	newline := func(n int) {
		s := b.String()
		have := len(s) - len(strings.TrimRight(s, "\n"))
		if len(strings.TrimSpace(s)) == 0 {
			return
		}
		for ; have < n; have++ {
			b.WriteByte('\n')
		}
	}
	write := func(s string) {
		if inLink {
			linkText.WriteString(s)
			return
		}
		b.WriteString(s)
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			// io.EOF or a malformed document: what was read so far is the text.
			return tidy(b.String())
		case html.TextToken:
			if skip > 0 {
				continue
			}
			raw := string(z.Text())
			if raw == "" {
				continue
			}
			text := strings.Join(strings.Fields(raw), " ")
			if text == "" {
				write(" ")
				continue
			}
			if isSpace(raw[0]) {
				text = " " + text
			}
			if isSpace(raw[len(raw)-1]) {
				text += " "
			}
			write(text)
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, hasAttr := z.TagName()
			tag := string(name)
			end := tt == html.EndTagToken
			switch tag {
			case "script", "style", "head", "title":
				if tt == html.StartTagToken {
					skip++
				} else if end && skip > 0 {
					skip--
				}
			case "br":
				write("\n")
			case "p", "div", "table", "tr", "blockquote", "pre", "ul", "ol", "section", "article":
				newline(2)
			case "h1", "h2", "h3", "h4", "h5", "h6":
				newline(2)
				if !end {
					b.WriteString(strings.Repeat("#", int(tag[1]-'0')) + " ")
				}
			case "li":
				newline(1)
				if !end {
					b.WriteString("- ")
				}
			case "td", "th":
				if !end {
					write(" ")
				}
			case "a":
				if !end {
					href = ""
					for hasAttr {
						var k, v []byte
						k, v, hasAttr = z.TagAttr()
						if string(k) == "href" && strings.HasPrefix(string(v), "https://") && !strings.ContainsAny(string(v), " ()<>") {
							href = string(v)
						}
					}
					inLink = true
					linkText.Reset()
				} else if inLink {
					inLink = false
					t := strings.TrimSpace(linkText.String())
					switch {
					case href != "" && t != "" && t != href:
						b.WriteString("[" + t + "](" + href + ")")
					case href != "":
						b.WriteString(href)
					default:
						b.WriteString(t)
					}
				}
			}
		}
	}
}

// tidy trims each line, drops control characters and keeps at most one blank line in a row.
func tidy(s string) string {
	s = stripControl(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			if !blank && len(out) > 0 {
				out = append(out, "")
			}
			blank = true
			continue
		}
		blank = false
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// stripControl drops control characters but line breaks and tabs.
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

// oneLine keeps a name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}

// capText cuts s to at most n bytes on a character boundary.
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

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' }

var emailAddr = regexp.MustCompile(`(?i)(mailto:)?[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)

// descriptionMarkdown turns a description's HTML into the documentation kept: light Markdown with every email address removed, so a customer or colleague quoted in a feature is kept by name at most, capped at maxDocBytes.
func descriptionMarkdown(src string) string {
	text := emailAddr.ReplaceAllString(htmlToText(src), "[email removed]")
	return capText(text, maxDocBytes)
}
