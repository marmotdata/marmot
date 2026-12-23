package chat

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// plainRows is how many rows of a table the text fallback shows.
const plainRows = 5

// Text writes the table as lines, one a row, to be shown as code.
func (t *Table) Text() string {
	var b strings.Builder
	row := func(cells []string) {
		for i, c := range cells {
			if i > 0 {
				b.WriteString(" | ")
			}
			b.WriteString(PlainText(c))
		}
		b.WriteByte('\n')
	}
	if len(t.Columns) > 0 {
		row(t.Columns)
	}
	for _, r := range t.Rows {
		row(r)
	}
	return strings.TrimRight(b.String(), "\n")
}

// MoreRows says how many rows a table leaves out, or nothing.
func (t *Table) MoreRows() string {
	switch {
	case t.More <= 0:
		return ""
	case t.More == 1:
		return "1 more row"
	}
	return fmt.Sprintf("%d more rows", t.More)
}

// Plain is the one text form of a card, for a platform or a card that has no better, of at most limit characters. It is written in the package's markup, so it goes out as Outgoing.Text, with the card's own values escaped. What does not fit is left out from the end, and the text says so; the link stays, which needs the message's LinkBase.
func Plain(c *Card, limit int) string {
	if c == nil {
		return ""
	}
	var foot string
	if c.URL != "" {
		label := PlainText(c.LinkLabel)
		if label == "" {
			label = "Open in Marmot"
		}
		foot = "[" + Escape(label) + "](" + c.URL + ")"
	}
	var parts []string
	if t := PlainText(c.Title); t != "" {
		parts = append(parts, "**"+Escape(t)+"**")
	}
	if b := strings.TrimSpace(c.Body); b != "" {
		parts = append(parts, b)
	}
	if len(c.Fields) > 0 {
		lines := make([]string, 0, len(c.Fields))
		for _, f := range c.Fields {
			value := CodeSpan(f.Value)
			if f.URL != "" {
				value = "[" + Escape(PlainText(f.Value)) + "](" + f.URL + ")"
			}
			if l := PlainText(f.Label); l != "" {
				value = Escape(l) + ": " + value
			}
			lines = append(lines, value)
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	if t := c.Table; t != nil {
		short := Table{Columns: t.Columns, Rows: t.Rows, More: t.More}
		if len(short.Rows) > plainRows {
			short.More += len(short.Rows) - plainRows
			short.Rows = short.Rows[:plainRows]
		}
		parts = append(parts, CodeBlock(short.Text()))
		if m := short.MoreRows(); m != "" {
			parts = append(parts, m)
		}
	}
	text := strings.Join(parts, "\n\n")
	size := utf8.RuneCountInString
	room := limit
	if foot != "" {
		room -= size(foot) + 2
	}
	const cutNote = "\n\n(shortened)"
	if limit > 0 && size(text) > room {
		if room < minSplit+len(cutNote) {
			// There is room for the link or for the start of the text, and the link leads to all of it.
			if foot != "" && size(foot) <= limit {
				return foot
			}
			foot, room = "", max(limit, 0)
			if room < minSplit+len(cutNote) {
				return string([]rune(Visible(text, ""))[:min(room, size(Visible(text, "")))])
			}
		}
		if first, _ := Split(text, room-len(cutNote), 1, size); len(first) > 0 {
			text = first[0] + cutNote
		}
	}
	if foot != "" {
		if text != "" {
			text += "\n\n"
		}
		text += foot
	}
	return text
}
