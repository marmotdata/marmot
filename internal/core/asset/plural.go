package asset

import (
	"strings"
	"unicode"
)

// TypeInPlural is how a sentence names several assets of a type, such as views, data sources or DAGs.
func TypeInPlural(assetType string) string {
	words := strings.Fields(assetType)
	for i, w := range words {
		// A word with a capital further on is an abbreviation or a name.
		if strings.IndexFunc(w[1:], unicode.IsUpper) < 0 {
			words[i] = strings.ToLower(w)
		}
	}
	s := strings.Join(words, " ")
	switch {
	case s == "":
		return "assets"
	case s == "person":
		return "people"
	case strings.HasSuffix(s, "y") && len(s) > 1 && !strings.ContainsRune("aeiou", rune(s[len(s)-2])):
		return s[:len(s)-1] + "ies"
	case strings.HasSuffix(s, "s"), strings.HasSuffix(s, "x"), strings.HasSuffix(s, "ch"), strings.HasSuffix(s, "sh"):
		return s + "es"
	}
	return s + "s"
}
