package evals

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// This file reads the figures of an answer and of a query's rows and compares them with the truth. It shares no code with the assistant's own checks on purpose: a mistake in those would otherwise hide itself here.

// written is a number as an answer writes it.
type written struct {
	value float64
	// slack is the most the number may be from what it stands for, given the digits it is written to: 0.05 for 82.0
	slack float64
	// whole is a plain whole number, which stands only for itself
	whole bool
	// percent and currency are what stands beside it
	percent  bool
	currency string
	start    int
	text     string
}

// same are characters that models write in several ways and that read alike.
var same = strings.NewReplacer("\u00a0", " ", "\u202f", " ", "\u2009", " ", "\u2007", " ",
	"\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2014", "-", "\u2212", "-", "’", "'")

// Digits with one kind of separator between thousands, or none, and a fraction. The first that fits is taken, so the most specific come first.
var digits = regexp.MustCompile(`\d{1,3}(?:,\d{3})+(?:\.\d+)?|\d{1,3}(?: \d{3})+(?:[.,]\d+)?|\d{1,3}(?:'\d{3})+(?:\.\d+)?|\d{1,3}(?:\.\d{3})+,\d+|\d{1,3}(?:\.\d{3}){2,}|\d+(?:[.,]\d+)?`)

var (
	beside     = regexp.MustCompile(`(?i)^(?:(k|m|bn)| ?(thousand|million|billion))\b`)
	unitAfter  = regexp.MustCompile(`^[A-Za-z]{1,4}(?:[^A-Za-z0-9_]|$)`)
	ordinal    = regexp.MustCompile(`^(?:st|nd|rd|th)\b`)
	perCent    = regexp.MustCompile(`(?i)^ ?(?:%|per ?cent\b)`)
	signAfter  = regexp.MustCompile(`^ ?([$£€¥₹])`)
	codeAfter  = regexp.MustCompile(`^ ?(USD|GBP|EUR|JPY|INR|CHF|AUD|CAD|NZD|SEK|NOK|DKK)\b`)
	nameAfter  = regexp.MustCompile(`(?i)^(?: [a-z]+)? (dollars?|euros?|pounds?|sterling|pence|cents?|yen|rupees?)\b`)
	signBefore = regexp.MustCompile(`([$£€¥₹]|\b(?:USD|GBP|EUR|JPY|INR|CHF|AUD|CAD|NZD|SEK|NOK|DKK)) ?-?$`)
	// Dates and times are not figures: 2026-11-30, 30 November 2026, November 2026, Dec 15, 08:15:46
	month    = `(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sept?(?:ember)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)`
	dateText = regexp.MustCompile(`(?i)\b\d{4}-\d{2}(?:-\d{2})?(?:[t ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?z?)?\b|\b\d{1,2}:\d{2}(?::\d{2})?\b|\b(?:0?[1-9]|[12]\d|3[01])(?:st|nd|rd|th)? (?:of )?` + month + `(?:,? \d{4})?\b|\b` + month + ` (?:19|20)\d{2}\b|\b` + month + ` \d{1,2}(?:st|nd|rd|th)?(?:, ?\d{4})?\b`)
)

var multipliers = map[string]float64{"k": 1e3, "thousand": 1e3, "m": 1e6, "million": 1e6, "bn": 1e9, "billion": 1e9}

var currencies = map[string]string{"$": "USD", "£": "GBP", "€": "EUR", "¥": "JPY", "₹": "INR",
	"dollar": "USD", "cent": "USD", "euro": "EUR", "pound": "GBP", "sterling": "GBP", "pence": "GBP", "yen": "JPY", "rupee": "INR"}

func currencyOf(s string) string {
	if code, ok := currencies[strings.TrimSuffix(strings.ToLower(s), "s")]; ok {
		return code
	}
	return strings.ToUpper(s)
}

// plain is text without what only styles it, every character that reads alike written the same.
func plain(text string) string {
	return strings.NewReplacer("*", "", "`", "").Replace(same.Replace(text))
}

var (
	codeBlock = regexp.MustCompile("(?s)```.*?(?:```|$)")
	inlineSQL = regexp.MustCompile("(?i)`[^`\n]*\\bselect\\b[^`\n]*`|(?im)^\\s*select\\b[^\n]*$")
	linkText  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	address   = regexp.MustCompile(`https?://\S+`)
)

// prose is what an answer says in words: without its code, and with a link's words but not its address.
func prose(reply string) string {
	reply = codeBlock.ReplaceAllString(reply, " ")
	reply = inlineSQL.ReplaceAllString(reply, " ")
	reply = linkText.ReplaceAllString(reply, "$1")
	return address.ReplaceAllString(reply, " ")
}

