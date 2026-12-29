package atlassian

import (
	"encoding/json"
	"slices"
	"strings"
)

// textToADF turns the plain text a tool is given into an Atlassian Document Format document: blank lines separate paragraphs, a line starting with one to six # and a space is a heading, lines starting with "- " or "* " form a bullet list, lines between ``` fences are a code block, and every other line break stays a line break. Nothing in the text becomes a link, macro or embed, so a caller cannot smuggle in content that runs or fetches anything.
func textToADF(text string, footer string) map[string]any {
	var blocks []any
	var para []string
	var bullets []any
	flushPara := func() {
		if len(para) == 0 {
			return
		}
		var content []any
		for i, line := range para {
			if i > 0 {
				content = append(content, map[string]any{"type": "hardBreak"})
			}
			if line != "" {
				content = append(content, adfText(line))
			}
		}
		blocks = append(blocks, map[string]any{"type": "paragraph", "content": content})
		para = nil
	}
	flushBullets := func() {
		if len(bullets) == 0 {
			return
		}
		blocks = append(blocks, map[string]any{"type": "bulletList", "content": bullets})
		bullets = nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\t", "    "), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], " ")
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			flushPara()
			flushBullets()
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				code = append(code, lines[i])
			}
			node := map[string]any{"type": "codeBlock"}
			if s := strings.Join(code, "\n"); s != "" {
				node["content"] = []any{adfText(s)}
			}
			blocks = append(blocks, node)
		case trimmed == "":
			flushPara()
			flushBullets()
		case headingLevel(trimmed) > 0:
			flushPara()
			flushBullets()
			level := headingLevel(trimmed)
			blocks = append(blocks, map[string]any{"type": "heading", "attrs": map[string]any{"level": level}, "content": []any{adfText(strings.TrimSpace(trimmed[level:]))}})
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* "):
			flushPara()
			item := strings.TrimSpace(trimmed[2:])
			p := map[string]any{"type": "paragraph"}
			if item != "" {
				p["content"] = []any{adfText(item)}
			}
			bullets = append(bullets, map[string]any{"type": "listItem", "content": []any{p}})
		default:
			flushBullets()
			para = append(para, line)
		}
	}
	flushPara()
	flushBullets()
	if footer != "" {
		blocks = append(blocks, map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": footer, "marks": []any{map[string]any{"type": "em"}}}}})
	}
	if blocks == nil {
		blocks = []any{}
	}
	return map[string]any{"type": "doc", "version": 1, "content": blocks}
}

func adfText(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

// headingLevel returns n for a line starting with n #s and a space, n from 1 to 6, or 0.
func headingLevel(line string) int {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n >= len(line) || line[n] != ' ' {
		return 0
	}
	return n
}

// adfJSON encodes a document as the string Confluence takes as an atlas_doc_format body.
func adfJSON(doc map[string]any) string {
	b, _ := json.Marshal(doc)
	return string(b)
}

// withoutFooter renders an ADF body back to text for an undo, dropping the line the plugin added naming a task run, so restoring it does not stack footers.
func withoutFooter(markdown, prefix string) string {
	lines := strings.Split(strings.TrimRight(markdown, "\n"), "\n")
	out, prefixes := lines[:0], footerPrefixes(prefix)
	for _, l := range lines {
		t := strings.Trim(strings.TrimSpace(l), "*_")
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(t, p) }) {
			continue
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
