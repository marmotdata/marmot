package assistant

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// A currency is shown only when something names it: the person, the catalogue, a column's name or the data. gpt-oss gave USD with a query on a database in pounds, and wrote £ in every answer about one that named no currency, so a card showed $997.61 for what were pounds. A figure whose currency nothing names is shown as a plain number.

// currencyNames are how text names a currency other than by its code.
var currencyNames = map[string]*regexp.Regexp{
	"USD": regexp.MustCompile(`(?i)\$\s?\d|\bdollars?\b`),
	"GBP": regexp.MustCompile(`(?i)£|\bpounds?\b|\bsterling\b|\bpence\b`),
	"EUR": regexp.MustCompile(`(?i)€|\beuros?\b`),
	"JPY": regexp.MustCompile(`(?i)¥|\byen\b`),
	"INR": regexp.MustCompile(`(?i)₹|\brupees?\b`),
	"CHF": regexp.MustCompile(`(?i)\bswiss francs?\b`),
}

// namesCurrency reports whether text names a currency, by its code as a word or part of a name such as amount_usd or amountUsd, or by its sign or name.
func namesCurrency(text, code string) bool {
	if re := currencyNames[code]; re != nil && re.MatchString(text) {
		return true
	}
	lower, find := strings.ToLower(text), strings.ToLower(code)
	letter := func(i int) bool { return i >= 0 && i < len(text) && unicode.IsLetter(rune(text[i])) }
	for at := 0; ; {
		i := strings.Index(lower[at:], find)
		if i < 0 || len(lower) != len(text) {
			return false
		}
		i += at
		word := text[i : i+len(find)]
		if !letter(i+len(find)) && (!letter(i-1) || unicode.IsUpper(rune(word[0])) && unicode.IsLower(rune(text[i-1]))) {
			return true
		}
		at = i + 1
	}
}

// aliased reports whether a statement gives a column of its result this name, which is the model's own word. Without the statement it cannot tell, and takes it that one does.
func aliased(statement, column string) bool {
	if statement == "" {
		return true
	}
	re, err := regexp.Compile("(?i)\\bas\\s+[\"`\\[]?" + regexp.QuoteMeta(column) + "\\b")
	return err != nil || re.MatchString(statement)
}

// currencySources is what a query's result says of its currency: the data, what the catalogue says of the tables and the columns' names, less those the model gave and the link that quotes its statement.
func currencySources(statement, result string) string {
	var b strings.Builder
	columns, _, _ := resultTable(result)
	for _, c := range columns {
		if !aliased(statement, c) {
			b.WriteString(c + "\n")
		}
	}
	table := 0
	for line := range strings.Lines(result) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "|"):
			if table++; table == 1 {
				continue
			}
		case strings.HasPrefix(line, "[Open in Query]"), singleFigure.MatchString(line):
			continue
		}
		b.WriteString(line + "\n")
	}
	// A column a statement names outside an AS is the source's own
	for _, m := range moneyIdentifier.FindAllString(statement, -1) {
		if !aliased(statement, m) {
			b.WriteString(m + "\n")
		}
	}
	return b.String()
}

// givesCurrency reports whether anything read, or this text, names a currency.
func (e *evidence) givesCurrency(code, text string) bool {
	code = strings.ToUpper(code)
	return namesCurrency(text, code) || e != nil && namesCurrency(e.sources.String(), code)
}

// noCurrency is what the model hears beside figures of money whose currency nothing names.
const noCurrency = "\n\nNothing you read says which currency these figures are in, so the card shows plain numbers. Give them with no currency sign or code."

// currencySign is a sign, code or name beside a figure.
var currencySign = regexp.MustCompile(`[$£€¥]|\b[A-Z]{3}\b|\b(?:euros?|dollars|pounds)\b`)

// plainMoney is an answer about a query's result without the currency of figures whose currency nothing names.
func (r *review) plainMoney(answer string) string {
	if !r.queried || r.docsRead || len(r.cards()) == 0 {
		return answer
	}
	known := r.currencies()
	for _, f := range slices.Backward(proseFigures(answer)) {
		if f.currency == "" || slices.Contains(known, f.currency) || r.read.givesCurrency(f.currency, "") {
			continue
		}
		written := answer[f.start:f.end]
		bare := strings.TrimFunc(currencySign.ReplaceAllString(written, ""), unicode.IsSpace)
		answer = answer[:f.start] + bare + answer[f.end:]
	}
	return answer
}
