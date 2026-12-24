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

var (
	// stated is a unit where a description gives it as the unit of the whole: "in EUR", "(kg)", "Currency: EUR", at its start or before a stop.
	stated = regexp.MustCompile(`(?im)(?:^|\bin |\(|: ?|, ?)(` + `(?:u\.?s\.?|canadian|australian) dollars|us\$|pounds sterling|british pounds|swiss francs|[€£]|[a-z]{2,12})(?:$|[.,;)]| ?\(| (incl|excl|ex|net|gross|before|after|with|without|including|excluding)\b)`)
	// unsure is a description that names a unit without it being that of every value, or that of the value as it stands.
	unsure = regexp.MustCompile(`(?i)\be\.?g\b|such as|example|local currency|'s currency|currency (?:column|field|code)|\bsee\b|thousand|million|billion|\bper\b|\bor\b|\bif\b|unless|^\s*(?:number|count|share|percentage|ratio|rate|whether|how many)\b`)
	// scaledText is a description of a value that is not in plain units, or not in one unit, whatever its name ends in. Any digit counts, since "x100", "(000)" and "2 decimals" cannot be told from harmless ones.
	scaledText = regexp.MustCompile(`(?i)\d|\*|hundred|thousand|million|billion|\b(?:k|m|mm|mn|mln|mio|mil|bn|tn|p|ct|cent|cents|pence|penny|pennies|micros?|nanos?|minor|smallest|sub-?units?|fractional|scaled?|implied|implicit|decimals?|integer|multipl\w+|divided?|times|basis)\b|micro-?units?|local currency|'s (?:own )?currency|original currency|[€£$]\s?[km]\b|\b[km]\s?[€£$]`)
	// scaledCode is a currency code with a scale before it, such as kEUR.
	scaledCode = regexp.MustCompile(`\b[kKmMtT][A-Z]{3}\b`)
	// onlyIn is a description that says nothing but the unit.
	onlyIn = regexp.MustCompile(`(?i)^\s*in (\p{L}+)\W*$`)
	// lengthWords say that a number of seconds, days and the like is a length of time. Without one it may be a point in time, such as created_at_ms, which no list of names would cover.
	lengthWords = regexp.MustCompile(`(?i)(?:^|_|\b)(?:duration|took|taken|elapsed|latency|delay|delayed|late|wait|waiting|waited|lag|age|length|runtime|run_time|uptime|downtime|timeout|ttl|interval|processing|response_time|lead_time|cycle_time|handling_time|transit|overdue|retention|spent)(?:$|_|\b)`)
	// momentWords say that it is a point in time all the same.
	momentWords = regexp.MustCompile(`(?i)(?:^|_|\b)(?:at|on|ts|timestamp|epoch|unix|since|midnight|when|started|ended|until|deadline)(?:$|_|\b)`)
	// sizeWords say that gb, mb and the like are sizes, and not Great Britain.
	sizeWords = regexp.MustCompile(`(?i)(?:^|_|\b)(?:size|sizes|bytes|memory|ram|storage|disk|file|files|volume|traffic|transferred|scanned|used|free|capacity|payload)(?:$|_|\b)`)
	// scaled is a name whose value is not in the plain unit it ends in, or not an amount of it.
	scaled = regexp.MustCompile(`(?i)(?:^|_)(?:k|m|mm|mn|mln|mio|mil|bn|tn|t|keur|teur|thousands?|millions?|billions?|micros?|nanos?|minor|units|scaled|x|p|ct|rate|fx|per|to|ratio|pct|percent|share|count|num|id)(?:_|$)`)
	camel  = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// statedUnit is the unit a column's name and description state, or empty when neither does or they do not agree. mixed is set where each row has a currency of its own.
func statedUnit(c StatedColumn, mixed bool) string {
	unit := readUnit(c, mixed)
	name := snakeName(c.Name)
	about := name + " " + c.Description
	switch {
	case slices.Contains([]string{"ms", "s", "min", "h", "d"}, unit) && (!lengthWords.MatchString(about) || momentWords.MatchString(about)),
		slices.Contains([]string{"B", "KB", "MB", "GB", "TB"}, unit) && !sizeWords.MatchString(about):
		return ""
	}
	return unit
}

func snakeName(name string) string { return strings.ToLower(camel.ReplaceAllString(name, "${1}_${2}")) }

func readUnit(c StatedColumn, mixed bool) string {
	byName := ""
	words := strings.FieldsFunc(snakeName(c.Name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if scaled.MatchString(strings.Join(words, "_")) {
		return ""
	}
	if len(words) > 1 {
		last := words[len(words)-1]
		if byName = currencyCode(last); byName == "" {
			byName = measures[last]
		}
		for _, minor := range []string{"cents", "pence"} {
			if slices.Contains(words, minor) {
				byName = minor
			}
		}
	}
	if byName == "cents" || byName == "pence" {
		// Said to be in the plain currency as well, one of the two is wrong
		if c.Description == "" || strings.Contains(strings.ToLower(c.Description), byName) {
			return byName
		}
		return ""
	}
	if m := onlyIn.FindStringSubmatch(c.Description); m != nil && moneyWord(m[1]) == "" && measures[strings.ToLower(m[1])] == "" {
		// A unit not known here, such as "in øre"
		return ""
	}
	if scaledText.MatchString(c.Description) || scaledCode.MatchString(c.Description) {
		return ""
	}
	var described []string
	if !unsure.MatchString(c.Description) {
		for _, m := range stated.FindAllStringSubmatch(c.Description, -1) {
			word := strings.ToLower(m[1])
			unit := moneyWord(m[1])
			// "in seconds after the scan" says when, where "in EUR before tax" says of what
			if unit == "" && m[2] == "" {
				unit = measures[word]
			}
			if unit != "" && !slices.Contains(described, unit) {
				described = append(described, unit)
			}
		}
	}
	money := described
	for _, word := range moneyWords.FindAllString(c.Description, -1) {
		if unit := moneyWord(word); unit != "" && !slices.Contains(money, unit) {
			money = append(money, unit)
		}
	}
	switch {
	case len(described) > 1, len(described) == 1 && moneyWord(described[0]) != "" && len(money) > 1:
		// Another currency beside it, such as the one it was converted from
		return ""
	case len(described) == 0:
		return byName
	case mixed && byName == "":
		return ""
	case byName != "" && byName != described[0]:
		return ""
	}
	return described[0]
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
