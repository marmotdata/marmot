package land

import (
	"strings"
	"unicode"
)

// empty are words that say nothing of what a thing is about: small words, layers of a warehouse, kinds of object and marks of age.
var empty = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and as at by for from in is of on or the to with
		copy new old temp test tmp bak
		base dim fact fct int mart raw src stg stage staging
		data dataset db info log history id idx object record schema table tbl view vw
		default main my public prod dev`) {
		empty[w] = true
	}
}

// word is one word of a name: as it was written, in small letters, and in the singular, by which words are compared.
type word struct{ written, stem string }

// firstWord returns the first word of a name that says something. A leading word equal to skip is passed over once: in a place called after a word, every name begins with it.
func firstWord(name, skip string) word {
	for _, w := range words(name) {
		if len(w.stem) < 2 || empty[w.stem] || empty[w.written] {
			continue
		}
		if skip != "" && w.stem == skip {
			skip = ""
			continue
		}
		return w
	}
	return word{}
}

// words splits a name at everything but letters and where a capital begins a word.
func words(name string) []word {
	var out []word
	var cur []rune
	end := func() {
		if len(cur) > 0 {
			w := strings.ToLower(string(cur))
			out = append(out, word{w, stem(w)})
		}
		cur = cur[:0]
	}
	runes := []rune(name)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsMark(r) {
			end()
			continue
		}
		if i > 0 && unicode.IsUpper(r) {
			before, next := runes[i-1], rune(0)
			if i+1 < len(runes) {
				next = runes[i+1]
			}
			if unicode.IsLower(before) || unicode.IsUpper(before) && unicode.IsLower(next) {
				end()
			}
		}
		cur = append(cur, r)
	}
	end()
	return out
}

// stem takes the plural off an English word, so that order and orders are one.
func stem(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 4 && (strings.HasSuffix(w, "sses") || strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes")):
		return w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		return w[:len(w)-1]
	}
	return w
}
