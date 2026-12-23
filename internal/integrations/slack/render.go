package slack

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// maxText is the longest a message's text may be when it is edited: chat.update refuses more, although chat.postMessage takes more. The text is what a phone's notification and a screen reader read, so it holds all that the blocks do, and is what bounds them.
	maxText = 4000
	// maxTitle is a header block's.
	maxTitle = 150
	// linkAction names the buttons that open a page. Slack reports those presses too.
	linkAction = "link"
)

// limits are from Slack's reference pages for chat.update, the header and actions blocks and the button element. A message is at most two rich text blocks, a header and one row of buttons, so the 50 blocks a message may have are never reached.
var limits = chat.Limits{
	Text: maxText, Size: func(text, linkBase string) int { return size(escape(chat.Visible(text, linkBase))) },
	Title: maxTitle, Body: maxText, FieldLabel: maxText, FieldValue: maxText, Card: maxText,
	Buttons: 25, ButtonLabel: 75, ButtonBytes: 255, URL: 3000,
	// chat.update allows some 50 a minute for a whole workspace rather than for each channel, so this leaves room for a second answer beside the first.
	EditInterval: 2 * time.Second,
	Check:        check,
}

// Limits implements chat.Platform.
func (c *Client) Limits() chat.Limits { return limits }

// check measures the whole message as Slack does, with the characters that take more room once escaped.
func check(out chat.Outgoing) error {
	if n := size(fallback(out)); n > maxText {
		return &chat.TooLargeError{What: "message", Size: n, Max: maxText}
	}
	return nil
}

// size counts a character outside the basic plane as two, the longer of the ways Slack may count it.
func size(s string) int {
	n := 0
	for _, r := range s {
		n += max(utf16.RuneLen(r), 1)
	}
	return n
}

// escape makes text inert where Slack reads its own markup: <...> is a link or a mention there, and & starts an entity.
var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace

