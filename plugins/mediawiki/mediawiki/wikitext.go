package mediawiki

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// The wikitext conversion is deliberately small: it keeps a page's prose, headings, lists, links and code readable, and drops what only the parser can render (templates, references, files, galleries). It never runs the wiki's parser, so a page costs no extra request.

var (
	commentPattern    = regexp.MustCompile(`(?s)<!--.*?-->`)
	protectedPattern  = regexp.MustCompile(`(?is)<(nowiki|pre|syntaxhighlight|source|code)(\s[^>]*)?>(.*?)</(?:nowiki|pre|syntaxhighlight|source|code)\s*>`)
	refPattern        = regexp.MustCompile(`(?is)<ref(\s[^>]*)?/>|<ref(\s[^>]*)?>.*?</ref\s*>|<references(\s[^>]*)?/>|<references(\s[^>]*)?>.*?</references\s*>|<gallery(\s[^>]*)?>.*?</gallery\s*>|<math(\s[^>]*)?>.*?</math\s*>`)
	brPattern         = regexp.MustCompile(`(?i)<br\s*/?>`)
	tagPattern        = regexp.MustCompile(`</?[a-zA-Z][a-zA-Z0-9]*(\s[^<>]*)?/?>`)
	magicPattern      = regexp.MustCompile(`__[A-Z]+__`)
	internalPattern   = regexp.MustCompile(`\[\[([^\[\]|]*)(?:\|([^\[\]]*))?\]\]([\p{L}]*)`)
	externalPattern   = regexp.MustCompile(`\[((?:https?:)?//[^\s\]]+)\s+([^\]]*)\]`)
	bareExtPattern    = regexp.MustCompile(`\[((?:https?:)?//[^\s\]]+)\]`)
	headingPattern    = regexp.MustCompile(`^(={1,6})\s*(.*?)\s*={1,6}\s*$`)
	listPattern       = regexp.MustCompile(`^([*#:;]+)\s*(.*)$`)
	placeholderRegexp = regexp.MustCompile("\x00(\\d+)\x00")
	blankLines        = regexp.MustCompile(`\n{3,}`)
	langPattern       = regexp.MustCompile(`lang\s*=\s*"?([A-Za-z0-9+#-]+)`)
)

// defaultDropPrefixes are the namespaces whose links embed or categorise rather than link, in every wiki's English names.
var defaultDropPrefixes = map[string]bool{"file": true, "image": true, "media": true, "category": true}

// dropPrefixes are every name of the file, media and category namespaces on a wiki.
func (s *site) dropPrefixes() map[string]bool {
	out := map[string]bool{}
	for k := range defaultDropPrefixes {
		out[k] = true
	}
	if s == nil {
		return out
	}
	for name, id := range s.aliases {
		if id == 6 || id == nsCategory || id == nsMedia {
			out[name] = true
		}
	}
	return out
}

// wikitextToMarkdown converts wikitext to Markdown, linking internal links to their pages on s when s is set.
func wikitextToMarkdown(text string, s *site) string {
	return convert(text, s, true)
}

// wikitextToPlain converts wikitext to plain text.
func wikitextToPlain(text string, s *site) string {
	return convert(text, s, false)
}

func convert(text string, s *site, markdown bool) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = commentPattern.ReplaceAllString(text, "")
	var saved []string
	text = protectedPattern.ReplaceAllStringFunc(text, func(m string) string {
		sub := protectedPattern.FindStringSubmatch(m)
		tag, body := strings.ToLower(sub[1]), sub[3]
		out := body
		if markdown {
			switch tag {
			case "pre", "syntaxhighlight", "source":
				lang := ""
				if l := langPattern.FindStringSubmatch(sub[2]); l != nil {
					lang = l[1]
				}
				out = "\n```" + lang + "\n" + strings.Trim(body, "\n") + "\n```\n"
			case "code":
				out = "`" + body + "`"
			}
		}
		saved = append(saved, out)
		return fmt.Sprintf("\x00%d\x00", len(saved)-1)
	})
	text = refPattern.ReplaceAllString(text, "")
	text = removeBalanced(text, "{{", "}}", nil)
	drop := s.dropPrefixes()
	text = removeBalanced(text, "[[", "]]", func(inner string) bool {
		prefix, _, ok := strings.Cut(inner, ":")
		return ok && drop[strings.ToLower(normalizeTitle(prefix))]
	})
	text = internalPattern.ReplaceAllStringFunc(text, func(m string) string {
		sub := internalPattern.FindStringSubmatch(m)
		target := strings.TrimPrefix(strings.TrimSpace(sub[1]), ":")
		label := sub[2]
		if label == "" {
			label = target
		}
		label += sub[3]
		if !markdown || s == nil || target == "" || strings.HasPrefix(target, "#") {
			return label
		}
		return "[" + label + "](" + s.pageURL(strings.SplitN(target, "#", 2)[0]) + ")"
	})
	text = externalPattern.ReplaceAllStringFunc(text, func(m string) string {
		sub := externalPattern.FindStringSubmatch(m)
		if !markdown {
			return sub[2]
		}
		return "[" + sub[2] + "](" + sub[1] + ")"
	})
	text = bareExtPattern.ReplaceAllStringFunc(text, func(m string) string {
		u := bareExtPattern.FindStringSubmatch(m)[1]
		if markdown {
			return "<" + u + ">"
		}
		return u
	})
	text = brPattern.ReplaceAllString(text, "\n")
	text = tagPattern.ReplaceAllString(text, "")
	text = magicPattern.ReplaceAllString(text, "")

	var lines []string
	for _, line := range strings.Split(text, "\n") {
		lines = append(lines, convertLine(strings.TrimRight(line, " \t"), markdown)...)
	}
	text = strings.Join(lines, "\n")
	// Emphasis comes after the block markup, so bold at the start of a line is not read as a list.
	bold, italic := "", ""
	if markdown {
		bold, italic = "**", "*"
	}
	text = strings.ReplaceAll(text, "'''''", bold+italic)
	text = strings.ReplaceAll(text, "'''", bold)
	text = strings.ReplaceAll(text, "''", italic)
	text = html.UnescapeString(text)
	text = placeholderRegexp.ReplaceAllStringFunc(text, func(m string) string {
		i, _ := strconv.Atoi(strings.Trim(m, "\x00"))
		if i < len(saved) {
			return saved[i]
		}
		return ""
	})
	text = strings.ReplaceAll(text, "\u00a0", " ")
	return strings.TrimSpace(blankLines.ReplaceAllString(text, "\n\n"))
}

