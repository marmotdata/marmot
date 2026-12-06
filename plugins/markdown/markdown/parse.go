package markdown

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// document is one Markdown file split into its parts.
type document struct {
	// frontmatter is nil when the file has none.
	frontmatter map[string]any
	// body is everything after the frontmatter.
	body string
	// title is the first level-one heading, or "".
	title string
	// summary is the first paragraph of prose, or "".
	summary string
}

// parseDocument splits a file into frontmatter and body and finds its title
// and first paragraph. Frontmatter is a YAML mapping between a first line of
// "---" and the next line of "---" or "...", the form SilverBullet, Hugo,
// Jekyll, Obsidian and most static site generators share.
func parseDocument(content string) (*document, error) {
	content = strings.TrimPrefix(content, "\ufeff")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	doc := &document{body: content}

	if strings.HasPrefix(content, "---\n") {
		rest := content[len("---\n"):]
		end, after := frontmatterEnd(rest)
		if end < 0 {
			return nil, fmt.Errorf("frontmatter starts with --- but never ends")
		}
		raw := rest[:end]
		var fm map[string]any
		if err := yaml.Unmarshal([]byte(raw), &fm); err != nil {
			return nil, fmt.Errorf("reading frontmatter: %w", err)
		}
		if fm == nil {
			// An empty block still says the author meant this file to be read.
			fm = map[string]any{}
		}
		doc.frontmatter = fm
		doc.body = rest[after:]
	}

	doc.title, doc.summary = titleAndSummary(doc.body)
	return doc, nil
}

// frontmatterEnd returns where the closing delimiter starts in s and where
// the body after it starts, or -1.
func frontmatterEnd(s string) (int, int) {
	pos := 0
	for pos <= len(s) {
		line := s[pos:]
		nl := strings.IndexByte(line, '\n')
		if nl >= 0 {
			line = line[:nl]
		}
		if t := strings.TrimRight(line, " \t"); t == "---" || t == "..." {
			if nl < 0 {
				return pos, len(s)
			}
			return pos, pos + nl + 1
		}
		if nl < 0 {
			return -1, -1
		}
		pos += nl + 1
	}
	return -1, -1
}

var (
	atxHeading = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	fence      = regexp.MustCompile("^(```|~~~)")
	listItem   = regexp.MustCompile(`^([-*+]|\d+[.)])\s`)
	inlineLink = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	wikiLink   = regexp.MustCompile(`\[\[([^\]|]*\|)?([^\]]*)\]\]`)
	emphasis   = regexp.MustCompile("(\\*\\*|__|\\*|_|`)")
)

// titleAndSummary finds the first level-one heading and the first
// paragraph of prose. Paragraphs inside code blocks, HTML comments,
// headings, lists, tables, quotes and SilverBullet's fenced queries are
// skipped: none of them reads as a summary.
func titleAndSummary(body string) (string, string) {
	var title string
	var para []string
	inFence, inComment := false, false
	done := func() bool { return len(para) > 0 }

	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case inFence:
			if fence.MatchString(trimmed) {
				inFence = false
			}
			continue
		case inComment:
			if strings.Contains(trimmed, "-->") {
				inComment = false
			}
			continue
		case fence.MatchString(trimmed):
			if done() {
				return title, joinParagraph(para)
			}
			inFence = true
			continue
		case strings.HasPrefix(trimmed, "<!--"):
			if done() {
				return title, joinParagraph(para)
			}
			inComment = !strings.Contains(trimmed, "-->")
			continue
		}
		if m := atxHeading.FindStringSubmatch(trimmed); m != nil {
			if done() {
				return title, joinParagraph(para)
			}
			if title == "" && len(m[1]) == 1 {
				title = cleanInline(m[2])
			}
			continue
		}
		if trimmed == "" {
			if done() {
				return title, joinParagraph(para)
			}
			continue
		}
		if len(para) == 0 && (listItem.MatchString(trimmed) || strings.HasPrefix(trimmed, "|") ||
			strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "<") || trimmed == "---" || trimmed == "***") {
			continue
		}
		para = append(para, trimmed)
	}
	return title, joinParagraph(para)
}

func joinParagraph(lines []string) string {
	return capRunes(cleanInline(strings.Join(lines, " ")), maxText)
}

// cleanInline reduces inline Markdown to its text, so a summary reads the
// same in a list as on the page.
func cleanInline(s string) string {
	s = inlineLink.ReplaceAllString(s, "$1")
	// [[Page|shown text]] reads as its shown text, [[Page]] as the page.
	s = wikiLink.ReplaceAllString(s, "$2")
	s = emphasis.ReplaceAllString(s, "")
	return strings.Join(strings.Fields(s), " ")
}

// capRunes cuts s to n characters, ending in an ellipsis when it cuts.
func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// stripLeadingTitle removes the first level-one heading from a write-up
// when it is the entry's title, which Marmot already shows above it.
func stripLeadingTitle(body, title string) string {
	if title == "" {
		return body
	}
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if m := atxHeading.FindStringSubmatch(trimmed); m != nil && len(m[1]) == 1 && cleanInline(m[2]) == title {
			return strings.TrimLeft(strings.Join(lines[i+1:], "\n"), "\n")
		}
		return body
	}
	return body
}
