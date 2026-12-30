package notes

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// word is a word of a text in the form it is compared in, so that 2am is 02:00 and Wednesdays is Wednesday, and as it was written.
type word struct {
	key, shown string
}

const no = "not"

var (
	clockTime = regexp.MustCompile(`(?i)\b(\d{1,2})(?:[:h](\d{2})\b|\.(\d{2})(\s?[ap]\.?m\b))?(\s?[ap]\.?m\b)?`)
	kilo      = regexp.MustCompile(`(?i)\b(\d+)k\b`)
	quoted    = regexp.MustCompile("\"[^\"\n]+\"|“[^”\n]+”|«[^»\n]+»|`[^`\n]+`|'[^'\\s]+'")
	// pieces are words, numbers and every sign that says something, so that nothing goes by without being compared.
	pieces    = regexp.MustCompile(`\d\d:\d\d|\d+(?:[.,]\d+)*|[\p{L}\p{M}_][\p{L}\p{M}\p{N}_]*|[\p{N}\p{Sm}\p{Sc}\p{So}%]`)
	thousands = regexp.MustCompile(`^\d{1,3}(?:,\d{3})+(?:\.\d+)?$`)
	below     = regexp.MustCompile(`^[(\[]?[-−–]\d`)
	chunks    = regexp.MustCompile(`\S+`)
)

// small are the words that say nothing by themselves, so whose they are does not matter. A word that changes what is said, such as never, all or without, is not among them.
var small = wordSet(`a an the is are am be been was were it its this that these those and or of in on at to for from by with as has have had do does did will can also their there they them we our i my you your so then now currently run runs means kept stored held
	table column field value data
	el la los las un una de del que es son y o en con por para se su al lo
	os um uma do da dos das em na ao e
	le les des du et est sont dans pour sur au
	der die das den dem ein eine und ist sind im zu fur mit von auf
	het een van op te voor zijn
	il gli di che sono per`)

var refusing = wordSet(`not no never none nor neither cannot cant dont doesnt didnt isnt arent wasnt wont shouldnt mustnt nunca jamas jamais nao nem ni ne pas nicht nie nein kein keine keinen niet nooit geen non`)

var numbers = map[string]string{"two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9", "ten": "10", "eleven": "11", "twelve": "12", "noon": "12:00", "midnight": "00:00"}

// changing are the words that say of the old value of a fact that it is the old one.
var changing = wordSet(`not longer anymore used previously before earlier formerly instead old rather than until`)

// asking are the words a question may start with.
var asking = wordSet(`what when how which who whose why where`)

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// wordsOf splits a text into its words, without the small ones.
func wordsOf(text string) []word {
	text = visible(text)
	text = strings.NewReplacer("’", "'", "‘", "'", "\u200c", "", "\u200d", "", "⁄", "/", "∕", "/", "≠", " not = ", "!=", " not = ").Replace(text)
	text = strings.Map(plainDigit, text)
	text = kilo.ReplaceAllString(clockTime.ReplaceAllStringFunc(text, asClock), "${1}000")
	inQuotes := quoted.FindAllStringIndex(text, -1)
	var out []word
	for _, at := range chunks.FindAllStringIndex(text, -1) {
		chunk := text[at[0]:at[1]]
		isQuoted := slices.ContainsFunc(inQuotes, func(q []int) bool { return at[0] < q[1] && at[1] > q[0] })
		out = append(out, wordsIn(chunk, isQuoted || isCode(chunk, text[:at[0]]))...)
	}
	return out
}

// visible is a text without the characters nobody sees, which a model may add and which say nothing.
func visible(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Variation_Selector, r) || strings.ContainsRune("\u034f\u115f\u1160\u17b4\u17b5\u3164\uffa0", r) {
			return -1
		}
		return r
	}, llm.Scrub(text))
}

// hasLetter reports whether a piece of a text is a word or a number, and not a sign.
func hasLetter(piece string) bool {
	return strings.ContainsFunc(piece, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) })
}

// plainDigit turns a digit of any script into the one it stands for.
func plainDigit(r rune) rune {
	if r < 0x80 || !unicode.IsDigit(r) {
		return r
	}
	// Unicode keeps the digits of a script in order, ten at a time
	n := rune(0)
	for unicode.IsDigit(r - n - 1) {
		n++
	}
	return '0' + n%10
}

