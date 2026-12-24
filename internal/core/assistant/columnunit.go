package assistant

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// A page shows the unit of a figure when the catalogue states it: 13,611.61 is asked "of what?" by whoever sees it first. A unit is read only from the name and description of the one column a figure comes from, and whatever leaves a doubt gives none, since a wrong currency is worse than no currency.

// StatedColumn is a table's column with what the catalogue says of it.
type StatedColumn struct {
	Name        string
	Description string
}

// ColumnUnits is the unit of each of a result's columns, as the tables its statement reads state it, or an empty text for one whose unit nothing states. A sum, an average or an extreme has its column's unit; a count or anything worked out from more than one column has none.
func ColumnUnits(statement string, columns []string, tables [][]StatedColumn) []string {
	units := make([]string, len(columns))
	tokens, ok := sqlTokens(statement)
	if !ok || slices.ContainsFunc(tokens, func(t sqlToken) bool { return t.is("union", "intersect", "except", "pivot", "unpivot") }) {
		return units
	}
	selects, ok := readSQL(statement)
	if !ok {
		return units
	}
	u := unitReader{selects: selects, tables: tables}
	top := selects[0]
	items := splitAt(top.items, ",")
	for i, name := range columns {
		switch {
		case top.star && len(items) == 1:
			units[i] = u.of(name, map[int]bool{0: true})
		case !top.star && len(items) == len(columns):
			units[i] = u.item(items[i], map[int]bool{0: true})
		}
	}
	return units
}

type unitReader struct {
	selects []*sqlSelect
	tables  [][]StatedColumn
}

// keepsUnit are the functions whose result is in the unit of what they are given.
var keepsUnit = []string{"sum", "avg", "min", "max", "round", "abs", "any_value", "floor", "ceil", "median", "cast", "coalesce", "ifnull"}

// item is the unit of one item of a select's list. seen are the selects already gone through.
func (u unitReader) item(tokens []sqlToken, seen map[int]bool) string {
	if n := len(tokens); n >= 3 && tokens[n-2].is("as") {
		tokens = tokens[:n-2]
	} else if n >= 2 && tokens[n-1].named() && (tokens[n-2].named() || tokens[n-2].is(")")) {
		tokens = tokens[:n-1]
	}
	if parts := splitAt(tokens, "::"); len(parts) > 1 {
		for _, cast := range parts[1:] {
			if slices.ContainsFunc(cast, func(t sqlToken) bool { return t.kind == tokSymbol && !t.is("(", ")", ",") }) {
				return ""
			}
		}
		tokens = parts[0]
	}
	if len(tokens) > 3 && tokens[0].is(keepsUnit...) && tokens[1].is("(") && closing(tokens, 1) == len(tokens)-1 {
		args := splitAt(tokens[2:len(tokens)-1], ",")
		// What stands in for no value, such as 0, or how many digits are kept
		if len(args) > 2 || len(args) == 2 && (len(args[1]) != 1 || args[1][0].kind != tokNumber) {
			return ""
		}
		return u.item(args[0], seen)
	}
	c, rest, ok := readColumn(tokens)
	if !ok || len(rest) > 0 {
		return ""
	}
	return u.of(c.name, seen)
}

// of is the unit of a column by its name: what every select inside the statement that gives something this name, and every table that has it, agree on.
func (u unitReader) of(name string, seen map[int]bool) string {
	var found []string
	for i, s := range u.selects {
		if seen[i] {
			continue
		}
		items := splitAt(s.items, ",")
		for j, it := range s.columns {
			if !strings.EqualFold(it.alias, name) {
				continue
			}
			if len(items) != len(s.columns) {
				return ""
			}
			within := map[int]bool{i: true}
			for k := range seen {
				within[k] = true
			}
			found = append(found, u.item(items[j], within))
		}
	}
	for _, t := range u.tables {
		mixed := slices.ContainsFunc(t, func(c StatedColumn) bool { return ownCurrency.MatchString(c.Name) })
		for _, c := range t {
			if strings.EqualFold(c.Name, name) {
				found = append(found, statedUnit(c, mixed))
			}
		}
	}
	if len(found) == 0 || slices.ContainsFunc(found, func(f string) bool { return f != found[0] }) {
		return ""
	}
	return found[0]
}

