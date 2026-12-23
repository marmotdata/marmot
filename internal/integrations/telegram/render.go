package telegram

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// live matches what Telegram's apps make live beyond addresses and mentions: a command, which a tap sends as the reader's own, a hashtag, a cashtag, a phone number and a card number.
var live = regexp.MustCompile(`(?:^|[^A-Za-z0-9_/])(/[A-Za-z0-9_]+)|([\p{L}\p{M}\p{N}_]*[#＃][\p{L}\p{M}\p{N}_#＃]*[\p{L}_][\p{L}\p{M}\p{N}_#＃]*)|(?:^|[^A-Za-z0-9_])(\$[A-Z]{1,8})|(\+\d[\d ()-]{5,}\d)|(?:^|\D)(\d{4}(?:[ -]?\d{4}){2}[ -]?\d{1,7})`)

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// rendered is a message as Telegram takes it.
type rendered struct {
	html string
	// size is what Telegram counts: the text without its markup, in UTF-16 units.
	size int
	keys *keyboard
}

// writer builds HTML and counts what a reader sees of it.
type writer struct {
	b    strings.Builder
	size int
}

func (w *writer) text(s string) {
	w.b.WriteString(escaper.Replace(s))
	for _, r := range s {
		w.size += utf16.RuneLen(r)
	}
}

func (w *writer) tagged(open, s, end string) {
	w.b.WriteString(open)
	w.text(s)
	w.b.WriteString(end)
}

// linkable reports whether Telegram takes an address as a link. It refuses a host without a dot, such as localhost, so those are shown for copying.
func linkable(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.Contains(strings.Trim(u.Hostname(), "."), ".")
}

func (w *writer) spans(spans []chat.Span, always chat.Format) {
	for _, s := range spans {
		if s.Text == "" {
			continue
		}
		if s.Format&chat.Code != 0 {
			// Code never stands inside another format, so it needs no nesting.
			w.tagged("<code>", s.Text, "</code>")
			continue
		}
		var open, end string
		for _, t := range []struct {
			format chat.Format
			tag    string
		}{{chat.Bold, "b"}, {chat.Italic, "i"}, {chat.Strike, "s"}} {
			if (s.Format|always)&t.format != 0 {
				open, end = open+"<"+t.tag+">", "</"+t.tag+">"+end
			}
		}
		switch {
		case s.URL != "" && linkable(s.URL):
			open, end = open+`<a href="`+escaper.Replace(s.URL)+`">`, "</a>"+end
		case s.URL != "" && s.URL != s.Text:
			w.tagged(open, s.Text, end)
			w.text(" (")
			w.tagged("<code>", s.URL, "</code>")
			w.text(")")
			continue
		case s.URL != "":
			open, end = "<code>", "</code>"
		}
		w.tagged(open, s.Text, end)
	}
}

// markup writes text in the shared markup as Telegram's HTML.
func (w *writer) markup(text, linkBase string) {
	quoted := false
	for i, bl := range chat.Parse(text, chat.ParseOptions{LinkBase: linkBase, Literal: live}) {
		if quoted && bl.Kind != chat.Quoted {
			w.b.WriteString("</blockquote>")
			quoted = false
		}
		if i > 0 {
			w.text("\n")
		}
		switch bl.Kind {
		case chat.Pre:
			open, end := "<pre>", "</pre>"
			if bl.Lang != "" {
				open, end = `<pre><code class="language-`+escaper.Replace(bl.Lang)+`">`, "</code></pre>"
			}
			w.tagged(open, bl.Text, end)
		case chat.Heading:
			w.spans(bl.Spans, chat.Bold)
		case chat.Quoted:
			if !quoted {
				w.b.WriteString("<blockquote>")
				quoted = true
			}
			w.spans(bl.Spans, 0)
		case chat.Line:
			w.spans(bl.Spans, 0)
		}
	}
	if quoted {
		w.b.WriteString("</blockquote>")
	}
}

// textSize counts text as Telegram does.
func textSize(text, linkBase string) int {
	var w writer
	w.markup(text, linkBase)
	return w.size
}

// cardText writes a card in the shared markup, with its own values escaped. The tone is left out, since a Telegram message has no accent.
func cardText(c *chat.Card) string {
	var parts []string
	if t := chat.PlainText(c.Title); t != "" {
		parts = append(parts, "**"+chat.Escape(t)+"**")
	}
	if b := strings.TrimSpace(c.Body); b != "" {
		parts = append(parts, b)
	}
	var lines []string
	for _, f := range c.Fields {
		value := chat.CodeSpan(f.Value)
		if f.URL != "" {
			value = chat.Link(f.Value, f.URL)
		}
		if l := chat.PlainText(f.Label); l != "" {
			value = chat.Escape(l) + ": " + value
		}
		lines = append(lines, value)
	}
	if len(lines) > 0 {
		parts = append(parts, strings.Join(lines, "\n"))
	}
	if t := c.Table; t != nil {
		parts = append(parts, chat.CodeBlock(t.Text()))
		if m := t.MoreRows(); m != "" {
			parts = append(parts, m)
		}
	}
	return strings.Join(parts, "\n\n")
}

// compose writes a whole message. A card and its text are one message with the buttons under it.
func compose(out chat.Outgoing) rendered {
	var w writer
	if strings.TrimSpace(out.Text) != "" {
		w.markup(strings.Trim(out.Text, "\n"), out.LinkBase)
	}
	gap := func() {
		if w.size > 0 {
			w.text("\n\n")
		}
	}
	if out.Card != nil {
		if t := cardText(out.Card); t != "" {
			gap()
			w.markup(t, out.LinkBase)
		}
	}
	var keys [][]key
	width := 0
	for _, b := range out.Links() {
		k := key{Text: chat.PlainText(b.Label)}
		switch {
		case b.URL == "":
			k.Data = chat.ButtonData(b.ID)
		case linkable(b.URL):
			k.URL = b.URL
		default:
			gap()
			w.text(k.Text + ": ")
			w.tagged("<code>", b.URL, "</code>")
			continue
		}
		switch b.Style {
		case chat.StylePrimary:
			k.Style = "primary"
		case chat.StyleDanger:
			k.Style = "danger"
		case chat.StyleDefault:
		}
		n := utf8.RuneCountInString(k.Text)
		last := len(keys) - 1
		// Buttons share a row while their labels can still be read on a phone.
		if last >= 0 && len(keys[last]) < 3 && width+n <= 30 {
			keys[last] = append(keys[last], k)
			width += n
			continue
		}
		keys, width = append(keys, []key{k}), n
	}
	r := rendered{html: w.b.String(), size: w.size}
	if len(keys) > 0 {
		r.keys = &keyboard{Rows: keys}
	}
	return r
}

// check refuses what is over once everything is one message.
func check(out chat.Outgoing) error {
	r := compose(out)
	if r.size == 0 {
		return chat.ErrEmpty
	}
	if r.size > maxText {
		return &chat.TooLargeError{What: "message", Size: r.size, Max: maxText}
	}
	return nil
}
