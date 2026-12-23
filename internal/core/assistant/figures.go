package assistant

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// An answer about the data gives its figures in words beside the card, and gpt-oss gave some that no result held: "$8.59 K" for a card of $8.59, "ranged from $33.2 K to $52 K" for days of $33 to $52, and "$236.00" for the services a chart folded, which came to $290.59. The figures the model reads are plain and to the cent, as the card shows them; a figure an answer writes to the cent, or with a k or M after it, is checked against every number the conversation has read, and an answer with one that none of them is, at the precision it is written to, is asked for once more. A figure the answer works out from two of its own, such as a rise from the first day to the last, stands. So does a currency only the cards show: gpt-oss gave a spend in dollars as £338.31, in the British English the prompt asks for.

// numberText is digits as an answer writes them: a sign, digits with or without separators between thousands, and a fraction. A space separates thousands too, as gpt-oss writes "£12\u202f400".
var numberText = regexp.MustCompile(`-?\d(?:[\d.,'’\x{0020}\x{00A0}\x{2009}\x{202F}]*\d)?`)

// gap is the space an answer may put between a figure and its sign, multiplier or code: none, a space, or a no-break or thin one, as gpt-oss writes "$26.71\u202fM"
const gap = `[\s\x{00A0}\x{2009}\x{202F}]?`

var (
	signBefore = regexp.MustCompile(`[$£€¥]` + gap + `$`)
	// suffixAfter is what may follow a figure and belong to it: a multiplier, then a currency's code, sign or name
	suffixAfter = regexp.MustCompile(`^(?:` + gap + `(k|K|M|bn|thousand|million|billion)\b)?(?:` + gap + `(?:([A-Z]{3})\b|([$£€¥])|(euros?|dollars|pounds)\b))?`)
	digitGroups = regexp.MustCompile(`^\d{1,3}(?:\D\d{3})+$`)
)

// multipliers are what a figure's suffix multiplies it by.
var multipliers = map[string]float64{"k": 1e3, "K": 1e3, "M": 1e6, "bn": 1e9, "thousand": 1e3, "million": 1e6, "billion": 1e9}

// proseFigure is a number an answer gives, as it reads: its value, and the most it may be from what it stands for, given the digits it is written to.
type proseFigure struct {
	text  string
	value float64
	slack float64
	// other is what the digits are worth read the other way, 1234 for 1.234 as some languages write it, or the same as value.
	other float64
	// checked is a figure precise enough to hold the answer to: money to the cent, or one with a multiplier
	checked bool
	// specific is a figure that names a value rather than a count or a year: money, a fraction or a multiplier
	specific bool
	// money is a figure with a currency's sign, code or name
	money bool
	// currency is the currency its sign or code names, such as USD for $, or empty
	currency string
	// start and end are where the figure is in the text, its sign and suffix included, and digits is where its digits start
	start, digits, end int
}

// signs are the currencies a sign names; $ is taken for the US dollar, the one a sign alone is most often written for.
var signs = map[string]string{"$": "USD", "£": "GBP", "€": "EUR", "¥": "JPY", "euro": "EUR", "euros": "EUR", "dollars": "USD", "pounds": "GBP"}

// numberSpans are where the numbers of a text are, each one number: "in 2026 300 orders" holds two, and "12 400" one.
func numberSpans(text string) [][2]int {
	var out [][2]int
	for _, m := range numberText.FindAllStringIndex(text, -1) {
		start := m[0]
		// Where a space is between digits, it separates thousands only when every part around it is one
		for start < m[1] {
			end := m[1]
			for !oneNumber(text[start:end]) {
				i := strings.LastIndexAny(text[start:end], " \u00a0\u2009\u202f,")
				if i <= 0 {
					break
				}
				end = start + i
			}
			for end > start+1 && (text[end-1] < '0' || text[end-1] > '9') {
				end--
			}
			out = append(out, [2]int{start, end})
			start = end
			for start < m[1] && (text[start] < '0' || text[start] > '9') && text[start] != '-' {
				start++
			}
		}
	}
	return out
}

// oneNumber reports whether digits with separators read as a single number.
func oneNumber(s string) bool {
	s = strings.TrimPrefix(s, "-")
	if !strings.ContainsAny(s, " \u00a0\u2009\u202f,'’") {
		return true
	}
	whole, frac, ok := strings.Cut(s, ".")
	if ok && strings.ContainsAny(frac, " \u00a0\u2009\u202f'’.") {
		return false
	}
	if digitGroups.MatchString(whole) {
		return !strings.Contains(frac, ",")
	}
	// 1.234,56 and 12,5
	whole, frac, ok = strings.Cut(s, ",")
	return ok && wholeCell.MatchString(frac) && (wholeCell.MatchString(whole) || digitGroups.MatchString(whole))
}