// ownCurrency is a column that gives each row its own currency, so that no description speaks for all of them.
var ownCurrency = regexp.MustCompile(`(?i)(?:^|_)(?:currency|currency_code|ccy)$`)

// alsoWords are currency codes that are words or parts of names too, such as amount_all.
var alsoWords = []string{"ALL", "TOP", "TRY", "CUP", "MOP", "GEL", "PEN", "BOB", "COP", "MAD", "SOS", "BAM", "ANG", "LAK", "BAN"}

// measures are the units a column's name or description gives in words, as a card writes them. Percent is not one: 0.12 and 12 are both called a percentage.
var measures = map[string]string{
	"ms": "ms", "msec": "ms", "millis": "ms", "milliseconds": "ms", "secs": "s", "seconds": "s", "mins": "min", "minutes": "min", "hours": "h", "hrs": "h", "days": "d",
	"kg": "kg", "kgs": "kg", "kilograms": "kg", "kilos": "kg", "grams": "g", "tonnes": "tonnes", "km": "km", "kilometres": "km", "kilometers": "km", "metres": "m", "meters": "m", "miles": "miles",
	"litres": "l", "liters": "l", "bytes": "B", "kb": "KB", "mb": "MB", "gb": "GB", "tb": "TB", "kwh": "kWh", "mwh": "MWh", "cents": "cents", "pence": "pence",
}

// namedMoney are currencies by their names. Dollars and pounds alone say no more than that, so no more is shown.
var namedMoney = map[string]string{
	"us dollars": "USD", "u.s. dollars": "USD", "us$": "USD", "canadian dollars": "CAD", "australian dollars": "AUD", "euro": "EUR", "euros": "EUR", "€": "EUR",
	"pounds sterling": "GBP", "british pounds": "GBP", "sterling": "GBP", "£": "GBP", "yen": "JPY", "swiss francs": "CHF", "dollars": "dollars", "pounds": "pounds",
}

// moneyWord is the currency a word of a description names, as a code in capitals or by its name.
func moneyWord(word string) string {
	if unit := namedMoney[strings.ToLower(word)]; unit != "" {
		return unit
	}
	if word == strings.ToUpper(word) {
		return currencyCode(word)
	}
	return ""
}

// moneyWords are the words of a description that can name a currency.
var moneyWords = regexp.MustCompile(`(?i:(?:u\.?s\.?|canadian|australian) dollars|us\$|pounds sterling|british pounds|swiss francs)|[€£]|[A-Za-z]+`)

func currencyCode(word string) string {
	if code := strings.ToUpper(word); isCurrency(code) && !slices.Contains(alsoWords, code) {
		return code
	}
	return ""
}

// unitWords is a unit as a description writes it.
const unitWords = `(?:u\.?s\.?|canadian|australian) dollars|us\$|pounds sterling|british pounds|swiss francs|[€£]|[a-z]{2,12}`

