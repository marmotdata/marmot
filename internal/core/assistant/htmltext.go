package assistant

import (
	"regexp"
	"strings"
)

// Models sometimes write HTML although they are told to write markdown. The panel shows raw HTML as escaped text, so a simple table becomes a markdown table and every other tag goes, leaving its text. Code is left alone: there a tag is something being shown, not markup.
var (
	htmlTable = regexp.MustCompile(`(?is)<table\b[^>]*>(.*?)</table\s*>`)
	htmlRow   = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)(?:</tr\s*>|$)`)
	htmlCell  = regexp.MustCompile(`(?is)<t([hd])\b[^>]*>(.*?)(?:</t[hd]\s*>|$)`)
	// htmlBreak is markup that ends a line or a block.
	htmlBreak = regexp.MustCompile(`(?i)<br\s*/?>|</?(?:p|div|section|article|header|footer|main|nav|aside|ul|ol|dl|dt|dd|h[1-6]|blockquote|pre|hr|table|thead|tbody|tfoot|tr|caption|figure|figcaption|details|summary)\b[^>]*>`)
	htmlItem  = regexp.MustCompile(`(?i)<li\b[^>]*>`)
	htmlBold  = regexp.MustCompile(`(?i)</?(?:b|strong)\s*>`)
	htmlEm    = regexp.MustCompile(`(?i)</?(?:i|em)\s*>`)
	// htmlTag is any other tag of HTML's own elements, opening or closing. Only known element names are matched, so a placeholder such as <table name> in prose or List<String> survives.
	htmlTag = regexp.MustCompile(`(?i)</?(?:a|abbr|address|area|article|aside|audio|b|base|bdi|bdo|blockquote|body|br|button|canvas|caption|center|cite|code|col|colgroup|data|datalist|dd|del|details|dfn|dialog|div|dl|dt|em|embed|fieldset|figcaption|figure|font|footer|form|frame|h[1-6]|head|header|hr|html|i|iframe|img|image|input|ins|kbd|label|legend|li|link|main|map|mark|meta|meter|nav|noscript|object|ol|optgroup|option|output|p|param|picture|pre|progress|q|s|samp|script|section|select|small|source|span|strike|strong|style|sub|summary|sup|svg|table|tbody|td|template|textarea|tfoot|th|thead|time|title|tr|track|tt|u|ul|var|video|wbr)(?:\s[^<>]*)?/?>|<!--.*?-->`)
	// madeUpTag is a tag of the model's own making, told from a placeholder by an attribute in quotes: gpt-oss wrote <chart type="bar" x="state"/> beside a chart the card already drew.
	madeUpTag = regexp.MustCompile(`(?i)<([a-z][\w-]*)(?:\s+[\w:-]+\s*=\s*(?:"[^"<>]*"|'[^'<>]*'))+\s*/?>`)
	// codeSpan is a fenced code block, or code within a line.
	codeSpan   = regexp.MustCompile("(?s)```.*?(?:```|$)|`[^`\n]*`")
	extraLines = regexp.MustCompile(`\n{3,}`)
	spaces     = regexp.MustCompile(`[ \t\r\n]+`)
)

// stripHTML turns HTML in the model's text into markdown, outside code.
func stripHTML(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range codeSpan.FindAllStringIndex(s, -1) {
		b.WriteString(htmlToMarkdown(s[last:loc[0]]))
		b.WriteString(s[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(htmlToMarkdown(s[last:]))
	return b.String()
}

func htmlToMarkdown(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	out := htmlTable.ReplaceAllStringFunc(s, func(m string) string {
		return "\n\n" + markdownTable(htmlTable.FindStringSubmatch(m)[1]) + "\n\n"
	})
	out = htmlItem.ReplaceAllString(out, "\n- ")
	out = htmlBreak.ReplaceAllString(out, "\n")
	out = htmlBold.ReplaceAllString(out, "**")
	out = htmlEm.ReplaceAllString(out, "*")
	out = htmlTag.ReplaceAllString(out, "")
	for _, m := range madeUpTag.FindAllStringSubmatch(out, -1) {
		out = strings.NewReplacer(m[0], "", "</"+m[1]+">", "").Replace(out)
	}
	if out == s {
		return s
	}
	return extraLines.ReplaceAllString(out, "\n\n")
}

// markdownTable is a table's rows as a markdown table, the first row its header. A table with no rows is its text.
func markdownTable(inner string) string {
	var rows [][]string
	width := 0
	for _, r := range htmlRow.FindAllStringSubmatch(inner, -1) {
		var cells []string
		for _, c := range htmlCell.FindAllStringSubmatch(r[1], -1) {
			cells = append(cells, cellText(c[2]))
		}
		if len(cells) == 0 {
			continue
		}
		width = max(width, len(cells))
		rows = append(rows, cells)
	}
	if len(rows) == 0 {
		return strings.TrimSpace(cellText(inner))
	}
	var b strings.Builder
	line := func(cells []string) {
		b.WriteString("|")
		for i := range width {
			c := ""
			if i < len(cells) {
				c = cells[i]
			}
			b.WriteString(" " + c + " |")
		}
		b.WriteString("\n")
	}
	line(rows[0])
	b.WriteString("|" + strings.Repeat(" --- |", width) + "\n")
	for _, r := range rows[1:] {
		line(r)
	}
	return strings.TrimRight(b.String(), "\n")
}

// cellText is a cell's text on one line, without tags, with its pipes escaped.
func cellText(s string) string {
	s = htmlBold.ReplaceAllString(s, "**")
	s = htmlEm.ReplaceAllString(s, "*")
	s = htmlBreak.ReplaceAllString(s, " ")
	s = htmlTag.ReplaceAllString(s, "")
	s = strings.TrimSpace(spaces.ReplaceAllString(s, " "))
	return strings.ReplaceAll(s, "|", `\|`)
}
