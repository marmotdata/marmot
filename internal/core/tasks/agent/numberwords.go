package agent

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Numbers the task's author wrote in words. A person writes "ten days" and an answer says "10 days", which is the author's number and not one the model made up. Each allows its own digits and nothing else: what may be read more than one way allows nothing, and the answer then has to cite the number or leave it in words.

var (
	smallNumbers = map[string]int{
		"zero": 0, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9,
		"ten": 10, "eleven": 11, "twelve": 12, "thirteen": 13, "fourteen": 14, "fifteen": 15, "sixteen": 16, "seventeen": 17, "eighteen": 18, "nineteen": 19,
	}
	tensNumbers = map[string]int{"twenty": 20, "thirty": 30, "forty": 40, "fifty": 50, "sixty": 60, "seventy": 70, "eighty": 80, "ninety": 90}
	bigNumbers  = map[string]int{"thousand": 1_000, "million": 1_000_000}

	// oneOf are the words that make "one" a count and not a pronoun.
	oneOf = regexp.MustCompile(`^(?:second|minute|hour|day|night|week|month|quarter|year|percent)$`)
	// partOf are the words after a number that make it part of another: two thirds, one point five, twenty first.
	partOf = regexp.MustCompile(`^(?:point|half|halves|(?:first|second|third|fourth|fifth|sixth|seventh|eighth|ninth|tenth|hundredth|thousandth)s?|dozens|hundreds|thousands|millions|billion|trillion)$`)
)

// spelledWord is a word of a text, with joined set when only a space or a hyphen stands between it and the one before.
type spelledWord struct {
	text   string
	joined bool
	upper  bool
}

func spelledWords(text string) []spelledWord {
	var out []spelledWord
	var word, gap strings.Builder
	flush := func() {
		if word.Len() == 0 {
			return
		}
		w := word.String()
		between := gap.String()
		out = append(out, spelledWord{
			text: strings.ToLower(w), upper: unicode.IsUpper([]rune(w)[0]),
			joined: len(out) > 0 && (strings.TrimSpace(between) == "" && strings.Count(between, "\n") < 2 || between == "-" || between == "\u2010" || between == "\u2011"),
		})
		word.Reset()
		gap.Reset()
	}
	for _, r := range text {
		if isWordRune(r) {
			word.WriteRune(r)
			continue
		}
		flush()
		gap.WriteRune(r)
	}
	flush()
	return out
}

func isNumberWord(w string) bool {
	_, small := smallNumbers[w]
	_, tens := tensNumbers[w]
	_, big := bigNumbers[w]
	return small || tens || big || w == "hundred" || w == "dozen"
}

// spelledNumbers are the numbers text writes in words.
func spelledNumbers(text string) []int {
	words := spelledWords(text)
	at := func(i int) string {
		if i < 0 || i >= len(words) {
			return ""
		}
		return words[i].text
	}
	// next is the word at i when it goes on from the one before.
	next := func(i int) string {
		if i >= len(words) || !words[i].joined {
			return ""
		}
		return words[i].text
	}
	// belowHundred reads one number under a hundred at i and says where it ends, i itself when there is none.
	belowHundred := func(i int, word func(int) string) (int, int) {
		if n, ok := smallNumbers[word(i)]; ok {
			return n, i + 1
		}
		n, ok := tensNumbers[word(i)]
		if !ok {
			return 0, i
		}
		if unit := smallNumbers[next(i+1)]; unit >= 1 && unit <= 9 {
			return n + unit, i + 2
		}
		return n, i + 1
	}
	// belowThousand reads one with its hundreds, where "a hundred" is one of them.
	belowThousand := func(i int, word func(int) string) (int, int) {
		n, end := belowHundred(i, word)
		if word(i) == "a" && (next(i+1) == "hundred" || bigNumbers[next(i+1)] > 0) {
			n, end = 1, i+1
		}
		if end == i || next(end) != "hundred" || n > 99 {
			return n, end
		}
		n, end = n*100, end+1
		from := end
		if next(from) == "and" {
			from++
		}
		if more, stop := belowHundred(from, next); stop > from {
			return n + more, stop
		}
		return n, end
	}

	var out []int
	for i := 0; i < len(words); {
		start := i
		if at(i) == "a" && next(i+1) == "dozen" && at(i-1) != "half" {
			out, i = append(out, 12), i+2
			continue
		}
		n, end := belowThousand(i, at)
		if end == i {
			i++
			continue
		}
		scale := bigNumbers[next(end)]
		if scale == 0 && next(end) == "dozen" {
			n, end = n*12, end+1
		}
		// The thousands after the millions, and what is left after either
		for total := 0; scale > 0; {
			total, end = total+n*scale, end+1
			from := end
			if next(from) == "and" {
				from++
			}
			more, stop := belowThousand(from, next)
			if stop == from {
				n = total
				break
			}
			if smaller := bigNumbers[next(stop)]; smaller > 0 && smaller < scale {
				n, end, scale = more, stop, smaller
				continue
			}
			n, end = total+more, stop
			break
		}
		i = end
		// Straight before or after another number it may be read more than one way
		if isNumberWord(next(end)) {
			for isNumberWord(next(i)) {
				i++
			}
			continue
		}
		switch {
		case partOf.MatchString(next(end)):
			for i++; isNumberWord(next(i)); i++ {
			}
		case next(end) == "and" && next(end+1) == "a" && next(end+2) == "half":
		case n == 1 && end == start+1 && !oneOf.MatchString(next(end)):
		case words[start].upper && end < len(words) && words[end].joined && words[end].upper:
			// A name, such as Seven Dials
		default:
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// addSpelled allows the digits of the numbers text writes in words, written as that number and no other: ten allows 10, never 1.0 or 100.
func (a *allowedNumbers) addSpelled(text string) {
	for _, n := range spelledNumbers(text) {
		if a.spelled == nil {
			a.spelled = map[string]bool{}
		}
		plain := strconv.Itoa(n)
		a.spelled[plain] = true
		grouped := plain
		for i := len(plain) - 3; i > 0; i -= 3 {
			grouped = grouped[:i] + "," + grouped[i:]
		}
		a.spelled[grouped] = true
	}
}