// numberValues are what digits are worth, read the English way and the other, with the decimals each has. A version or an address, such as 1.2.3, is worth nothing.
func numberValues(s string) (value float64, decimals int, other float64, ok bool) {
	parse := func(t string) (float64, int, bool) {
		v, err := strconv.ParseFloat(t, 64)
		_, frac, _ := strings.Cut(t, ".")
		return v, len(frac), err == nil
	}
	spaces := strings.NewReplacer(" ", "", "\u00a0", "", "\u2009", "", "\u202f", "", "'", "", "’", "")
	bare := spaces.Replace(s)
	english := strings.ReplaceAll(bare, ",", "")
	if whole, frac, cut := strings.Cut(bare, ","); cut && len(frac) != 3 && !strings.ContainsAny(frac, ",.") {
		// 12,5 and 1.234,56 are only read the other way
		english = strings.ReplaceAll(whole, ".", "") + "." + frac
	}
	value, decimals, ok = parse(english)
	other = value
	unsigned := strings.TrimPrefix(bare, "-")
	if dots := strings.Count(unsigned, "."); (dots == 1 || dots == 2) && !strings.Contains(unsigned, ",") && digitGroups.MatchString(unsigned) {
		o, _, fine := parse(strings.ReplaceAll(bare, ".", ""))
		if !ok && fine {
			return o, 0, o, true
		}
		other = o
	}
	return value, decimals, other, ok
}

// proseFigures are the numbers a text gives, in its order.
func proseFigures(text string) []proseFigure {
	var out []proseFigure
	for _, m := range numberSpans(text) {
		v, decimals, other, ok := numberValues(text[m[0]:m[1]])
		if !ok {
			continue
		}
		start := m[0]
		sign := ""
		if at := signBefore.FindStringIndex(text[:start]); at != nil {
			start = at[0]
			sign = strings.TrimFunc(text[start:m[0]], unicode.IsSpace)
		}
		after := suffixAfter.FindStringSubmatch(text[m[1]:])
		mult := 1.0
		if after[1] != "" {
			mult = multipliers[after[1]]
		}
		end := m[1] + len(after[0])
		currency := signs[sign]
		switch {
		case isCurrency(after[2]):
			currency = strings.ToUpper(after[2])
		case after[2] != "":
			// Three capitals that are no currency are a word of their own, such as SQL
			end -= len(after[2])
		case after[3] != "" && currency == "" && !startsWithDigit(text[end:]):
			currency = signs[after[3]]
		case after[3] != "":
			// The sign is the next figure's
			end -= len(after[3])
		case after[4] != "":
			currency = signs[after[4]]
		}
		money := currency != ""
		out = append(out, proseFigure{
			currency: currency,
			money:    money,
			text:     strings.TrimSpace(text[start:end]),
			value:    v * mult,
			other:    other * mult,
			slack:    0.5 * math.Pow(10, -float64(decimals)) * mult,
			checked:  after[1] != "" || money && decimals == 2,
			specific: after[1] != "" || money || decimals > 0,
			start:    start,
			digits:   m[0],
			end:      end,
		})
	}
	return out
}

func startsWithDigit(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }

// numbersIn are the numbers a text holds, as figures in it are read. Digits with spaces between them count both as one number and apart, since a text read may list several.
func numbersIn(text string) []float64 {
	var out []float64
	for _, f := range proseFigures(text) {
		out = append(out, f.value)
		if f.other != f.value {
			out = append(out, f.other)
		}
		if parts := strings.FieldsFunc(text[f.digits:f.end], unicode.IsSpace); len(parts) > 1 {
			for _, part := range parts {
				if v, err := strconv.ParseFloat(part, 64); err == nil {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

// grounded reports whether a figure is one of the numbers read.
func (f proseFigure) grounded(read []float64) bool {
	_, ok := f.source(read)
	return ok
}

// source is the number read that a figure stands for, at the precision it is written to.
func (f proseFigure) source(read []float64) (float64, bool) {
	for _, v := range read {
		// Beside the figure's own slack, a little for the decimal the double cannot hold
		if noise := 1e-9 * math.Max(1, math.Abs(v)); math.Abs(f.value-v) <= f.slack+noise || f.other != f.value && math.Abs(f.other-v) <= noise {
			return v, true
		}
	}
	return 0, false
}

// figuresAgain is what the model hears when its answer gave figures no result holds, with the number read nearest each, when one is within 2% of it: gpt-oss asked again about $338.30, the sum of its rows to the cent, gave it again over the total of 338.31 its notes gave.
func figuresAgain(figures []string, read []float64) string {
	var named []string
	for _, text := range figures {
		named = append(named, text)
		f := proseFigures(text)
		if len(f) == 0 {
			continue
		}
		best, found := 0.0, false
		for _, v := range read {
			if d := math.Abs(v - f[0].value); d <= 0.02*math.Abs(f[0].value) && d > f[0].slack && (!found || d < math.Abs(best-f[0].value)) {
				best, found = v, true
			}
		}
		if found {
			named[len(named)-1] += fmt.Sprintf(" (the nearest a result gives is %s)", strconv.FormatFloat(best, 'f', -1, 64))
		}
	}
	return fmt.Sprintf("Your answer gives %s, which no result you read shows, in the currency the card shows. Give each figure as a result or its notes give it, in plain digits to the cent, with no k or M after it, in the card's currency; for a total or a share of the rest, use the one the notes give rather than adding up. A figure that has to be worked out, such as an average or a rate, takes a query that returns it: run that with query_data. Write your answer again, in full, as short as before and in sentences.", strings.Join(named, " and "))
}
