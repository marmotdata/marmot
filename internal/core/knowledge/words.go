package knowledge

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// words is a text read once, so that many names can be looked up in it. All of it is in small letters.
type words struct {
	text string
	all  map[string]bool
	// named are the words written as a name: in quotes, or beside the word column.
	named map[string]bool
	// dotted are the pairs of words with only a dot between them, such as orders.total.
	dotted map[string]bool
}

func inWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' }

func wordsOf(text string) *words {
	w := &words{text: strings.ToLower(text), all: map[string]bool{}, named: map[string]bool{}, dotted: map[string]bool{}}
	start, before := -1, ""
	add := func(end int) {
		word := w.text[start:end]
		w.all[word] = true
		if w.asName(start, end) {
			w.named[word] = true
		}
		if before != "" && w.text[start-1] == '.' && strings.HasSuffix(w.text[:start-1], before) {
			w.dotted[before+"."+word] = true
		}
		before, start = word, -1
	}
	for i, r := range w.text {
		switch {
		case inWord(r):
			if start < 0 {
				start = i
			}
		case start >= 0:
			add(i)
		}
	}
	if start >= 0 {
		add(len(w.text))
	}
	return w
}

const quotes = "\"'`“”‘’"

// asName reports whether what stands from start to end is in quotes or beside the word column or field.
func (w *words) asName(start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(w.text[:start])
	after, _ := utf8.DecodeRuneInString(w.text[end:])
	if strings.ContainsRune(quotes, before) && strings.ContainsRune(quotes, after) {
		return true
	}
	for _, name := range []string{"column", "field"} {
		if head, ok := strings.CutSuffix(strings.TrimRightFunc(w.text[:start], unicode.IsSpace), name); ok && unicode.IsSpace(before) && !endsInWord(head) {
			return true
		}
		if tail, ok := strings.CutPrefix(strings.TrimLeftFunc(w.text[end:], unicode.IsSpace), name); ok && unicode.IsSpace(after) && !startsInWord(tail) {
			return true
		}
	}
	return false
}

func endsInWord(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return inWord(r)
}

func startsInWord(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return inWord(r)
}

// has reports whether a name of several words stands in the text, written as ok wants it. Hardly any does, and its words tell that without reading the text.
func (w *words) has(name string, ok func(start, end int) bool) bool {
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return !inWord(r) }) {
		if !w.all[part] {
			return false
		}
	}
	for from := 0; ; {
		at := strings.Index(w.text[from:], name)
		if at < 0 {
			return false
		}
		start := from + at
		end := start + len(name)
		if !endsInWord(w.text[:start]) && !startsInWord(w.text[end:]) && ok(start, end) {
			return true
		}
		from = end
	}
}

var identifier = regexp.MustCompile(`[_.0-9]|\p{Ll}\p{Lu}`)

// column reports whether the text names a column. The name of many a column is an ordinary word, such as status or total, and counts only where it is written as a name: in quotes, after the table's name and a dot, or beside the word column.
func (w *words) column(table, column string) bool {
	if column == "" {
		return false
	}
	name, isName := strings.ToLower(column), identifier.MatchString(column)
	anywhere := func(int, int) bool { return true }
	table = strings.ToLower(table[strings.LastIndexAny(table, "./")+1:])
	oneWord := !strings.ContainsFunc(name, func(r rune) bool { return !inWord(r) })
	switch {
	case oneWord && isName:
		return w.all[name]
	case isName:
		return w.has(name, anywhere)
	case oneWord && w.named[name], !oneWord && w.has(name, w.asName):
		return true
	case oneWord && !strings.ContainsFunc(table, func(r rune) bool { return !inWord(r) }):
		return w.dotted[table+"."+name]
	}
	return w.has(table+"."+name, anywhere)
}
