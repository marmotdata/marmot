package github

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// How a change is shown for approval. The GitLab plugin has the same code: a fix here belongs there too.

const (
	executableMode = "100755"
	diffContext    = 3
	// maxShownDiff is the most of a diff Marmot shows. A larger one is refused, since nobody could approve all of it.
	maxShownDiff = 64 << 10
)

// fileChange is one file a change touches. An empty SHA is no file: created when the old one is empty, deleted when the new one is.
type fileChange struct {
	path             string
	oldSHA, newSHA   string
	oldText, newText string
	oldMode, newMode string
	// opaque says the content is not text the diff can show, so the diff names the blobs.
	opaque bool
}

// strayBreak is a line break Marmot shows as a new line though the diff counts none there, which could pass for another diff line.
var strayBreak = regexp.MustCompile("\r(?:[^\n]|$)|[\v\f\u0085\u2028\u2029]")

// diffOf renders the changes for approval, refusing what a reader could not see whole: too long a diff, or characters that hide, break or reorder text.
func diffOf(files []*fileChange) (string, error) {
	var diff strings.Builder
	for _, fc := range files {
		if fc.opaque {
			fmt.Fprintf(&diff, "%s: not shown as text; %s -> %s\n", fc.path, blobName(fc.oldSHA, fc.oldMode), blobName(fc.newSHA, fc.newMode))
			continue
		}
		if strayBreak.MatchString(fc.oldText) || strayBreak.MatchString(fc.newText) {
			return "", fmt.Errorf("%s has line breaks other than LF and CRLF, which a diff cannot show", fc.path)
		}
		if both := fc.oldText + "\n" + fc.newText; strings.Contains(both, "\r\n") && strings.Contains(both, "^M\n") {
			return "", fmt.Errorf("%s has lines that end in ^M and lines that end in CRLF, which a diff shows alike", fc.path)
		}
		if r, ok := addsHidden(fc.oldText, fc.newText); ok {
			return "", fmt.Errorf("the change to %s adds the invisible character %U, which a diff cannot show", fc.path, r)
		}
		diff.WriteString(fileDiff(fc))
		if diff.Len() > maxShownDiff {
			return "", fmt.Errorf("the diff is over %d KiB, more than can be shown for approval; make a smaller change", maxShownDiff>>10)
		}
	}
	return diff.String(), nil
}

