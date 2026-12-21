package guru

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// appHost is where Guru serves cards, folders and collections to people.
const appHost = "app.getguru.com"

// htmlToMarkdown turns a card's HTML content into Markdown: headings as #, list items as -, bold and italic marks, inline code in backticks, code blocks fenced, links as [text](url) for https links, and paragraphs on lines of their own. Scripts, styles, images and every attribute but a link's href are dropped. It also returns every link's href, relative ones included, so card links can be resolved.
func htmlToMarkdown(src string) (string, []string) {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	var hrefs []string
	skip := 0
	pre := 0
	var href string
	var linkText strings.Builder
	inLink := false
	newline := func(n int) {
		s := b.String()
		if len(strings.TrimSpace(s)) == 0 {
			return
		}
		have := len(s) - len(strings.TrimRight(s, "\n"))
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
			return tidy(b.String()), hrefs
		case html.TextToken:
			if skip > 0 {
				continue
			}
			raw := string(z.Text())
			if raw == "" {
				continue
			}
			if pre > 0 {
				write(raw)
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
			case "script", "style", "head", "title", "iframe", "object", "svg":
				if tt == html.StartTagToken {
					skip++
				} else if end && skip > 0 {
					skip--
				}
			case "br":
				write("\n")
			case "pre":
				if tt == html.StartTagToken {
					newline(2)
					pre++
					b.WriteString("```\n")
				} else if end && pre > 0 {
					pre--
					if !strings.HasSuffix(b.String(), "\n") {
						b.WriteByte('\n')
					}
					b.WriteString("```")
					newline(2)
				}
			case "code":
				if pre == 0 && tt != html.SelfClosingTagToken {
					write("`")
				}
			case "strong", "b":
				if tt != html.SelfClosingTagToken {
					write("**")
				}
			case "em", "i":
				if tt != html.SelfClosingTagToken {
					write("*")
				}
			case "p", "div", "table", "tr", "blockquote", "ul", "ol", "section", "article", "hr":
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
						if string(k) == "href" {
							href = strings.TrimSpace(string(v))
						}
					}
					if href != "" {
						hrefs = append(hrefs, href)
					}
					inLink = true
					linkText.Reset()
				} else if inLink {
					inLink = false
					t := strings.TrimSpace(linkText.String())
					shown := markdownHref(href)
					switch {
					case shown != "" && t != "" && t != shown:
						b.WriteString("[" + t + "](" + shown + ")")
					case shown != "" && t == "":
						b.WriteString(shown)
					default:
						b.WriteString(t)
					}
				}
			}
		}
	}
}

// markdownHref is the address a Markdown link may show: an https address without spaces or brackets, and without its query or fragment, so no token or tracking value carried in one reaches the catalog. A relative link to a Guru card is made absolute.
func markdownHref(href string) string {
	if strings.HasPrefix(href, "/card/") {
		href = "https://" + appHost + href
	}
	if !strings.HasPrefix(href, "https://") || strings.ContainsAny(href, " ()<>") {
		return ""
	}
	return cleanURL(href)
}

// cardLinkKey reads the card a link points at: the first segment after /card/ in an address on app.getguru.com or a relative /card/ path. Guru's card addresses carry the card's short slug ID there, or its ID; it returns "" for any other link.
func cardLinkKey(href string) string {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return ""
	}
	if u.Host != "" && !strings.EqualFold(u.Host, appHost) {
		return ""
	}
	if u.Host == "" && u.Scheme != "" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "card" || !idPattern.MatchString(parts[1]) {
		return ""
	}
	return parts[1]
}

// slugKey is the short ID at the start of a card's slug, such as iGEr5Eyc in "iGEr5Eyc/Onboarding-checklist".
func slugKey(slug string) string {
	key, _, _ := strings.Cut(strings.Trim(slug, "/"), "/")
	if !idPattern.MatchString(key) {
		return ""
	}
	return key
}

// tidy trims each line outside code blocks, drops control characters and keeps at most one blank line in a row.
func tidy(s string) string {
	s = stripControl(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank, fenced := false, false
	for _, l := range lines {
		if strings.TrimSpace(l) == "```" {
			fenced = !fenced
			out = append(out, "```")
			blank = false
			continue
		}
		if fenced {
			out = append(out, strings.TrimRight(l, " \t"))
			continue
		}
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

// stripControl drops control characters other than line breaks and tabs, and invalid UTF-8.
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

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' }

// cleanURL keeps an http or https address without its query, fragment or user info.
func cleanURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	u.RawQuery, u.Fragment, u.User, u.RawFragment, u.ForceQuery = "", "", nil, "", false
	return u.String()
}

// appURL is the address of a Guru object in the web app, from its kind (card, folders, collections) and slug.
func appURL(kind, slug string) string {
	slug = strings.Trim(strings.TrimSpace(slug), "/")
	if slug == "" || strings.ContainsAny(slug, " ?#\\") || strings.Contains(slug, "..") {
		return ""
	}
	return cleanURL("https://" + appHost + "/" + kind + "/" + slug)
}

// mustJSON encodes v without escaping HTML, so text keeps its length.
func mustJSON(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}
