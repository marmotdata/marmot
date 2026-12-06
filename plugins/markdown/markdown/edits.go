package markdown

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// edit replaces one exact passage of a file.
type edit struct {
	old, new string
}

// hunk is a span of the edited text, [start, end), and the text it
// replaced in the original.
type hunk struct {
	start, end int
	orig       string
}

// errNoMatch is returned when an edit's passage is not in the file.
var errNoMatch = errors.New("does not occur in the file")

// applyEdits applies edits in order, each to the text the previous ones
// left, as the GitHub plugin's open_pull_request does. Each passage must
// occur exactly once, so an edit can never land somewhere its author did
// not mean. It also returns the spans that changed, merged where edits
// touch, which is what an undo has to put back.
func applyEdits(text string, edits []edit) (string, []hunk, error) {
	var hunks []hunk
	for i, ed := range edits {
		switch n := strings.Count(text, ed.old); n {
		case 0:
			return "", nil, fmt.Errorf("old_%d %w", i+1, errNoMatch)
		case 1:
		default:
			return "", nil, fmt.Errorf("old_%d occurs %d times; it must occur exactly once, so include more of the text around it", i+1, n)
		}
		s := strings.Index(text, ed.old)
		e := s + len(ed.old)

		// Hunks this edit overlaps or touches become one, whose original
		// is the span as it stood before any of them.
		ms, me := s, e
		var kept, merged []hunk
		for _, h := range hunks {
			if h.end >= s && h.start <= e {
				merged = append(merged, h)
				ms, me = min(ms, h.start), max(me, h.end)
			} else {
				kept = append(kept, h)
			}
		}
		sort.Slice(merged, func(a, b int) bool { return merged[a].start < merged[b].start })
		var orig strings.Builder
		pos := ms
		for _, h := range merged {
			orig.WriteString(text[pos:h.start])
			orig.WriteString(h.orig)
			pos = h.end
		}
		orig.WriteString(text[pos:me])

		delta := len(ed.new) - len(ed.old)
		text = text[:s] + ed.new + text[e:]
		for j := range kept {
			if kept[j].start >= e {
				kept[j].start += delta
				kept[j].end += delta
			}
		}
		hunks = append(kept, hunk{start: ms, end: me + delta, orig: orig.String()})
	}
	sort.Slice(hunks, func(a, b int) bool { return hunks[a].start < hunks[b].start })
	return text, hunks, nil
}

// undoEdits works out the edits that turn after back into before, within
// the tool's own bounds: at most maxEdits passages, each non-empty, found
// exactly once and no longer than a parameter may be. Each changed span is
// widened by whole lines until it is unique. The result is checked by
// applying it, so an undo that would not restore before byte for byte is
// never offered.
func undoEdits(before, after string, hunks []hunk) ([]edit, error) {
	if len(hunks) > maxEdits {
		return nil, fmt.Errorf("the change touches %d places, more than one undo can restore", len(hunks))
	}
	current := after
	var out []edit
	// From the last span back, so undoing one never moves the next.
	for i := len(hunks) - 1; i >= 0; i-- {
		h := hunks[i]
		s, e := h.start, h.end
		for {
			if old := current[s:e]; old != "" && strings.Count(current, old) == 1 {
				break
			}
			if s == 0 && e == len(current) {
				return nil, fmt.Errorf("the edited text is not unique enough to undo")
			}
			s, e = prevLineStart(current, s), nextLineEnd(current, e)
		}
		ed := edit{old: current[s:e], new: current[s:h.start] + h.orig + current[h.end:e]}
		if len(ed.old) > pluginsdk.MaxStringParamLength || len(ed.new) > pluginsdk.MaxStringParamLength {
			return nil, fmt.Errorf("undoing it would need a passage over %d bytes", pluginsdk.MaxStringParamLength)
		}
		current = current[:s] + ed.new + current[e:]
		out = append(out, ed)
	}
	restored, _, err := applyEdits(after, out)
	if err != nil || restored != before {
		return nil, fmt.Errorf("no undo restores the file exactly")
	}
	return out, nil
}

// prevLineStart moves s back to the start of the previous line.
func prevLineStart(text string, s int) int {
	if s <= 1 {
		return 0
	}
	return strings.LastIndexByte(text[:s-1], '\n') + 1
}

// nextLineEnd moves e forward to the end of the next line, its newline
// excluded.
func nextLineEnd(text string, e int) int {
	if e >= len(text) {
		return len(text)
	}
	if j := strings.IndexByte(text[e+1:], '\n'); j >= 0 {
		return e + 1 + j
	}
	return len(text)
}

const diffContext = 3

// unifiedDiff renders the changed spans as unified diff hunks over whole
// lines, with context on each side. Spans whose context would overlap
// share a hunk, with the unchanged lines between them as context. It is for
// people reading a plan, not for patch.
func unifiedDiff(p, before, after string, hunks []hunk) string {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	type span struct{ aFrom, aTo, bFrom, bTo int }
	var groups [][]span
	shift := 0
	for _, h := range hunks {
		aStart := h.start - shift
		aEnd := aStart + len(h.orig)
		shift += (h.end - h.start) - len(h.orig)
		sp := span{
			aFrom: strings.Count(before[:aStart], "\n"), aTo: strings.Count(before[:aEnd], "\n") + 1,
			bFrom: strings.Count(after[:h.start], "\n"), bTo: strings.Count(after[:h.end], "\n") + 1,
		}
		// A span that ends at the start of a line on both sides leaves that
		// line alone, so it is context rather than a change.
		if atLineStart(before, aEnd) && atLineStart(after, h.end) {
			sp.aTo--
			sp.bTo--
		}
		if n := len(groups); n > 0 {
			last := &groups[n-1][len(groups[n-1])-1]
			if sp.aFrom < last.aTo {
				// Two spans on one line: one change to that line.
				last.aTo, last.bTo = max(last.aTo, sp.aTo), max(last.bTo, sp.bTo)
				continue
			}
			if sp.aFrom-last.aTo <= 2*diffContext {
				groups[n-1] = append(groups[n-1], sp)
				continue
			}
		}
		groups = append(groups, []span{sp})
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", p, p)
	for _, g := range groups {
		first, last := g[0], g[len(g)-1]
		lead := min(diffContext, first.aFrom)
		trail := min(diffContext, len(a)-last.aTo)
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", first.aFrom-lead+1, last.aTo+trail-(first.aFrom-lead), first.bFrom-lead+1, last.bTo+trail-(first.bFrom-lead))
		pos := first.aFrom - lead
		for _, sp := range g {
			for _, l := range a[pos:sp.aFrom] {
				fmt.Fprintf(&out, " %s\n", l)
			}
			for _, l := range a[sp.aFrom:sp.aTo] {
				fmt.Fprintf(&out, "-%s\n", l)
			}
			for _, l := range b[sp.bFrom:sp.bTo] {
				fmt.Fprintf(&out, "+%s\n", l)
			}
			pos = sp.aTo
		}
		for _, l := range a[pos : pos+trail] {
			fmt.Fprintf(&out, " %s\n", l)
		}
	}
	return out.String()
}

func atLineStart(text string, pos int) bool {
	return pos == 0 || text[pos-1] == '\n'
}