// blank takes spans out of a text and leaves its length as it was.
func blank(text string, spans [][]int) string {
	b := []byte(text)
	for _, m := range spans {
		for i := m[0]; i < m[1]; i++ {
			b[i] = '_'
		}
	}
	return string(b)
}

// dates are where a text has dates and times. June 24,098.52 in a table without its bars is a month and a figure, not the 24th.
func dates(text string) [][]int {
	return slices.DeleteFunc(dateText.FindAllStringIndex(text, -1), func(m []int) bool {
		return monthDay.MatchString(text[m[0]:m[1]]) && restOfFigure.MatchString(text[m[1]:])
	})
}

var (
	monthDay     = regexp.MustCompile(`(?i)^[a-z]+ \d{1,2}$`)
	restOfFigure = regexp.MustCompile(`^(?:,\d{3})+(?:\D|$)|^\.\d`)
)

// numbers are the figures a text gives. Dates and times are not, nor are the numbers in any of names, such as the 3 of Abbey Hotel 3, nor digits that are part of a word or a version.
func numbers(text string, names []string) []written {
	text = plain(text)
	text = blank(text, dates(text))
	for _, name := range names {
		if name = plain(name); strings.TrimSpace(name) == "" {
			continue
		}
		re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(name))
		spans := re.FindAllStringIndex(text, -1)
		// Van 1 is not in Van 11
		spans = slices.DeleteFunc(spans, func(m []int) bool {
			return m[1] < len(text) && isDigit(text[m[1]]) || endsWord(text[:m[0]])
		})
		text = blank(text, spans)
	}
	var out []written
	for at := 0; at < len(text); {
		m := digits.FindStringIndex(text[at:])
		if m == nil {
			break
		}
		start, end := at+m[0], at+m[1]
		at = end
		before, after := text[:start], text[end:]
		// Part of a word, a version or an address: q1, 1.2.3, v2
		if start > 0 && (endsWord(text[:start]) || text[start-1] == '.' && start > 1 && isDigit(text[start-2])) || len(after) > 1 && (after[0] == '.' || after[0] == ':') && isDigit(after[1]) {
			for at < len(text) && (isWord(text[at]) || text[at] == '.') {
				at++
			}
			continue
		}
		w, ok := parseDigits(text[start:end])
		if !ok {
			continue
		}
		w.start = start
		if by := beside.FindStringSubmatch(after); by != nil {
			mult := multipliers[strings.ToLower(by[1]+by[2])]
			if w.whole {
				w.slack = 0.5
			}
			w.value, w.slack, w.whole = w.value*mult, w.slack*mult, false
			after = after[len(by[0]):]
		} else if after != "" && isWord(after[0]) && (ordinal.MatchString(after) || !unitAfter.MatchString(after)) {
			// 3rd, or the start of an id such as 2822c16d. A unit may stand against its number: 82kg
			continue
		}
		if w.percent = perCent.MatchString(after); !w.percent {
			for _, found := range [][]string{signBefore.FindStringSubmatch(before), signAfter.FindStringSubmatch(after), codeAfter.FindStringSubmatch(after), nameAfter.FindStringSubmatch(after)} {
				if found != nil {
					w.currency = currencyOf(found[1])
					break
				}
			}
		}
		out = append(out, w)
	}
	return out
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isWord(b byte) bool {
	return isDigit(b) || b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// endsWord reports whether the last character is part of a word, as £ is not.
func endsWord(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return s != "" && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
}

// parseDigits reads digits with their separators. A single comma or point before three digits is read as English reads it: 3,349 is thousands and 1.234 a fraction.
func parseDigits(s string) (written, bool) {
	w := written{text: s}
	bare := strings.NewReplacer(" ", "", "'", "").Replace(s)
	comma, point := strings.LastIndex(bare, ","), strings.LastIndex(bare, ".")
	switch {
	case comma > point && (point >= 0 || len(bare)-comma-1 != 3):
		// 1.234,56 and 3570,44
		bare = strings.ReplaceAll(strings.ReplaceAll(bare, ".", ""), ",", ".")
	case strings.Count(bare, ".") > 1:
		bare = strings.ReplaceAll(bare, ".", "")
	default:
		bare = strings.ReplaceAll(bare, ",", "")
	}
	v, err := strconv.ParseFloat(bare, 64)
	if err != nil {
		return w, false
	}
	w.value = v
	_, frac, cut := strings.Cut(bare, ".")
	w.whole = !cut
	if cut {
		w.slack = 0.5 * math.Pow(10, -float64(len(frac)))
	}
	return w, true
}

// coarsest is how much of a figure its rounding may be: 4.6% for 4.5634 is right, and 5% says too little to tell it from another.
const coarsest = 0.02

// gives reports whether a written number is the figure wanted, rounded or not. The sign is left out, since an answer says less or more in words. A whole figure, such as a count, stands for itself alone.
func (w written) gives(want written) bool {
	near := func(v, slack float64) bool {
		if want.whole {
			return math.Abs(v-want.value) < 1e-9
		}
		// The figure wanted was itself rounded to the digits it is written to
		apart := math.Abs(v - want.value)
		return apart <= want.slack+1e-9 || slack <= coarsest*want.value && apart <= slack+1e-9
	}
	slack := w.slack
	if w.whole {
		slack = 0.5
	}
	return near(w.value, slack) || w.percent && near(w.value/100, slack/100)
}

// aFigure reads text that is nothing but a number, with or without what stands beside one.
func aFigure(s string) (written, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(plain(s)), "-")
	found := numbers(s, nil)
	if len(found) != 1 || strings.Trim(strings.Replace(s, found[0].text, "", 1), "$£€¥₹%- ") != "" {
		return written{}, false
	}
	return found[0], true
}