var (
	// stated is a description that gives the unit of the whole at its end: "Order total in EUR", "Order total (EUR)", "In EUR, including VAT."
	stated = regexp.MustCompile(`(?i)^(?:(.*?)(?:\bin |: ?|\())?(` + unitWords + `)\)?(?:,? (?:incl|excl|net|gross|before|after|with|without|including|excluding)\b[\p{L} ]*)?\.?$`)
	// otherUnit is a description of a value that is not in plain units, not in one unit or not an amount, whatever its name ends in. Any digit counts, since "x100", "(000)" and "2 decimals" cannot be told from harmless ones.
	otherUnit = regexp.MustCompile(`(?i)[\d*%/]|\be\.?g\b|such as|example|currency|\bsee\b|hundred|thousand|million|billion|\b(?:lakhs?|crores?|paise|tsd|k|m|mm|mn|mln|mio|mil|bn|tn|p|ct|micros?|nanos?|minor|smallest|sub-?units?|fractional|scaled?|implied|implicit|decimals?|integer|multipl\w+|divided?|times|basis|per|or|if|unless|originally|converted|numbers?|counts?|share|percent|percentages?|ratio|rate|whether|how many)\b|micro-?units?`)
	// inCents is a description of an amount in cents or pence, which are no other unit's scale once the column is said to be in them.
	inCents = regexp.MustCompile(`(?i)^(?:[\p{L} ]+ )?in (cents|pence)\.?$`)
	// goesOn is where a description may go on to a unit this does not know, such as "in T€" or ", lakh".
	goesOn = regexp.MustCompile(`(?i)\b(?:in|en|em|as)\b|[,;:(\[]`)
	// scaled is a name whose value is not in the plain unit it ends in, or not an amount of it.
	scaled = regexp.MustCompile(`(?i)\d|(?:^|_)(?:k|m|mm|mn|mln|mio|mil|bn|tn|t|keur|teur|thousands?|millions?|billions?|micros?|nanos?|minor|units|scaled|x|p|ct|rate|fx|per|to|ratio|pct|percent|share|count|num|qty|quantity|id|is|has)(?:_|$)`)
	camel  = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	// moment is a name for a point in time, of which seconds, days and the like are no length.
	moment = regexp.MustCompile(`(?:^|_)(?:at|on|ts|timestamp|epoch|unix|since|midnight|when|start|started|end|ended|begin|until|deadline|date)(?:$|_)`)
)

// measured are the words of a name that say what it holds is an amount of a unit. Without one, tests_nok is the tests that failed, created_ms a point in time, sales_gb those of Great Britain and smart_meters a count.
var measured = []struct {
	units []string
	words *regexp.Regexp
}{
	{[]string{"ms", "s", "min", "h", "d"}, nameWith("duration|took|time_taken|elapsed|latency|delay|late|wait|waiting|waited|lag|age|length|runtime|run_time|uptime|downtime|timeout|ttl|interval|processing|response|lead_time|cycle_time|handling_time|transit|overdue|retention|spent")},
	{[]string{"B", "KB", "MB", "GB", "TB"}, nameWith("size|memory|ram|storage|disk|files?|volume|traffic|transferred|scanned|used|free|capacity|payload|download|downloaded|upload|uploaded")},
	{[]string{"kg", "g", "tonnes"}, nameWith("weight|mass|load|payload|gross|net|total")},
	{[]string{"km", "m", "miles"}, nameWith("distance|length|height|width|depth|route|travelled|driven|mileage|range")},
	{[]string{"l"}, nameWith("volume|capacity|fuel|water|consumption|used")},
	{[]string{"kWh", "MWh"}, nameWith("energy|consumption|consumed|usage|used|generated|produced|output|load")},
}

// amounts are the words of a name that say it holds money.
var amounts = nameWith("amount|amt|total|subtotal|sum|revenue|turnover|sales|gmv|mrr|arr|income|earnings|profit|margin|loss|cost|costs|price|fee|fees|charge|charges|fare|spend|spent|expense|expenses|budget|value|worth|balance|credit|debit|payment|payments|paid|payout|refund|refunds|refunded|deposit|salary|wage|wages|bonus|commission|tip|tips|tax|vat|duty|discount|discounts|gross|net|due|owed|debt|invoiced|billed|premium|rent")

