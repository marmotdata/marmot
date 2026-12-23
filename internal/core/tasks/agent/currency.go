package agent

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Models write a dollar sign before any amount, and a reader has no way to tell that nobody said dollars. A result with a currency that neither the task, what started it, the catalog, a knowledge entry, a column nor the data names says so below. The amounts stay as they were written: what names a currency may be in words that are not known here.

type currency struct {
	code string
	// named finds the currency in what a run read, and sign and word are how a text puts it beside an amount.
	named      *regexp.Regexp
	sign, word string
}

func newCurrency(code, sign, word string) currency {
	named := `(?i:\b(?:` + word + `)\b)`
	if sign != "" {
		named += `|(?:` + sign + `)(?:\s?[\d.]|\W|$)`
	}
	return currency{code: code, named: regexp.MustCompile(named), sign: sign, word: word}
}

var currencies = []currency{
	newCurrency("USD", `(?:US|A|C)?\$`, `(?:us |american )?dollars?|bucks`),
	newCurrency("GBP", `£`, `pounds?(?: sterling)?|sterling|quid`),
	newCurrency("EUR", `€`, `euros?`),
	newCurrency("JPY", `¥`, `yen`),
	newCurrency("INR", `₹`, `(?:indian )?rupees?`),
	newCurrency("CHF", ``, `(?:swiss )?francs?`),
	newCurrency("CAD", ``, `canadian dollars?`),
	newCurrency("AUD", ``, `australian dollars?`),
	newCurrency("CNY", ``, `yuan|renminbi`),
	newCurrency("SEK", ``, `(?:swedish )?kron(?:or|a)`),
	newCurrency("NOK", ``, `(?:norwegian )?kroner?`),
	newCurrency("PLN", ``, `z(?:l|ł)oty(?:s|ch)?`),
}

// namesCode reports whether text has a currency's code as a word or as part of a name, such as amount_usd or amountUsd.
func namesCode(text, code string) bool {
	for _, form := range []string{code, strings.ToLower(code), code[:1] + strings.ToLower(code[1:])} {
		for at := 0; ; {
			i := strings.Index(text[at:], form)
			if i < 0 {
				break
			}
			i += at
			at = i + 1
			before, after := rune(' '), rune(' ')
			if i > 0 {
				before = rune(text[i-1])
			}
			if end := i + len(form); end < len(text) {
				after = rune(text[end])
			}
			camel := unicode.IsUpper(rune(form[0])) && unicode.IsLower(rune(form[1])) && unicode.IsLower(before)
			if !unicode.IsLetter(after) && (!unicode.IsLetter(before) || camel) {
				return true
			}
		}
	}
	return false
}

// readCurrency adds the currencies text names to those the run has read of.
func (r *run) readCurrency(text string) {
	// The words of a name such as amount_pounds count too
	text += "\n" + strings.ReplaceAll(text, "_", " ")
	for _, c := range currencies {
		if !r.currencies[c.code] && (c.named.MatchString(text) || namesCode(text, c.code)) {
			if r.currencies == nil {
				r.currencies = map[string]bool{}
			}
			r.currencies[c.code] = true
		}
	}
	r.weighs = r.weighs || weightWords.MatchString(text)
}

var (
	// weightWords say that a pound is a weight here.
	weightWords = regexp.MustCompile(`(?i)weigh|\bmass\b|\blbs?\b|\bkgs?\b|_kg\b|_lbs?\b|\bkilo`)
	// quotedPart and aliasPart are what a statement says in the model's own words.
	quotedPart = regexp.MustCompile(`'(?:[^']|'')*'`)
	aliasPart  = regexp.MustCompile("(?i)\\bas\\s+(?:[\"`\\[][^\"`\\]]*[\"`\\]]|\\w+)")
)

// readQueryCurrency adds what a query's result says of its currency: the source's own columns and the data. A name the statement gives a column, and a sign it writes itself, are the model's words.
func (r *run) readQueryCurrency(q *ranQuery) {
	own := aliasPart.ReplaceAllString(quotedPart.ReplaceAllString(q.statement, "''"), "")
	aliases := strings.ToLower(strings.Join(aliasPart.FindAllString(q.statement, -1), "\n"))
	for _, c := range q.columns {
		if !strings.Contains(aliases, strings.ToLower(c)) {
			own += "\n" + c
		}
	}
	r.readCurrency(own)
	literals := strings.Join(quotedPart.FindAllString(q.statement, -1), "\n")
	var b strings.Builder
	for _, row := range q.rows {
		for _, cell := range row {
			if s, ok := cell.(string); ok {
				b.WriteString(s + "\n")
			}
		}
	}
	data := b.String()
	for _, c := range currencies {
		if c.sign != "" && regexp.MustCompile(c.sign).MatchString(literals) || namesCode(literals, c.code) {
			data = c.named.ReplaceAllString(strings.ReplaceAll(data, c.code, ""), "")
		}
	}
	r.readCurrency(data)
}

// guessedCurrency ends a result whose currency nothing named.
const guessedCurrency = "Nothing this run read says which currency these amounts are in, so check the one shown."

// tellGuessed adds that to a result that gives an amount a currency nothing named.
func (r *run) tellGuessed(res *Result) {
	texts := []string{res.Template}
	for i := range res.Figures {
		texts = append(texts, res.Figures[i].Label)
	}
	for i := range res.Tables {
		texts = append(texts, res.Tables[i].Title)
	}
	for _, c := range currencies {
		if r.currencies[c.code] || c.code == "GBP" && r.weighs && !strings.Contains(res.Template, "£") {
			continue
		}
		if slices.ContainsFunc(texts, func(t string) bool { return c.takenFrom(t) != t }) {
			res.Template += "\n\n" + guessedCurrency
			return
		}
	}
}

// amount is a figure's placeholder or a number written out, with the stars of bold around it.
const amount = `\**(?:\{\{\s*[A-Za-z0-9_]+\s*\}\}|\d[\d.,]*\d|\d)\**`

// takenFrom is text without this currency beside its amounts, or in brackets as the unit of a title.
func (c currency) takenFrom(text string) string {
	before, after := `\b`+c.code, c.code+`\b|(?i:(?:`+c.word+`)\b)`
	if c.sign != "" {
		before, after = c.sign+`|`+before, c.sign+`|`+after
	}
	text = regexp.MustCompile(`(?:`+before+`)\s?(-?`+amount+`)`).ReplaceAllString(text, "$1")
	text = regexp.MustCompile(`(`+amount+`)[ \x{A0}\x{202F}-]?(?:`+after+`)`).ReplaceAllString(text, "$1")
	text = regexp.MustCompile(`(`+amount+` (?:more|less|fewer|extra|lower|higher)) (?i:`+c.word+`)\b`).ReplaceAllString(text, "$1")
	return regexp.MustCompile(` ?\((?:in )?(?:`+after+`)\)| in (?:`+c.code+`|(?i:`+c.word+`))\b`).ReplaceAllString(text, "")
}

// deliver writes a result's summary from its template.
func (res *Result) deliver() {
	res.Summary = fillTemplate(res,
		func(f *Figure) string { return escapeValue(f.Display) },
		func(t *Table) string { return "\n\n" + renderTable(t) + "\n\n" },
	)
}