// isHidden reports a character that shows as nothing or reorders what does, by the runes beside it. A joiner is spelling in some scripts and in emoji, and an emoji selector after a symbol or in a keycap is seen, as Marmot's own cleaning has it.
func isHidden(last, r, next rune) bool {
	switch {
	case r == '\n' || r == '\t' || r == '\r':
		return false
	case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x17B4, r == 0x17B5, r == 0x2800, r == 0x3164, r == 0xFFA0, r == 0x1D159,
		r >= 0x180B && r <= 0x180F, r >= 0xE0000 && r <= 0xE01EF:
		return true
	case r == 0x200C || r == 0x200D:
		return !joins(last) || !joins(next) || (!needsJoiner(last) && !needsJoiner(next))
	case r == 0xFE0E || r == 0xFE0F:
		return (last < 0x80 || unicode.IsLetter(last) || unicode.IsMark(last) || unicode.IsSpace(last)) && next != 0x20E3
	case r >= 0xFE00 && r <= 0xFE0F:
		return true
	}
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

func joins(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.In(r, unicode.So, unicode.Sk)
}

func needsJoiner(r rune) bool {
	return unicode.In(r, unicode.So, unicode.Sk) || (r >= 0x80 && joins(r) && !unicode.In(r, unicode.Latin, unicode.Inherited, unicode.Common))
}

// eachHidden calls found for every hidden character with its place in text.
func eachHidden(text string, found func(at int, r rune)) {
	var last rune
	for at, r := range text {
		next, _ := utf8.DecodeRuneInString(text[at+utf8.RuneLen(r):])
		if isHidden(last, r, next) {
			found(at, r)
		}
		last = r
	}
}

// visible drops the hidden characters of a text that is posted.
func visible(text string) string {
	var out strings.Builder
	from := 0
	eachHidden(text, func(at int, r rune) {
		out.WriteString(text[from:at])
		from = at + utf8.RuneLen(r)
	})
	return out.String() + text[from:]
}

// addsHidden finds a hidden character that before does not have after the same start of a line, so one cannot move to where it matters unseen.
func addsHidden(before, after string) (rune, bool) {
	type place struct {
		start uint64
		r     rune
	}
	places := func(text string) map[place]int {
		found := map[place]int{}
		line, from := fnv.New64a(), 0
		eachHidden(text, func(at int, r rune) {
			if nl := strings.LastIndexByte(text[from:at], '\n'); nl >= 0 {
				line.Reset()
				from += nl + 1
			}
			_, _ = line.Write([]byte(text[from:at]))
			from = at
			found[place{line.Sum64(), r}]++
		})
		return found
	}
	had := places(before)
	for at, n := range places(after) {
		if n > had[at] {
			return at.r, true
		}
	}
	return 0, false
}

func blobName(sha, mode string) string {
	if sha == "" {
		return "(none)"
	}
	return sha + " (mode " + mode + ")"
}

func fileDiff(fc *fileChange) string {
	created, deleted := fc.oldSHA == "", fc.newSHA == ""
	note := ""
	switch {
	case created && fc.newMode == executableMode:
		note = fmt.Sprintf("%s: new file, mode %s\n", fc.path, fc.newMode)
	case !created && !deleted && fc.oldMode != fc.newMode:
		note = fmt.Sprintf("%s: mode %s -> %s\n", fc.path, fc.oldMode, fc.newMode)
	}
	before, after := fc.oldText, fc.newText
	// Marmot shows CRLF and LF alike, so where a file has both, or is new or gone, CRLF is marked the way git does.
	crlf := strings.Count(before+after, "\r\n")
	if crlf > 0 && (created || deleted || crlf < strings.Count(before+after, "\n")) {
		note += fc.path + ": ^M marks a line that ends in CRLF\n"
		before, after = strings.ReplaceAll(before, "\r\n", "^M\n"), strings.ReplaceAll(after, "\r\n", "^M\n")
	}
	switch {
	case deleted:
		return fmt.Sprintf("%s--- a/%s\n+++ /dev/null\n%s", note, fc.path, prefixLines(before, "-"))
	case created:
		return fmt.Sprintf("%s--- /dev/null\n+++ b/%s\n%s", note, fc.path, prefixLines(after, "+"))
	case fc.oldText == fc.newText:
		return note
	}
	return note + unifiedDiff(fc.path, before, after)
}

// linesOf splits text into lines. A last line without a newline carries git's note of it, so it differs from the same line with one.
func linesOf(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	last := len(lines) - 1
	if lines[last] == "" {
		return lines[:last]
	}
	lines[last] += "\n\\ No newline at end of file"
	return lines
}

func prefixLines(text, prefix string) string {
	var out strings.Builder
	for _, line := range linesOf(text) {
		out.WriteString(prefix + line + "\n")
	}
	return out.String()
}

// unifiedDiff renders a change as a unified diff. An edit that keeps the line count is shown line by line; one that adds or removes lines is shown as the block between the lines both sides share at the start and end.
func unifiedDiff(path, before, after string) string {
	a, b := linesOf(before), linesOf(after)
	if len(a) != len(b) {
		return blockDiff(path, a, b)
	}
	var changed []int
	for i := range a {
		if a[i] != b[i] {
			changed = append(changed, i)
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	for i := 0; i < len(changed); {
		start := max(changed[i]-diffContext, 0)
		end := changed[i]
		j := i
		// Changes close enough to share context share a hunk.
		for j < len(changed) && changed[j] <= end+2*diffContext {
			end = changed[j]
			j++
		}
		end = min(end+diffContext, len(a)-1)
		n := end - start + 1
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", start+1, n, start+1, n)
		for k := start; k <= end; k++ {
			if a[k] == b[k] {
				fmt.Fprintf(&out, " %s\n", a[k])
				continue
			}
			fmt.Fprintf(&out, "-%s\n+%s\n", a[k], b[k])
		}
		i = j
	}
	return out.String()
}

func blockDiff(path string, a, b []string) string {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	start := max(prefix-diffContext, 0)
	endA := min(len(a)-suffix+diffContext, len(a))
	endB := min(len(b)-suffix+diffContext, len(b))

	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	// As in git, a side with no lines starts at 0.
	fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", min(start+1, endA), endA-start, min(start+1, endB), endB-start)
	for k := start; k < prefix; k++ {
		fmt.Fprintf(&out, " %s\n", a[k])
	}
	for k := prefix; k < len(a)-suffix; k++ {
		fmt.Fprintf(&out, "-%s\n", a[k])
	}
	for k := prefix; k < len(b)-suffix; k++ {
		fmt.Fprintf(&out, "+%s\n", b[k])
	}
	for k := len(a) - suffix; k < endA; k++ {
		fmt.Fprintf(&out, " %s\n", a[k])
	}
	return out.String()
}