func nameWith(words string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|_)(?:` + words + `)(?:$|_)`)
}

// statedUnit is the unit a column's name and description state, or empty when neither does, they do not agree or anything in them could mean another. mixed is set where each row has a currency of its own.
func statedUnit(c StatedColumn, mixed bool) string {
	words := strings.FieldsFunc(strings.ToLower(camel.ReplaceAllString(c.Name, "${1}_${2}")), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	name := strings.Join(words, "_")
	if scaled.MatchString(name) {
		return ""
	}
	byName, codes := "", 0
	for i, w := range words {
		if code := currencyCode(w); code != "" {
			codes++
		}
		if minor := w == "cents" || w == "pence"; len(words) > 1 && (minor || i == len(words)-1 && byName == "") {
			if byName = currencyCode(w); byName == "" {
				byName = measures[w]
			}
		}
	}
	described, ok := describedUnit(c.Description)
	if !ok || codes > 1 || mixed && byName == "" {
		return ""
	}
	unit := byName
	switch {
	case unit == "":
		unit = described
	case described == "dollars" && slices.Contains([]string{"USD", "CAD", "AUD"}, unit), described == "pounds" && unit == "GBP":
		// Said in fewer words than the name says it
	case described != "" && described != unit:
		return ""
	}
	for _, m := range measured {
		if slices.Contains(m.units, unit) {
			if !m.words.MatchString(name) || m.units[0] == "ms" && moment.MatchString(name) {
				return ""
			}
			return unit
		}
	}
	if !amounts.MatchString(name) {
		return ""
	}
	return unit
}

// describedUnit is the unit a description gives, if any. ok is false when it leaves a doubt about what the value is in.
func describedUnit(d string) (unit string, ok bool) {
	d = strings.Join(strings.Fields(d), " ")
	if m := inCents.FindStringSubmatch(d); m != nil {
		return strings.ToLower(m[1]), true
	}
	if otherUnit.MatchString(d) {
		return "", false
	}
	before := d
	if m := stated.FindStringSubmatch(d); m != nil {
		if unit = moneyWord(m[2]); unit == "" {
			unit = measures[strings.ToLower(m[2])]
		}
		if unit != "" {
			before = m[1]
		}
	}
	// Another currency beside it, such as the one it was converted from
	named := slices.ContainsFunc(moneyWords.FindAllString(before, -1), func(w string) bool { return moneyWord(w) != "" })
	if named || unit == "" && goesOn.MatchString(before) || unit == "cents" || unit == "pence" {
		return "", false
	}
	return unit, true
}

// WithUnits is a page's card with the units its columns state, for the figure or chart it shows where the answer gave none, and that of every other column beside it.
func WithUnits(card *QueryCard, units []string) (*QueryCard, []string) {
	if len(units) != len(card.Columns) || !slices.ContainsFunc(units, func(u string) bool { return u != "" }) {
		return card, nil
	}
	i := slices.Index(card.Columns, card.display().value)
	if i < 0 || card.Unit != "" || card.Format != "" && card.Format != "currency" && card.Format != "number" && card.Format != "duration" {
		return card, units
	}
	out := *card
	out.Unit = units[i]
	return &out, units
}

// Headline is the one figure a card leads with, as its source gave it and as the card shows it: a single value, or the total over a ranking or the parts of a whole. ok is false for any other card, and for a total of rows that are not all there.
func (c *QueryCard) Headline() (raw, shown string, ok bool) {
	if c.Truncated {
		return "", "", false
	}
	d := c.display()
	if len(c.Rows) == 1 && len(c.Columns) == 1 {
		raw = strings.TrimSpace(c.Rows[0][0])
		v, _ := cellNumber(raw)
		return raw, figureAs(raw, v, d.money(c.Columns[0], raw)), raw != ""
	}
	if c.Chart == nil || c.Chart.Kind != ChartBar && c.Chart.Kind != ChartStacked {
		return "", "", false
	}
	total, ok := chartTotal(c.Chart, c.Format)
	if !ok {
		return "", "", false
	}
	raw = strconv.FormatFloat(total, 'f', -1, 64)
	return raw, figureAs(raw, total, d.money(c.Chart.Y, raw)), true
}
