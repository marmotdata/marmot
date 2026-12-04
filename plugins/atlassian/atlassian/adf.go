package atlassian

import (
	"encoding/json"
	"fmt"
	"strings"
)

// adfNode is one node of an Atlassian Document Format document, the JSON
// tree Jira descriptions and Confluence pages are stored as.
type adfNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Marks   []adfMark      `json:"marks"`
	Content []adfNode      `json:"content"`
}

type adfMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs"`
}

// adfToMarkdown renders an ADF document as markdown. It covers the nodes
// that carry text; media, extensions and anything unknown contribute only
// the text inside them, so nothing written is lost even when its
// formatting is.
func adfToMarkdown(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var doc adfNode
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	r := &adfRenderer{}
	r.blocks(doc.Content, "")
	return strings.TrimSpace(r.b.String()) + "\n"
}

// adfStringToMarkdown renders ADF held as a JSON string, as Confluence
// returns a body in atlas_doc_format.
func adfStringToMarkdown(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return adfToMarkdown(json.RawMessage(value))
}

type adfRenderer struct {
	b strings.Builder
}

func attr(n adfNode, key string) string {
	if v, ok := n.Attrs[key]; ok && v != nil {
		switch t := v.(type) {
		case string:
			return t
		case float64:
			return fmt.Sprintf("%g", t)
		}
	}
	return ""
}

// blocks renders block nodes, each line prefixed with indent (used for
// list items and quotes).
func (r *adfRenderer) blocks(nodes []adfNode, indent string) {
	for _, n := range nodes {
		r.block(n, indent)
	}
}

func (r *adfRenderer) line(indent, text string) {
	for _, l := range strings.Split(text, "\n") {
		r.b.WriteString(strings.TrimRight(indent+l, " "))
		r.b.WriteString("\n")
	}
}

func (r *adfRenderer) block(n adfNode, indent string) {
	switch n.Type {
	case "paragraph":
		r.line(indent, inline(n.Content))
		r.b.WriteString("\n")
	case "heading":
		level := 1
		if l := attr(n, "level"); l != "" {
			_, _ = fmt.Sscanf(l, "%d", &level)
		}
		level = min(max(level, 1), 6)
		r.line(indent, strings.Repeat("#", level)+" "+inline(n.Content))
		r.b.WriteString("\n")
	case "bulletList", "orderedList", "taskList":
		for i, item := range n.Content {
			marker := "- "
			switch {
			case n.Type == "orderedList":
				marker = fmt.Sprintf("%d. ", i+1)
			case item.Type == "taskItem" && attr(item, "state") == "DONE":
				marker = "- [x] "
			case item.Type == "taskItem":
				marker = "- [ ] "
			}
			r.listItem(item, indent, marker)
		}
		r.b.WriteString("\n")
	case "codeBlock":
		r.line(indent, "```"+attr(n, "language"))
		r.line(indent, plain(n.Content))
		r.line(indent, "```")
		r.b.WriteString("\n")
	case "blockquote", "panel":
		sub := &adfRenderer{}
		sub.blocks(n.Content, "")
		r.line(indent+"> ", strings.TrimSpace(sub.b.String()))
		r.b.WriteString("\n")
	case "rule":
		r.line(indent, "---")
		r.b.WriteString("\n")
	case "expand", "nestedExpand":
		if t := attr(n, "title"); t != "" {
			r.line(indent, "**"+t+"**")
			r.b.WriteString("\n")
		}
		r.blocks(n.Content, indent)
	case "table":
		r.table(n, indent)
	case "mediaSingle", "mediaGroup", "media", "mediaInline":
		// Attachments are not fetched; their captions still come through.
		for _, c := range n.Content {
			if c.Type == "caption" {
				r.line(indent, inline(c.Content))
				r.b.WriteString("\n")
			}
		}
	case "blockCard", "embedCard":
		if u := attr(n, "url"); u != "" {
			r.line(indent, "<"+u+">")
			r.b.WriteString("\n")
		}
	default:
		if n.Text != "" || isInline(n.Type) {
			r.line(indent, inline([]adfNode{n}))
			r.b.WriteString("\n")
			return
		}
		r.blocks(n.Content, indent)
	}
}

func (r *adfRenderer) listItem(item adfNode, indent, marker string) {
	sub := &adfRenderer{}
	if item.Type == "taskItem" {
		// A task item holds inline content directly.
		sub.line("", inline(item.Content))
	} else {
		sub.blocks(item.Content, "")
	}
	text := strings.TrimSpace(sub.b.String())
	lines := strings.Split(text, "\n")
	pad := strings.Repeat(" ", len(marker))
	for i, l := range lines {
		if l == "" {
			continue
		}
		if i == 0 {
			r.b.WriteString(indent + marker + l + "\n")
		} else {
			r.b.WriteString(indent + pad + l + "\n")
		}
	}
}

func (r *adfRenderer) table(n adfNode, indent string) {
	for i, row := range n.Content {
		var cells []string
		for _, cell := range row.Content {
			sub := &adfRenderer{}
			sub.blocks(cell.Content, "")
			text := strings.Join(strings.Fields(sub.b.String()), " ")
			cells = append(cells, strings.ReplaceAll(text, "|", "\\|"))
		}
		r.line(indent, "| "+strings.Join(cells, " | ")+" |")
		if i == 0 {
			seps := make([]string, len(cells))
			for j := range seps {
				seps[j] = "---"
			}
			r.line(indent, "| "+strings.Join(seps, " | ")+" |")
		}
	}
	r.b.WriteString("\n")
}

func isInline(t string) bool {
	switch t {
	case "text", "hardBreak", "mention", "emoji", "inlineCard", "status", "date", "placeholder":
		return true
	}
	return false
}

// inline renders inline nodes with their marks.
func inline(nodes []adfNode) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.Type {
		case "text":
			b.WriteString(marked(n))
		case "hardBreak":
			b.WriteString("\n")
		case "mention":
			b.WriteString(attr(n, "text"))
		case "emoji":
			if t := attr(n, "text"); t != "" {
				b.WriteString(t)
			} else {
				b.WriteString(attr(n, "shortName"))
			}
		case "inlineCard":
			if u := attr(n, "url"); u != "" {
				b.WriteString("<" + u + ">")
			}
		case "status":
			b.WriteString("[" + attr(n, "text") + "]")
		case "date":
			b.WriteString(attr(n, "timestamp"))
		default:
			b.WriteString(inline(n.Content))
		}
	}
	return b.String()
}

func marked(n adfNode) string {
	text := n.Text
	if text == "" {
		return ""
	}
	link := ""
	for _, m := range n.Marks {
		switch m.Type {
		case "code":
			text = "`" + text + "`"
		case "strong":
			text = "**" + text + "**"
		case "em":
			text = "_" + text + "_"
		case "strike":
			text = "~~" + text + "~~"
		case "link":
			if href, ok := m.Attrs["href"].(string); ok {
				link = href
			}
		}
	}
	if link != "" {
		text = "[" + text + "](" + link + ")"
	}
	return text
}

// plain is the text of nodes without formatting, for code blocks.
func plain(nodes []adfNode) string {
	var b strings.Builder
	for _, n := range nodes {
		if n.Type == "hardBreak" {
			b.WriteString("\n")
		}
		b.WriteString(n.Text)
		b.WriteString(plain(n.Content))
	}
	return b.String()
}
