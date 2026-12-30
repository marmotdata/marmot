package assistant

import "strings"

// newlySaid is what a text says beyond what the person was already told in the same turn. A model that answers beside a button hears of the button next and often writes its answer again, perhaps with a sentence more or its last one changed. Any other text is given as it is.
func newlySaid(told []string, text string) string {
	for _, before := range told {
		n := 0
		for n < len(before) && n < len(text) && before[n] == text[n] {
			n++
		}
		for n > 0 && !endsSentence(text, n) {
			n--
		}
		rest := strings.TrimSpace(before[n:])
		// It says the same up to the last sentence, which one word alike does not make
		if n*2 < len(before) || severalSentences(rest) || splitsBlock(text, n) {
			continue
		}
		return strings.TrimSpace(text[n:])
	}
	return text
}

func endsSentence(text string, at int) bool {
	if at == len(text) || text[at] == '\n' {
		return true
	}
	if text[at] != ' ' {
		return false
	}
	before := strings.TrimRight(text[:at], "*_\"')]”")
	return before != "" && strings.ContainsRune(".!?", rune(before[len(before)-1]))
}

func severalSentences(text string) bool {
	for i := 1; i < len(text); i++ {
		if endsSentence(text, i) {
			return true
		}
	}
	return false
}

// splitsBlock reports whether a text cut there would leave a part of a code block or a table without its beginning.
func splitsBlock(text string, at int) bool {
	return strings.Count(text[:at], "```")%2 == 1 || strings.HasPrefix(strings.TrimLeft(text[at:], " \n"), "|") && !strings.HasPrefix(text[at:], "\n\n")
}
