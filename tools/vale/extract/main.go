// Command extract copies the user-facing text out of Go and TSX source into Markdown mirrors under an output directory so Vale can lint it (RULES.md, R-WRITE-*): plugin labels, descriptions and Meta, CLI help, MCP tool descriptions and the docs site's pages and components. Each mirror keeps the source's line numbers, so an alert at bin/prose/<path>.md:N is at <path>:N; labels, short help and titles become headings so the heading rules apply.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// roots lists where user-facing text lives; skip excludes paths whose text is not ours to restyle, such as legal documents.
var (
	roots = []string{"plugins", "internal/cmd", "internal/mcp", "web/docs/src"}
	skip  = regexp.MustCompile(`(^|/)(legal|dpa|terms|privacy|node_modules|testdata)(/|\.tsx$)|_test\.go$|\.pb\.go$`)
)

const goStr = `"((?:[^"\\]|\\.)*)"`

var (
	goHeading = []*regexp.Regexp{
		regexp.MustCompile(`\blabel:"((?:[^"\\]|\\.)*)"`),
		regexp.MustCompile(`\bShort:\s*` + goStr),
	}
	goText = []*regexp.Regexp{
		regexp.MustCompile(`\bdescription:"((?:[^"\\]|\\.)*)"`),
		regexp.MustCompile(`\b(?:Description|Long):\s*` + goStr),
		regexp.MustCompile(`\bWithDescription\(\s*` + goStr),
	}
	// A raw string that opens a Long help text or a description constant and runs over several lines.
	goRawOpen = regexp.MustCompile("(?:\\bLong:|Description\\w*\\s*=|\\bDescription:)\\s*`([^`]*)$")

	tsxHeading = []*regexp.Regexp{
		regexp.MustCompile(`<h[1-4][^>]*>([^<{]+)</h[1-4]>`),
		regexp.MustCompile(`\b(?:title|eyebrow)\s*[:=]\s*["'` + "`" + `]([^"'` + "`" + `{}$]{3,})["'` + "`" + `]`),
	}
	tsxText = []*regexp.Regexp{
		regexp.MustCompile(`\b(?:text|description|body|subtitle|summary|detail|caption|blurb|lede|intro|tagline|answer|question|heading|label)\s*[:=]\s*["'` + "`" + `]([^"'` + "`" + `{}$]{3,})["'` + "`" + `]`),
		regexp.MustCompile(`>([^<>{}]*[A-Za-z]{2}[^<>{}]*)<`),
	}
	headingOpen = regexp.MustCompile(`^<h[1-4][^>]*>$`)
	tags        = regexp.MustCompile(`<[^>]*>`)
	// Ids, keys and class names are not text.
	identifier = regexp.MustCompile(`^[a-z0-9_.-]+$`)
	// A line of JSX text on its own: words and punctuation only, at least three words.
	tsxBareLine = regexp.MustCompile(`^[A-Za-z“‘][^<>{}=;()\[\]]*\s\S+\s\S+[^<>{}=;()\[\]]*$`)
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: extract OUTDIR")
		os.Exit(2)
	}
	out := os.Args[1]
	if err := os.RemoveAll(out); err != nil { //nolint:gosec // G703: the output directory is the make target's own scratch path
		fail(err)
	}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if skip.MatchString(path + "/") {
					return filepath.SkipDir
				}
				return nil
			}
			if skip.MatchString(path) {
				return nil
			}
			var mirror []string
			switch {
			case strings.HasSuffix(path, ".go"):
				mirror = extract(path, goLine)
			case strings.HasSuffix(path, ".tsx"):
				mirror = extract(path, tsxLine)
			default:
				return nil
			}
			if mirror == nil {
				return nil
			}
			dst := filepath.Join(out, path+".md")
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil { //nolint:gosec // G703: a mirror of a path walked from the fixed roots
				return err
			}
			return os.WriteFile(dst, []byte(strings.Join(mirror, "\n")+"\n"), 0o600) //nolint:gosec // G703: a mirror under the output directory
		})
		if err != nil {
			fail(err)
		}
	}
}

// extract maps each source line to its text, keeping line numbers, and returns nil when the file holds no text.
func extract(path string, line func(string, *bool) string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		fail(err)
	}
	lines := strings.Split(string(data), "\n")
	mirror := make([]string, len(lines))
	found := false
	inRaw := false
	for i, l := range lines {
		mirror[i] = line(l, &inRaw)
		if mirror[i] != "" {
			found = true
		}
	}
	if !found {
		return nil
	}
	return mirror
}

func goLine(l string, inRaw *bool) string {
	if *inRaw {
		if i := strings.IndexByte(l, '`'); i >= 0 {
			*inRaw = false
			return strings.TrimSpace(l[:i])
		}
		return strings.TrimSpace(l)
	}
	if m := goRawOpen.FindStringSubmatch(l); m != nil {
		*inRaw = true
		return strings.TrimSpace(m[1])
	}
	var parts []string
	for _, re := range goHeading {
		if m := re.FindStringSubmatch(l); m != nil {
			return "# " + unescape(m[1])
		}
	}
	for _, re := range goText {
		for _, m := range re.FindAllStringSubmatch(l, -1) {
			parts = append(parts, unescape(m[1]))
		}
	}
	return strings.Join(parts, " ")
}

func tsxLine(l string, inHeading *bool) string {
	t := strings.TrimSpace(l)
	if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "*") || strings.Contains(t, "/*") || strings.Contains(t, "*/") {
		return ""
	}
	// A heading whose text runs over the lines after its opening tag, with inline tags such as <span> dropped.
	if *inHeading {
		if strings.Contains(t, "</h") {
			*inHeading = false
		}
		if text := strings.TrimSpace(tags.ReplaceAllString(t, " ")); text != "" {
			return "# " + strings.Join(strings.Fields(text), " ")
		}
		return ""
	}
	if headingOpen.MatchString(t) {
		*inHeading = true
		return ""
	}
	for _, re := range tsxHeading {
		if m := re.FindStringSubmatch(l); m != nil {
			if text := strings.TrimSpace(m[1]); !identifier.MatchString(text) {
				return "# " + text
			}
			return ""
		}
	}
	var parts []string
	for _, re := range tsxText {
		for _, m := range re.FindAllStringSubmatch(l, -1) {
			if s := strings.TrimSpace(m[1]); s != "" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) == 0 && tsxBareLine.MatchString(t) {
		parts = append(parts, t)
	}
	return strings.Join(parts, " ")
}

func unescape(s string) string {
	return strings.NewReplacer(`\"`, `"`, `\n`, " ", `\t`, " ", `\\`, `\`).Replace(s)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "extract:", err)
	os.Exit(1)
}