// isCode reports whether a chunk is written in capitals, as a status, a country or a unit is, and is not a word that opens a sentence, or I.
func isCode(chunk, before string) bool {
	letters := strings.Trim(chunk, `.,;:!?()[]{}"'`)
	if letters == "" || letters == "I" || strings.ContainsFunc(letters, func(r rune) bool { return r < 'A' || r > 'Z' }) {
		return false
	}
	before = strings.TrimSpace(before)
	return len(letters) > 1 || !small[strings.ToLower(letters)] || before != "" && !strings.HasSuffix(before, ".") && !strings.HasSuffix(before, "!") && !strings.HasSuffix(before, "?")
}

// wordsIn returns the words of a chunk. One that is a code or in quotes is a name even where it is spelled as a small word is, and is then told apart from that word by its capitals.
func wordsIn(chunk string, name bool) []word {
	var out []word
	negative := below.MatchString(chunk)
	chunk = strings.ReplaceAll(fold(chunk), "n't", " "+no)
	chunk = strings.TrimSuffix(strings.TrimRight(chunk, `.,;:!?)]}"`), "'s")
	for _, p := range pieces.FindAllString(chunk, -1) {
		for _, piece := range apart(p) {
			w := word{key: piece, shown: piece}
			switch {
			case small[piece]:
				if !name {
					continue
				}
				w.key = strings.ToUpper(piece)
				w.shown = w.key
			case refusing[piece]:
				w.key = no
			case numbers[piece] != "":
				w.key = numbers[piece]
			case piece[0] >= '0' && piece[0] <= '9':
				if thousands.MatchString(piece) {
					w.key = strings.ReplaceAll(piece, ",", "")
				}
			default:
				w.key = stem(piece)
			}
			if negative {
				w.key, w.shown, negative = "-"+w.key, "-"+w.shown, false
			}
			out = append(out, w)
		}
	}
	return out
}

// apart splits a piece written in a script that puts no spaces between words into its letters.
func apart(piece string) []string {
	if !strings.ContainsFunc(piece, unspaced) {
		return []string{piece}
	}
	var out []string
	for _, r := range piece {
		if last := len(out) - 1; last >= 0 && !unspaced(r) && !unspaced([]rune(out[last])[0]) {
			out[last] += string(r)
		} else {
			out = append(out, string(r))
		}
	}
	return out
}

func unspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// fold writes a text in small letters without accents.
func fold(s string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if r >= 0x300 && r <= 0x36f {
			return -1
		}
		return r
	}, norm.NFKD.String(s)))
}

// stem takes off the endings English and its neighbours give one word, which is all a comparison of two wordings of one sentence needs.
func stem(w string) string {
	for _, end := range []string{"ing", "ed", "es", "s", "e"} {
		if cut, ok := strings.CutSuffix(w, end); ok && len(cut) >= 3 && cut != no && !strings.ContainsAny(w, "_0123456789") {
			return cut
		}
	}
	return w
}

// asClock writes a time of day as 02:00, and leaves any other number as it is.
func asClock(s string) string {
	m := clockTime.FindStringSubmatch(s)
	minutes := m[2] + m[3]
	half := strings.ToLower(strings.TrimSpace(m[4] + m[5]))
	if minutes == "" && half == "" {
		return s
	}
	hour, _ := strconv.Atoi(m[1])
	if minutes == "" {
		minutes = "00"
	}
	switch {
	case strings.HasPrefix(half, "p") && hour < 12:
		hour += 12
	case strings.HasPrefix(half, "a") && hour == 12:
		hour = 0
	}
	if hour > 24 || minutes > "59" {
		return s
	}
	return fmt.Sprintf("%02d:%s", hour, minutes)
}

// vocabulary is the set of words of some texts.
type vocabulary map[string]bool

func vocabularyOf(texts ...string) vocabulary {
	out := vocabulary{}
	for _, t := range texts {
		for _, w := range wordsOf(t) {
			out[w.key] = true
		}
	}
	return out
}

const (
	// maxOld is how many words an old value has at most, such as 4 hours in no longer 4 hours.
	maxOld = 3
	// maxNameWords and maxNameParts are how long the name of an asset may be to be let through without the person having written it. A longer one is a sentence, which whoever named the asset would be putting in the person's mouth.
	maxNameWords = 3
	maxNameParts = 5
)

