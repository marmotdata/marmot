package vanta

import (
	"strings"
	"unicode/utf8"
)

const (
	// maxDescription bounds an asset's one-line description.
	maxDescription = 2000
	// maxDocBytes bounds the text attached as documentation, as the Notion and Atlassian plugins do.
	maxDocBytes = 128 << 10
)

// stripControl drops control characters but line breaks and tabs.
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

// oneLine keeps a name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}

// block keeps a text's paragraphs but drops control characters, trailing spaces and runs of blank lines.
func block(s string) string {
	lines := strings.Split(strings.ReplaceAll(stripControl(s), "\t", " "), "\n")
	var out []string
	blank := false
	for _, l := range lines {
		l = strings.TrimRight(l, " ")
		if l == "" {
			blank = len(out) > 0
			continue
		}
		if blank {
			out = append(out, "")
			blank = false
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// capText cuts s to at most n bytes on a character boundary.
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
