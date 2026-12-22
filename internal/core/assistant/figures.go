package assistant

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// An answer about the data gives its figures in words beside the card, and gpt-oss gave some that no result held: "$8.59 K" for a card of $8.59, "ranged from $33.2 K to $52 K" for days of $33 to $52, and "$236.00" for the services a chart folded, which came to $290.59. The figures the model reads are plain and to the cent, as the card shows them; a figure an answer writes to the cent, or with a k or M after it, is checked against every number the conversation has read, and an answer with one that none of them is, at the precision it is written to, is asked for once more. A figure the answer works out from two of its own, such as a rise from the first day to the last, stands. So does a currency only the cards show: gpt-oss gave a spend in dollars as £338.31, in the British English the prompt asks for.

// proseNumber is a figure as an answer writes it: a currency sign, digits with or without thousands separators and a fraction, and after it a multiplier or a currency's code.
var proseNumber = regexp.MustCompile(`([$£€¥]` + gap + `)?(-?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?)(?:` + gap + `(k|K|M|bn)\b)?(?:` + gap + `([A-Z]{3})\b)?`)

// gap is the space an answer may put between a figure and its sign, multiplier or code: none, a space, or a no-break or thin one, as gpt-oss writes "$26.71\u202fM"
const gap = `[\s\x{00A0}\x{2009}\x{202F}]?`

// multipliers are what a figure's suffix multiplies it by.
var multipliers = map[string]float64{"k": 1e3, "K": 1e3, "M": 1e6, "bn": 1e9}

// proseFigure is a number an answer gives, as it reads: its value, and the most it may be from what it stands for, given the digits it is written to.
type proseFigure struct {
	text  string
	value float64
	slack float64
	// checked is a figure precise enough to hold the answer to: money to the cent, or one with a multiplier
	checked bool
	// specific is a figure that names a value rather than a count or a year: money, a fraction or a multiplier
	specific bool
	// currency is the currency its sign or code names, such as USD for $, or empty
	currency string
}

// signs are the currencies a sign names; $ is taken for the US dollar, the one a sign alone is most often written for.
var signs = map[string]string{"$": "USD", "£": "GBP", "€": "EUR", "¥": "JPY"}

// proseFigures are the numbers a text gives, in its order.
func proseFigures(text string) []proseFigure {
	var out []proseFigure
	for _, m := range proseNumber.FindAllStringSubmatch(text, -1) {
		digits := strings.ReplaceAll(m[2], ",", "")
		v, err := strconv.ParseFloat(digits, 64)
		if err != nil {
			continue
		}
		decimals := 0
		if _, frac, ok := strings.Cut(digits, "."); ok {
			decimals = len(frac)
		}
		mult := 1.0
		if m[3] != "" {
			mult = multipliers[m[3]]
		}
		money := m[1] != "" || isCurrency(m[4])
		currency := signs[strings.TrimSpace(m[1])]
		if isCurrency(m[4]) {
			currency = strings.ToUpper(m[4])
		}
		out = append(out, proseFigure{
			currency: currency,
			text:     strings.TrimSpace(m[0]),
			value:    v * mult,
			slack:    0.5 * math.Pow(10, -float64(decimals)) * mult,
			checked:  m[3] != "" || money && decimals == 2,
			specific: m[3] != "" || money || decimals > 0,
		})
	}
	return out
}

// numbersIn are the numbers a text holds, as figures in it are read.
func numbersIn(text string) []float64 {
	var out []float64
	for _, f := range proseFigures(text) {
		out = append(out, f.value)
	}
	return out
}

// grounded reports whether a figure is one of the numbers read, at the precision it is written to.
func (f proseFigure) grounded(read []float64) bool {
	for _, v := range read {
		// Beside the figure's own slack, a little for the decimal the double cannot hold
		if math.Abs(f.value-v) <= f.slack+1e-9*math.Max(1, math.Abs(v)) {
			return true
		}
	}
	return false
}

// ungroundedFigures are the figures an answer gives precisely that none of the numbers read is, nor the sum or difference of two others it gives that are, or whose currency is not one of currencies, the cards' own, in its order. currencies is empty when the cards name none.
func ungroundedFigures(answer string, read []float64, currencies []string) []string {
	figures := proseFigures(answer)
	var own []float64
	for _, f := range figures {
		if f.grounded(read) {
			own = append(own, f.value)
		}
	}
	var derived []float64
	for i, a := range own {
		for _, b := range own[i+1:] {
			derived = append(derived, a+b, a-b, b-a)
		}
	}
	var out []string
	for _, f := range figures {
		wrongCurrency := f.currency != "" && len(currencies) > 0 && !slices.Contains(currencies, f.currency)
		if wrongCurrency || f.checked && !f.grounded(read) && !f.grounded(derived) {
			out = append(out, f.text)
		}
	}
	return out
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
	return fmt.Sprintf("Your answer gives %s, which no result you read shows, in the currency the card shows. Give each figure as a result or its notes give it, in plain digits to the cent, with no k or M after it, in the card's currency; for a total or a share of the rest, use the one the notes give rather than adding up. Write your answer again, in full, as short as before and in sentences.", strings.Join(named, " and "))
}