// inNames marks which words of a text are part of one of the names, written as it is.
func inNames(words []word, names []string) []bool {
	named := make([]bool, len(words))
	long := false
	for _, name := range names {
		// Several names of more than one word would make a sentence nobody wrote
		several := len(strings.Fields(name)) > 1
		if several && long {
			continue
		}
		n := wordsOf(name)
		if len(n) == 0 || len(n) > maxNameParts || len(strings.Fields(name)) > maxNameWords {
			continue
		}
		for i := 0; i+len(n) <= len(words); i++ {
			if slices.EqualFunc(words[i:i+len(n)], n, func(a, b word) bool { return a.key == b.key }) {
				for j := range n {
					named[i+j] = true
				}
				long = long || several
			}
		}
	}
	return named
}

// notTheirs returns the words of a text the person did not write, but for the names of what it is about and the old value of the fact it replaces, and how many it has that are theirs and no name. An old value has to be said to be one, as in no longer 4, so that the old fact is not told again as the new.
func notTheirs(text string, own, old vocabulary, names []string) (words []string, theirs int) {
	all := wordsOf(text)
	named := inNames(all, names)
	onlyOld := func(w word) bool { return old[w.key] && !own[w.key] }
	left := 0
	for i, w := range all {
		mine := own[w.key]
		switch {
		case len(old) > 0 && changing[w.shown] || len(old) > 0 && w.key == no:
			next := slices.IndexFunc(all[i:], func(n word) bool { return n.key != no && !changing[n.shown] })
			if next >= 0 && onlyOld(all[i+next]) {
				left = maxOld
				continue
			}
		case mine && !old[w.key]:
			left = 0
		case onlyOld(w) && left > 0:
			left--
			continue
		}
		switch {
		case named[i]:
		case mine:
			theirs++
		case !slices.Contains(words, w.shown):
			words = append(words, w.shown)
		}
	}
	return words, theirs
}

// interjection is what answers something said before, such as no, or no that's not right, and denies nothing in the sentence after it.
var interjection = regexp.MustCompile(`(?i)^\s*(?:(?:no|nope|nein|non|nee|nej|não|nao|sorry|that['’]?s|that is|this is|it['’]?s|not|wrong|right|true|correct|quite)\s*)+[,.:;!-]\s*`)

// denies reports whether a sentence says no to something, but for the old value of a fact.
func denies(text string, own, old vocabulary) bool {
	words := wordsOf(interjection.ReplaceAllString(text, ""))
	for i, w := range words {
		if w.key != no {
			continue
		}
		next := slices.IndexFunc(words[i:], func(n word) bool { return n.key != no && !changing[n.shown] })
		if next < 0 || !old[words[i+next].key] || own[words[i+next].key] {
			return true
		}
	}
	return false
}

// sameWords is a text in a form that two wordings with the same words in the same order share.
func sameWords(text string) string {
	words := wordsOf(text)
	keys := make([]string, len(words))
	for i, w := range words {
		keys[i] = w.key
	}
	return strings.Join(keys, " ")
}

var (
	generated = regexp.MustCompile(`[A-Za-z0-9]{8,}`)
	hexKey    = regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`)
	// credential is a value with a digit in it that the sentence itself calls a password or the like.
	credential = regexp.MustCompile(`(?i)\b(?:password|passwd|passphrase|pwd|secret|token|credential|pin|(?:api|access)[ _-]?key)s?\b["']?\s*(?:is|was|are|for\s+\S+\s+is|[:=])?\s*["'` + "`" + `]?([^\s"'` + "`" + `]*\d[^\s"'` + "`" + `]*)`)
)

// secrets returns what a text holds that looks like a credential of a service whose format is not known: a long key, or what is called a password.
func secrets(text string) []string {
	out := hexKey.FindAllString(text, -1)
	for _, m := range credential.FindAllStringSubmatch(text, -1) {
		if len(m[1]) >= 4 {
			out = append(out, m[1])
		}
	}
	for _, run := range generated.FindAllString(text, -1) {
		if looksGenerated(run) {
			out = append(out, run)
		}
	}
	return out
}

// looksGenerated reports whether a run of letters and digits changes between small letters, capitals and digits as often as nobody writes.
func looksGenerated(run string) bool {
	changes, last, kinds := 0, 0, 0
	for i, r := range run {
		kind := 1
		switch {
		case unicode.IsUpper(r):
			kind = 2
		case unicode.IsDigit(r):
			kind = 3
		}
		if i > 0 && kind != last {
			changes++
		}
		last, kinds = kind, kinds|1<<kind
	}
	return changes >= 5 && changes*2 >= len(run) && kinds == 1<<1|1<<2|1<<3
}
