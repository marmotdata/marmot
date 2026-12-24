package actions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/safetext"
)

// What a plugin returns can carry text anyone who writes to the target system wrote. It is cleaned before it is saved, so what an approver reads is what is there, and so the database, which takes no NUL in JSON, never refuses to record how an action ended.

// maxShownJSON bounds each side of a before and after.
const maxShownJSON = 64 * 1024

func cleanLine(s string, n int) string { return safetext.Truncate(safetext.Line(s), n) }

func cleanText(s string, n int) string { return safetext.Truncate(safetext.Clean(s), n) }

// maxWarnings and maxWarning bound a plugin's warnings and each one's length.
const (
	maxWarnings = 20
	maxWarning  = 500
)

func cleanLines(in []string) []string {
	var out []string
	for _, s := range in[:min(len(in), maxWarnings)] {
		line := cleanLine(s, maxWarning)
		if len(line) < len(safetext.Line(s)) {
			line += " (cut short)"
		}
		out = append(out, line)
	}
	if n := len(in) - maxWarnings; n > 0 {
		out = append(out, fmt.Sprintf("Marmot left out %d more warnings.", n))
	}
	return out
}

// cleanJSON cleans every string in raw, names included. Anything that is not one JSON value is dropped.
func cleanJSON(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return nil
	}
	out, err := json.Marshal(cleanValue(v))
	if err != nil {
		return nil
	}
	return out
}

func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func cleanValue(v any) any {
	switch t := v.(type) {
	case string:
		return safetext.Clean(t)
	case []any:
		for i := range t {
			t[i] = cleanValue(t[i])
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[safetext.Clean(k)] = cleanValue(e)
		}
		return out
	}
	return v
}

// shownJSON is cleanJSON within maxShownJSON. What does not fit is left out and warned about, so nobody takes a missing side for an empty one.
const tooLargeToShow = "The state %s is too large to show."

func shownJSON(raw json.RawMessage, what string, warnings *[]string) json.RawMessage {
	out := cleanJSON(raw)
	if len(out) > maxShownJSON {
		*warnings = append(*warnings, fmt.Sprintf(tooLargeToShow, what))
		return nil
	}
	return out
}

func planOf(p *pluginsdk.ToolPlan) *Plan {
	if p == nil {
		return &Plan{}
	}
	out := &Plan{
		Target: cleanLine(p.Target, 512), TargetKind: cleanLine(string(p.TargetKind), 100), Summary: cleanLine(p.Summary, 1000),
		Diff: cleanText(p.Diff, maxShownJSON), Precondition: p.Precondition, Warnings: cleanLines(p.Warnings),
	}
	if len(p.Diff) > maxShownJSON {
		out.Warnings = append(out.Warnings, "The diff is too large to show in full.")
	}
	if len(safetext.Line(p.Summary)) > len(out.Summary) {
		out.Warnings = append(out.Warnings, "The summary is too long to show in full.")
	}
	if len(safetext.Line(p.Target)) > len(out.Target) {
		out.Warnings = append(out.Warnings, "The target's name is too long to show in full.")
	}
	out.TargetCleaned = p.Target != out.Target || string(p.TargetKind) != out.TargetKind
	out.Before = shownJSON(p.Before, "before the change", &out.Warnings)
	out.After = shownJSON(p.After, "after the change", &out.Warnings)
	return out
}

// resultOf is what a plugin answered as it is saved. inverse is the tool it declares undoes the one that ran, empty when none does. An undo that is some other tool is dropped, and so is one the database cannot hold as it is: cleaning it would put back something else, and refusing it would lose how the change ended. Why one was dropped, here or by the runner, is kept and is the first warning.
func resultOf(r *pluginsdk.ToolResult, inverse string) *Result {
	if r == nil {
		return nil
	}
	out := &Result{Target: cleanLine(r.Target, 512), TargetKind: cleanLine(string(r.TargetKind), 100), Summary: cleanLine(r.Summary, 1000)}
	switch {
	case r.Undo == nil && slices.Contains(r.Warnings, pluginserve.UndoDroppedWarning):
		out.UndoDropped = pluginserve.UndoDroppedWarning
	case r.Undo == nil:
	case r.Undo.Tool != inverse:
		out.UndoDropped = "The plugin returned an undo that is not the one it declares, so it was dropped."
	case !storable(r.Undo.Params):
		out.UndoDropped = "The plugin returned an undo that holds characters Marmot cannot keep, so it was dropped."
	default:
		out.Undo = &UndoCall{Action: r.Undo.Tool, Params: r.Undo.Params}
	}
	warnings := r.Warnings
	if out.UndoDropped != "" {
		warnings = append([]string{out.UndoDropped}, slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return w == out.UndoDropped })...)
	}
	out.Warnings = cleanLines(warnings)
	out.Before = shownJSON(r.Before, "before the change", &out.Warnings)
	out.After = shownJSON(r.After, "after the change", &out.Warnings)
	return out
}

// storable reports whether v reads back from the database as it was written, which text with a NUL or broken UTF-8 does not.
func storable(v any) bool {
	switch t := v.(type) {
	case string:
		return utf8.ValidString(t) && !strings.ContainsRune(t, 0)
	case []string:
		return !slices.ContainsFunc(t, func(s string) bool { return !storable(s) })
	case []any:
		return !slices.ContainsFunc(t, func(e any) bool { return !storable(e) })
	case map[string]any:
		for k, e := range t {
			if !storable(k) || !storable(e) {
				return false
			}
		}
	}
	return true
}

// hasHidden returns the name of a parameter whose text holds characters nobody can see, or that show as blank, which an approver would be shown a different value for than the one sent.
func hasHidden(params map[string]any) (string, bool) {
	for _, name := range slices.Sorted(maps.Keys(params)) {
		if slices.ContainsFunc(stringsIn(params[name]), hidden) {
			return name, true
		}
	}
	return "", false
}