// answers reports whether any of the numbers is the figure wanted, or the text holds it when it is no number, such as a name or a date.
func answers(found []written, text, want string) bool {
	if w, ok := aFigure(want); ok {
		return slices.ContainsFunc(found, func(f written) bool { return f.gives(w) })
	}
	if day, ok := parseTime(strings.TrimSpace(want), dateForms); ok {
		text = plain(text)
		return slices.ContainsFunc(dates(text), func(m []int) bool { return sameDay(text[m[0]:m[1]], day) })
	}
	return strings.Contains(words(text), words(want))
}

// smallNumbers are the counts that people write as words, from two.
var smallNumbers = []string{"two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen", "fourteen", "fifteen", "sixteen", "seventeen", "eighteen", "nineteen", "twenty"}

// lengthOfTime comes after a number that says how long, such as the period a question asks about, and is no count.
var lengthOfTime = regexp.MustCompile(`^(?:full |whole |calendar |last |vollen? |ganzen? |letzten? )*(?:minute|hour|day|week|month|quarter|year|stunde|tag|woche|monat|quartal|jahr|minuto|hora|día|semana|mes|trimestre|año|heure|jour|semaine|mois|an)(?:s|n|e|en|es)?(?: |$)`)

// counted reports whether a text gives a count as a word: "Ten repairs are unfinished".
func counted(text string, count float64, numbers []string) bool {
	i := int(count) - 2
	if i < 0 || i >= len(numbers) {
		return false
	}
	parts := strings.Split(words(text), " "+numbers[i]+" ")
	return slices.ContainsFunc(parts[1:], func(after string) bool { return !lengthOfTime.MatchString(after) })
}

// sameDay reports whether a date in an answer is this day. One written without its year is taken to be of the year wanted.
func sameDay(s string, day time.Time) bool {
	s = strings.TrimSpace(ordinalInDate.ReplaceAllString(strings.Replace(s, " of ", " ", 1), "$1"))
	if t, ok := parseTime(s, dateForms); ok {
		return t.Year() == day.Year() && t.YearDay() == day.YearDay()
	}
	t, ok := parseTime(s, []string{"2 Jan", "2 January", "Jan 2", "January 2"})
	return ok && t.Month() == day.Month() && t.Day() == day.Day()
}

var ordinalInDate = regexp.MustCompile(`(\d)(?:st|nd|rd|th)\b`)

// words are text as words alone, with a space on each side, so Washer 1 is found in "Washer 1, 34" and not in "Washer 10".
func words(text string) string {
	var b strings.Builder
	b.WriteByte(' ')
	for _, r := range strings.ToLower(plain(text)) {
		if r == '\'' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 0x80 {
			b.WriteRune(r)
		} else if s := b.String(); s[len(s)-1] != ' ' {
			b.WriteByte(' ')
		}
	}
	return strings.TrimRight(b.String(), " ") + " "
}

// says reports whether a text has a word, or one that starts with it: withdraw is in withdrawn.
func says(text, word string) bool {
	return strings.Contains(words(text), strings.TrimSuffix(words(word), " "))
}

// noValue are the ways a query writes an empty value.
var noValue = []string{"", "null", "none", "nil", "unknown", "not set", "not recorded", "empty", "blank", "no value", "n/a", "-", "(none)", "(blank)", "(empty)", "(null)", "(unknown)"}