// fallback is the message as text alone, for notifications and screen readers.
func fallback(out chat.Outgoing) string {
	var parts []string
	add := func(s string) {
		if strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	add(chat.Visible(out.Text, out.LinkBase))
	if c := out.Card; c != nil {
		add(chat.PlainText(c.Title))
		add(chat.Visible(c.Body, out.LinkBase))
		for _, f := range c.Fields {
			add(fieldLabel(f) + chat.PlainText(f.Value))
		}
		if c.Table != nil {
			add(c.Table.Text())
			add(c.Table.MoreRows())
		}
	}
	return escape(strings.Join(parts, "\n"))
}

func fieldLabel(f chat.Field) string {
	if l := chat.PlainText(f.Label); l != "" {
		return l + ": "
	}
	return ""
}

// render writes a message as Slack's API takes it. Whatever may come from data goes where Slack shows it as it is: plain text, and the text elements of a rich text block, in which nothing is read as markup.
func render(out chat.Outgoing) map[string]any {
	above, below := &rich{}, &rich{}
	above.markup(out.Text, out.LinkBase)
	title := ""
	if c := out.Card; c != nil {
		title = chat.PlainText(c.Title)
		below.markup(c.Body, out.LinkBase)
		for _, f := range c.Fields {
			below.field(f)
		}
		if t := c.Table; t != nil {
			below.pre(t.Text())
			if m := t.MoreRows(); m != "" {
				below.line([]chat.Span{{Text: m, Format: chat.Italic}})
			}
		}
	}
	if title != "" && above.empty() && below.empty() {
		// Slack does not always put a message without rich text in place of one that has it, as when a card takes the place of an answer's first words, so every message has some.
		below.line([]chat.Span{{Text: title, Format: chat.Bold}})
		title = ""
	}
	blocks := above.blocks()
	if title != "" {
		blocks = append(blocks, map[string]any{"type": "header", "text": plainText(title)})
	}
	blocks = append(blocks, below.blocks()...)
	if links := out.Links(); len(links) > 0 {
		elements := make([]any, 0, len(links))
		for i, b := range links {
			elements = append(elements, button(i, b))
		}
		blocks = append(blocks, map[string]any{"type": "actions", "elements": elements})
	}
	text := fallback(out)
	if text == "" {
		text = "Marmot"
	}
	return map[string]any{"text": text, "blocks": blocks}
}

func plainText(s string) map[string]any {
	return map[string]any{"type": "plain_text", "text": s, "emoji": false}
}

func button(i int, b chat.Button) map[string]any {
	el := map[string]any{"type": "button", "text": plainText(chat.PlainText(b.Label))}
	if b.URL != "" {
		el["action_id"] = linkAction + strconv.Itoa(i)
		el["url"] = b.URL
	} else {
		el["action_id"] = chat.ButtonData(b.ID)
	}
	if b.Style == chat.StylePrimary || b.Style == chat.StyleDanger {
		el["style"] = string(b.Style)
	}
	return el
}

// rich builds a rich text block. Lines of one kind share an element.
type rich struct {
	elements []any
	// kind and open are the element being filled.
	kind string
	open []any
}

func (r *rich) empty() bool { return len(r.elements) == 0 && len(r.open) == 0 }

func (r *rich) blocks() []any {
	r.end()
	if len(r.elements) == 0 {
		return nil
	}
	return []any{map[string]any{"type": "rich_text", "elements": r.elements}}
}

// end closes the element being filled, without the empty lines at its end: the space around the next one stands for them.
func (r *rich) end() {
	for len(r.open) > 0 {
		last, ok := r.open[len(r.open)-1].(map[string]any)
		if !ok || last["text"] != "\n" {
			break
		}
		r.open = r.open[:len(r.open)-1]
	}
	if len(r.open) > 0 {
		r.elements = append(r.elements, map[string]any{"type": r.kind, "elements": r.open})
	}
	r.open = nil
}

func (r *rich) add(kind string, spans []chat.Span) {
	if r.kind != kind {
		r.end()
		r.kind = kind
	}
	if len(r.open) > 0 {
		r.open = append(r.open, text("\n", 0))
	}
	for _, s := range spans {
		switch {
		case s.Text == "":
		case s.URL != "":
			el := map[string]any{"type": "link", "url": s.URL, "text": s.Text}
			if st := style(s.Format &^ chat.Code); st != nil {
				el["style"] = st
			}
			r.open = append(r.open, el)
		default:
			r.open = append(r.open, text(s.Text, s.Format))
		}
	}
}

func (r *rich) line(spans []chat.Span) { r.add("rich_text_section", spans) }

func (r *rich) pre(s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	r.end()
	r.elements = append(r.elements, map[string]any{"type": "rich_text_preformatted", "elements": []any{text(s, 0)}})
}

func (r *rich) markup(s, linkBase string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	for _, b := range chat.Parse(s, chat.ParseOptions{LinkBase: linkBase}) {
		switch b.Kind {
		case chat.Pre:
			r.pre(b.Text)
		case chat.Quoted:
			r.add("rich_text_quote", b.Spans)
		case chat.Heading:
			for i := range b.Spans {
				if b.Spans[i].Format&chat.Code == 0 {
					b.Spans[i].Format |= chat.Bold
				}
			}
			r.line(b.Spans)
		default:
			r.line(b.Spans)
		}
	}
	r.end()
}

// field is one line with its label in bold. The value is plain text, in which an address or a mention is shown as code.
// field writes one, whose value is data and so no link, also when it is an address of Marmot's own.
func (r *rich) field(f chat.Field) {
	spans := []chat.Span{{Text: fieldLabel(f), Format: chat.Bold}}
	value := chat.PlainText(f.Value)
	switch {
	case value == "":
	case f.URL != "":
		spans = append(spans, chat.Span{Text: value, URL: f.URL})
	default:
		for _, b := range chat.Parse(chat.Escape(value), chat.ParseOptions{}) {
			spans = append(spans, b.Spans...)
		}
	}
	r.line(spans)
}

func text(s string, f chat.Format) map[string]any {
	el := map[string]any{"type": "text", "text": s}
	if st := style(f); st != nil {
		el["style"] = st
	}
	return el
}

func style(f chat.Format) map[string]any {
	s := map[string]any{}
	for name, bit := range map[string]chat.Format{"bold": chat.Bold, "italic": chat.Italic, "strike": chat.Strike, "code": chat.Code} {
		if f&bit != 0 {
			s[name] = true
		}
	}
	if len(s) == 0 {
		return nil
	}
	return s
}