// convertLine turns one line's block markup into Markdown or plain text.
func convertLine(line string, markdown bool) []string {
	trimmed := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(trimmed, "{|"), strings.HasPrefix(trimmed, "|}"), strings.HasPrefix(trimmed, "|-"):
		return nil
	case strings.HasPrefix(trimmed, "|+"):
		return []string{strings.TrimSpace(trimmed[2:])}
	case strings.HasPrefix(trimmed, "|"), strings.HasPrefix(trimmed, "!"):
		sep := "||"
		if trimmed[0] == '!' {
			sep = "!!"
		}
		var cells []string
		for _, cell := range strings.Split(trimmed[1:], sep) {
			// A cell's attributes come before a single bar: style="..." | text.
			if attrs, value, ok := strings.Cut(cell, "|"); ok && strings.Contains(attrs, "=") {
				cell = value
			}
			if cell = strings.TrimSpace(cell); cell != "" {
				cells = append(cells, cell)
			}
		}
		if len(cells) == 0 {
			return nil
		}
		return []string{strings.Join(cells, " | ")}
	case strings.HasPrefix(trimmed, "----"):
		if markdown {
			return []string{"---"}
		}
		return []string{""}
	}
	if m := headingPattern.FindStringSubmatch(line); m != nil {
		if !markdown {
			return []string{"", m[2], ""}
		}
		return []string{"", strings.Repeat("#", len(m[1])) + " " + m[2], ""}
	}
	if m := listPattern.FindStringSubmatch(line); m != nil {
		marks, body := m[1], m[2]
		indent := strings.Repeat("  ", len(marks)-1)
		last := marks[len(marks)-1]
		if !markdown {
			return []string{indent + body}
		}
		switch last {
		case '*':
			return []string{indent + "- " + body}
		case '#':
			return []string{indent + "1. " + body}
		case ';':
			term, def, ok := strings.Cut(body, ":")
			if ok {
				return []string{indent + "**" + strings.TrimSpace(term) + "**: " + strings.TrimSpace(def)}
			}
			return []string{indent + "**" + body + "**"}
		default:
			return []string{indent + "> " + body}
		}
	}
	return []string{line}
}

// removeBalanced removes every open...close span, nesting included, for which keep returns true; a nil keep removes them all. Unbalanced markup is left as it is.
func removeBalanced(text, open, close string, remove func(inner string) bool) string {
	var b strings.Builder
	i := 0
	for i < len(text) {
		start := strings.Index(text[i:], open)
		if start < 0 {
			b.WriteString(text[i:])
			break
		}
		start += i
		b.WriteString(text[i:start])
		depth, j := 0, start
		end := -1
		for j < len(text) {
			switch {
			case strings.HasPrefix(text[j:], open):
				depth++
				j += len(open)
			case strings.HasPrefix(text[j:], close):
				depth--
				j += len(close)
				if depth == 0 {
					end = j
				}
			default:
				j++
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			b.WriteString(text[start:])
			break
		}
		inner := text[start+len(open) : end-len(close)]
		if remove == nil || remove(inner) {
			i = end
			continue
		}
		// Kept: write the opener and carry on inside, so spans nested in it are still seen.
		b.WriteString(open)
		i = start + len(open)
	}
	return b.String()
}