var dateForms = []string{"2006-01-02", time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02 15:04:05 -0700 MST", "2 Jan 2006", "2 January 2006", "Jan 2, 2006", "January 2, 2006", "2 Jan, 2006", "2 January, 2006", "Jan 2 2006", "January 2 2006"}

var monthForms = []string{"2006-01", "Jan 2006", "January 2006", "2006/01", "01/2006"}

func parseTime(s string, forms []string) (time.Time, bool) {
	for _, form := range forms {
		if t, err := time.Parse(form, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// sameCell reports whether a cell of a query's rows is the value wanted, whatever way it was written.
func sameCell(want *string, got string) bool {
	got = strings.TrimSpace(plain(got))
	if want == nil {
		return slices.Contains(noValue, strings.ToLower(got))
	}
	w := strings.TrimSpace(plain(*want))
	if day, ok := parseTime(w, dateForms); ok {
		if t, ok := parseTime(got, dateForms); ok {
			return t.Truncate(24 * time.Hour).Equal(day.Truncate(24 * time.Hour))
		}
		if day.Day() != 1 {
			return false
		}
		// The first of a month stands for the month where rows are by month
		if t, ok := parseTime(got, monthForms); ok {
			return t.Year() == day.Year() && t.Month() == day.Month()
		}
		return strings.EqualFold(got, day.Format("January")) || strings.EqualFold(got, day.Format("Jan"))
	}
	if f, ok := aFigure(w); ok {
		g, ok := aFigure(got)
		sameSign := strings.HasPrefix(w, "-") == strings.HasPrefix(got, "-")
		return ok && (sameSign || g.value == 0) && g.gives(f)
	}
	switch strings.ToLower(w) {
	case "true", "false":
		short := map[string]string{"t": "true", "f": "false", "yes": "true", "no": "false"}
		if v, ok := short[strings.ToLower(got)]; ok {
			got = v
		}
	}
	return words(w) == words(got)
}

// sameRow reports whether a row holds every value wanted, each in a cell of its own. It may hold more, such as an id or a count that nobody asked for.
func sameRow(want []*string, got []string) bool {
	if len(want) == 0 {
		return true
	}
	for i, cell := range got {
		if sameCell(want[0], cell) && sameRow(want[1:], slices.Delete(slices.Clone(got), i, i+1)) { //nolint:gosec // G602: want has a value, as checked above
			return true
		}
	}
	return false
}

// sameRows reports whether rows are the list's: as many, each one of the list's. Where the order counts, rows with the same place are tied, and any order among them is right.
func sameRows(list *seeds.List, rows [][]string, ordered bool) bool {
	if list == nil || len(rows) != len(list.Rows) {
		return false
	}
	if !ordered {
		return matched(list.Rows, rows)
	}
	for from := 0; from < len(list.Rows); {
		to := from + 1
		for to < len(list.Rows) && list.Places[to] == list.Places[from] {
			to++
		}
		if !matched(list.Rows[from:to], rows[from:to]) {
			return false
		}
		from = to
	}
	return true
}

// matched reports whether every row wanted can be given a row of its own. A row that would do for two is moved to the one that has no other.
func matched(want [][]*string, rows [][]string) bool {
	owner := make([]int, len(rows))
	for i := range owner {
		owner[i] = -1
	}
	var place func(w int, tried []bool) bool
	place = func(w int, tried []bool) bool {
		for i, row := range rows {
			if tried[i] || !sameRow(want[w], row) {
				continue
			}
			tried[i] = true
			if owner[i] < 0 || place(owner[i], tried) {
				owner[i] = w
				return true
			}
		}
		return false
	}
	for w := range want {
		if !place(w, make([]bool, len(rows))) {
			return false
		}
	}
	return true
}

// tableRows are the heading and every row of a query's result as the model was given it.
func tableRows(result string) (columns []string, rows [][]string) {
	table := 0
	for line := range strings.Lines(result) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			if table > 0 {
				break
			}
			continue
		}
		var cells []string
		var cell strings.Builder
		inner := strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
		for i := 0; i < len(inner); i++ {
			switch {
			case inner[i] == '\\' && i+1 < len(inner) && inner[i+1] == '|':
				cell.WriteByte('|')
				i++
			case inner[i] == '|':
				cells = append(cells, strings.TrimSpace(cell.String()))
				cell.Reset()
			default:
				cell.WriteByte(inner[i])
			}
		}
		cells = append(cells, strings.TrimSpace(cell.String()))
		switch table++; table {
		case 1:
			columns = cells
		case 2:
			// the line under the heading
		default:
			rows = append(rows, cells)
		}
	}
	return columns, rows
}
