package agent

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxChatTableRows is how many rows of a table a chat message shows.
const maxChatTableRows = 15

// fillTemplate writes a result's text with every placeholder replaced by
// what figure and table return for it. The template was checked when the
// result was built, so a placeholder that names nothing is dropped.
func fillTemplate(res *Result, figure func(*Figure) string, table func(*Table) string) string {
	figures := make(map[string]*Figure, len(res.Figures))
	for i := range res.Figures {
		figures[res.Figures[i].ID] = &res.Figures[i]
	}
	tables := make(map[string]*Table, len(res.Tables))
	for i := range res.Tables {
		tables[res.Tables[i].ID] = &res.Tables[i]
	}
	out := placeholderPattern.ReplaceAllStringFunc(res.Template, func(ph string) string {
		m := placeholderPattern.FindStringSubmatch(ph)
		if m[1] != "" {
			if t := tables[m[2]]; t != nil {
				return table(t)
			}
			return ""
		}
		if f := figures[m[2]]; f != nil {
			return figure(f)
		}
		return ""
	})
	return strings.TrimSpace(collapseBlankLines(out))
}

// ChatText renders a result for a chat message (Slack, Discord). Values
// read from data are written as code, where a chat client shows them
// literally: they cannot become a link, a mention or formatting.
func ChatText(res *Result, maxRunes int) string {
	text := fillTemplate(res,
		func(f *Figure) string { return codeSpan(f.Display) },
		func(t *Table) string { return "\n\n" + chatTable(t) + "\n\n" },
	)
	return cutRunes(text, maxRunes)
}

// PlainText renders a result as one short piece of text with no markup,
// for places that show an excerpt: tables are named, not shown.
func PlainText(res *Result, maxRunes int) string {
	short := *res
	short.Template = withoutTypedTables(res.Template)
	text := fillTemplate(&short,
		func(f *Figure) string { return plainValue(f.Display) },
		// A one-row table often stands in for a value in a sentence, so its
		// cells are the excerpt; a longer table is named by its title, and an
		// untitled one is left out rather than read as "(table)".
		func(t *Table) string {
			if len(t.Rows) == 1 && len(t.Rows[0]) > 0 && len(t.Rows[0]) <= 3 {
				cells := make([]string, 0, len(t.Rows[0]))
				for _, v := range t.Rows[0] {
					cells = append(cells, plainValue(fmt.Sprint(v)))
				}
				return " " + strings.Join(cells, ", ") + " "
			}
			if t.Title != "" {
				return " (table: " + plainValue(t.Title) + ") "
			}
			return " "
		},
	)
	return ellipsize(strings.Join(strings.Fields(text), " "), maxRunes)
}

var (
	// tableRule is the line under the header of a table typed as Markdown.
	tableRule = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$`)
	tableRow  = regexp.MustCompile(`^\s*\|.*\|\s*$`)
)

// withoutTypedTables takes the tables typed as Markdown out of a text, whose bars and rules say nothing in an excerpt. When there is nothing else, their cells are the excerpt.
func withoutTypedTables(text string) string {
	lines := strings.Split(text, "\n")
	var prose, cells []string
	for i := 0; i < len(lines); i++ {
		rule := func(at int) bool {
			return at < len(lines) && strings.Contains(lines[at], "|") && tableRule.MatchString(lines[at])
		}
		if !tableRow.MatchString(lines[i]) && (!strings.Contains(lines[i], "|") || !rule(i+1)) {
			prose = append(prose, lines[i])
			continue
		}
		for ; i < len(lines) && strings.Contains(lines[i], "|"); i++ {
			if rule(i) {
				continue
			}
			for _, cell := range strings.Split(strings.Trim(strings.TrimSpace(lines[i]), "|"), "|") {
				if cell = strings.TrimSpace(cell); cell != "" {
					cells = append(cells, cell)
				}
			}
		}
		i--
	}
	if text = strings.Join(prose, "\n"); strings.TrimSpace(text) == "" {
		return strings.Join(cells, ", ")
	}
	return text
}

// ellipsize shortens one line of text to at most maxRunes runes, at a word
// boundary when there is one, ending in an ellipsis. An excerpt is a
// preview: the reader opens the run for the rest.
func ellipsize(s string, maxRunes int) string {
	r := []rune(s)
	if maxRunes <= 0 || len(r) <= maxRunes {
		return s
	}
	cut := string(r[:max(maxRunes-1, 0)])
	if i := strings.LastIndexByte(cut, ' '); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.") + "\u2026"
}

// plainValue makes a data value safe to show as text wherever the excerpt
// ends up: no control characters, no links, no markup.
func plainValue(s string) string {
	return strings.Join(strings.Fields(sanitizeText(truncateRunes(s, maxValueRunes))), " ")
}

// codeSpan writes a data value as inline code.
func codeSpan(s string) string {
	s = strings.Map(func(c rune) rune {
		switch {
		case c == '`':
			return '\''
		case c == '\n' || c == '\r' || c == '\t':
			return ' '
		case unicode.IsControl(c) || unicode.Is(unicode.Cf, c):
			return -1
		}
		return c
	}, truncateRunes(s, maxValueRunes))
	if strings.TrimSpace(s) == "" {
		return "` `"
	}
	return "`" + s + "`"
}

// chatTable writes a table as a code block.
func chatTable(t *Table) string {
	cell := func(s string) string {
		return strings.Trim(codeSpan(truncateRunes(s, 60)), "`")
	}
	var b strings.Builder
	if t.Title != "" {
		b.WriteString(plainValue(t.Title) + "\n")
	}
	b.WriteString("```\n")
	for i, c := range t.Columns {
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString(cell(c))
	}
	b.WriteString("\n")
	for n, row := range t.Rows {
		if n == maxChatTableRows {
			break
		}
		for i, v := range row {
			if i > 0 {
				b.WriteString(" | ")
			}
			b.WriteString(cell(displayValue(v, nil)))
		}
		b.WriteString("\n")
	}
	b.WriteString("```")
	if more := len(t.Rows) - maxChatTableRows; more > 0 || t.Truncated {
		shown := min(len(t.Rows), maxChatTableRows)
		fmt.Fprintf(&b, "\nFirst %d rows shown. The run in Marmot has the rest.", shown)
	}
	return b.String()
}

// cutRunes shortens text to at most maxRunes runes, closing a code block
// the cut would leave open.
func cutRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	const tail = "\n(shortened: the run in Marmot has the full result)"
	keep := max(maxRunes-utf8.RuneCountInString(tail)-4, 0)
	r := []rune(s)
	cut := string(r[:keep])
	if strings.Count(cut, "```")%2 == 1 {
		cut += "\n```"
	} else if strings.Count(cut, "`")%2 == 1 {
		cut += "`"
	}
	return cut + tail
}