// stringsIn returns the text a parameter holds, which is one string or a list of them.
func stringsIn(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []string:
		return t
	case []any:
		var out []string
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// hidden reports text with a character that is not seen: one safetext drops, one that shows as blank, a variation selector with nothing before it that has variants, or a space other than the plain one at either end. Such a space inside text is ordinary in some languages, so readingWarnings mentions it instead.
func hidden(s string) bool {
	if safetext.Clean(s) != s || strings.TrimFunc(s, unusualSpace) != s {
		return true
	}
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case blank(r):
			return true
		case r >= 0xFE00 && r <= 0xFE0F:
			if i == 0 || !hasVariants(runes[i-1]) && !(i+1 < len(runes) && runes[i+1] == 0x20E3) {
				return true
			}
		}
	}
	return false
}

// blank reports a character that takes up space or none and draws nothing, though Unicode calls it a letter, a mark or a symbol.
func blank(r rune) bool {
	switch r {
	case 0x034F, 0x115F, 0x1160, 0x17B4, 0x17B5, 0x2800, 0x3164, 0xFFA0, 0x1D159:
		return true
	}
	return r >= 0x180B && r <= 0x180F
}

func unusualSpace(r rune) bool { return r != ' ' && unicode.Is(unicode.Zs, r) }

// hasVariants reports a character a variation selector changes the look of: an emoji or other symbol, or a Han character.
func hasVariants(r rune) bool {
	return r >= 0x80 && !unicode.IsLetter(r) && !unicode.IsSpace(r) || unicode.Is(unicode.Han, r)
}

// maxReadingWarnings bounds the words readingWarnings names.
const maxReadingWarnings = 5

// readingWarnings says where what an approver reads may not be what it looks like: a word that mixes alphabets, such as a Latin name with one Cyrillic letter, and unusual spaces.
func readingWarnings(p *Proposal) []string {
	var out []string
	more := 0
	add := func(s string) {
		if len(out) == maxReadingWarnings {
			more++
			return
		}
		out = append(out, s)
	}
	check := func(what, s string) {
		for _, w := range mixedWords(s) {
			add(fmt.Sprintf("%q in %s mixes %s letters, which can look alike.", cleanLine(w.text, 100), what, strings.Join(w.scripts, " and ")))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Params)) {
		texts := stringsIn(p.Params[name])
		for _, s := range texts {
			check("the parameter "+name, s)
		}
		if slices.ContainsFunc(texts, func(s string) bool { return strings.ContainsFunc(s, unusualSpace) }) {
			add("The parameter " + name + " holds a space that is not the usual one.")
		}
		if p.UndoOf != "" && slices.ContainsFunc(texts, hidden) {
			add("The " + name + " it puts back holds characters that cannot be seen.")
		}
	}
	check("the target", p.Plan.Target)
	if strings.ContainsFunc(p.Plan.Target, func(r rune) bool { return blank(r) || unusualSpace(r) }) {
		add("The target's name holds characters that show as blank.")
	}
	check("the summary", p.Plan.Summary)
	check("the diff", p.Plan.Diff)
	if more > 0 {
		out = append(out, fmt.Sprintf("Marmot left out %d more warnings like these.", more))
	}
	return out
}

type mixedWord struct {
	text    string
	scripts []string
}

// mixedWords returns the words of s whose letters come from more than one alphabet. Chinese, Japanese and Korean writing is left out, since it is mixed with Latin as a matter of course and looks nothing like it.
func mixedWords(s string) []mixedWord {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= 0x80 }) {
		return nil
	}
	var out []mixedWord
	for _, word := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r) }) {
		var found []string
		for _, r := range word {
			if name := alphabet(r); name != "" && !slices.Contains(found, name) {
				found = append(found, name)
			}
		}
		if len(found) > 1 && !slices.ContainsFunc(out, func(w mixedWord) bool { return w.text == word }) {
			slices.Sort(found)
			out = append(out, mixedWord{word, found})
		}
	}
	return out
}

func alphabet(r rune) string {
	switch {
	case !unicode.IsLetter(r):
		return ""
	case r < 0x80, unicode.Is(unicode.Latin, r):
		return "Latin"
	case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo, unicode.Common, unicode.Inherited):
		return ""
	}
	for name, table := range unicode.Scripts {
		if unicode.Is(table, r) {
			return name
		}
	}
	return ""
}

// decodeParams reads saved parameters with whole numbers as int64, so the approval digest covers exactly the values that were planned.
func decodeParams(data []byte) (map[string]any, error) {
	if len(data) == 0 {
		return map[string]any{}, nil
	}
	v, err := decodeJSON(data)
	if err != nil {
		return nil, fmt.Errorf("decoding parameters: %w", err)
	}
	out, ok := v.(map[string]any)
	if !ok {
		return map[string]any{}, nil
	}
	for k, v := range out {
		if n, ok := v.(json.Number); ok {
			i, err := n.Int64()
			if err != nil {
				return nil, fmt.Errorf("parameter %s is not a whole number", k)
			}
			out[k] = i
		}
	}
	return out, nil
}

// checkParams holds params to the tool's manifest and returns them with every whole number as int64.
func checkParams(spec pluginsdk.ToolSpec, params map[string]any) (map[string]any, error) {
	if err := pluginsdk.ValidateParams(spec, params); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		switch n := v.(type) {
		case float64:
			v = int64(n)
		case int:
			v = int64(n)
		case int32:
			v = int64(n)
		case json.Number:
			i, err := n.Int64()
			if err != nil {
				return nil, fmt.Errorf("%s must be a whole number", k)
			}
			v = i
		}
		out[k] = v
	}
	return out, nil
}
