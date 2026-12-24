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
	if !ok || renames(tokens) {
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

// renames reports whether a statement gives columns new names in brackets behind a table's, as in WITH d(total_eur) AS and ) AS t(total_eur), of which what a table says of such a name does not hold.
func renames(tokens []sqlToken) bool {
	for i, t := range tokens {
		if !t.is("(") || i == 0 {
			continue
		}
		if end := closing(tokens, i); end+2 < len(tokens) && end > 0 && tokens[end+1].is("as") && tokens[end+2].is("(") {
			return true
		}
		if tokens[i-1].named() && i > 1 && (tokens[i-2].is(")") || i > 2 && tokens[i-2].is("as") && tokens[i-3].is(")")) && !tokens[i-1].is("over", "filter", "within", "and", "or", "on", "in", "not", "using", "where", "having", "join", "select", "then", "else", "when") {
			return true
		}
	}
	return false
}

// noAmount are the types a value has no unit in.
var noAmount = []string{"bool", "boolean", "interval", "date", "time", "timestamp", "timestamptz", "datetime", "bit", "json", "jsonb"}

type unitReader struct {
	selects []*sqlSelect
	tables  [][]StatedColumn
}

// keepsUnit are the functions whose result is in the unit of what they are given.
var keepsUnit = []string{"sum", "avg", "min", "max", "round", "abs", "any_value", "floor", "ceil", "median", "cast", "coalesce", "ifnull"}

// item is the unit of one item of a select's list. seen are the selects already gone through.
func (u unitReader) item(tokens []sqlToken, seen map[int]bool) string {
	if n := len(tokens); n >= 3 && tokens[n-2].is("as") {
		if tokens[n-1].is(noAmount...) {
			return ""
		}
		tokens = tokens[:n-2]
	} else if n >= 2 && tokens[n-1].named() && (tokens[n-2].named() || tokens[n-2].is(")")) {
		tokens = tokens[:n-1]
	}
	if parts := splitAt(tokens, "::"); len(parts) > 1 {
		for _, cast := range parts[1:] {
			if slices.ContainsFunc(cast, func(t sqlToken) bool { return t.kind == tokSymbol && !t.is("(", ")", ",") || t.is(noAmount...) }) {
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
	// inCents is a description of an amount in cents or pence, the one place where they are the unit and no scale of another.
	inCents = regexp.MustCompile(`(?i)^(?:[\p{L} ]+ )?in (cents|pence)\.?$`)
	// scaled is a name whose value is not in the plain unit it ends in, or not an amount of it.
	scaled = regexp.MustCompile(`(?i)\d|(?:^|_)(?:k|m|mm|mn|mln|mio|mil|bn|tn|t|keur|teur|thousands?|millions?|billions?|micros?|nanos?|minor|units|scaled|x|p|ct|rate|fx|per|to|ratio|pct|percent|share|count|num|qty|quantity|id|is|has)(?:_|$)`)
	camel  = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	// moment is a name for a point in time, of which seconds, days and the like are no length.
	moment = regexp.MustCompile(`(?:^|_)(?:at|on|ts|timestamp|epoch|unix|since|midnight|when|start|started|end|ended|begin|until|deadline|date)(?:$|_)`)
)

// measured are the words that, at the end of a name or before the unit there, say that it holds an amount of the unit. Without one, tests_nok is the tests that failed, created_ms a point in time, sales_gb those of Great Britain and smart_meters a count.
var measured = []struct {
	units []string
	is    string
}{
	{[]string{"ms", "s", "min", "h", "d"}, "duration|took|time_taken|elapsed|latency|delay|late|wait|waiting|waited|lag|age|length|runtime|run_time|uptime|downtime|timeout|ttl|interval|processing|response|lead_time|cycle_time|handling_time|response_time|processing_time|execution_time|query_time|load_time|wait_time|waiting_time|delivery_time|transit_time|travel_time|queue_time|total_time|transit|overdue|retention|spent"},
	{[]string{"B", "KB", "MB", "GB", "TB"}, "size|memory|ram|storage|disk|files?|traffic|transferred|scanned|used|free|capacity|payload|download|downloaded|upload|uploaded"},
	{[]string{"kg", "g", "tonnes"}, "weight|mass|load|payload|gross|net|total"},
	{[]string{"km", "m", "miles"}, "distance|length|height|width|depth|route|travelled|driven|mileage|range"},
	{[]string{"l"}, "volume|capacity|fuel|water|consumption|used"},
	{[]string{"kWh", "MWh"}, "energy|consumption|consumed|usage|used|generated|produced|output|load"},
}

// amountWords are those that say it holds money.
// notMoney are the words of a description of a day or a time that a payment has to do with.
var notMoney = regexp.MustCompile(`(?i)\b(?:date|time|period)\b`)

const amountWords = "amount|amt|total|subtotal|sum|revenue|turnover|sales|gmv|mrr|arr|income|earnings|profit|margin|loss|cost|costs|price|fee|fees|charge|charges|fare|spend|spent|expense|expenses|budget|value|worth|balance|credit|debit|payment|payments|paid|payout|refund|refunds|refunded|deposit|salary|wage|wages|bonus|commission|tip|tips|tax|vat|duty|discount|discounts|gross|net|due|owed|debt|invoiced|billed|premium|rent"

// endsIn reports whether a name, without its unit, ends in one of words, since total_orders and tax_code are no amounts.
func endsIn(name, words string) bool {
	return regexp.MustCompile(`(?:^|_)(?:` + words + `)$`).MatchString(name)
}

// plainWords are the words a description may hold beside the unit and those that say what is measured. Any other word leaves a doubt: a list of what changes a unit ("USDm", "öre", "units sold") is never whole, while a figure without its unit says nothing wrong. None is a plural of something that is counted.
var plainWords = func() map[string]bool {
	known := map[string]bool{}
	for w := range strings.FieldsSeq(`a an the this that what of in to for from by on at and is was as its it with without we you our your they their each every all
		order item line customer client shipment shipping delivery parcel package product article invoice bill unit account company store shop supplier vendor partner carrier subscription plan contract project employee department team country region depot warehouse vehicle driver trip journey stage step query request job run session call transaction purchase booking ticket claim loan policy campaign service
		month monthly year yearly annual annually quarter quarterly day daily week weekly period date time average avg mean median minimum maximum min max lowest highest final current initial actual estimated planned expected agreed approved outstanding remaining recurring
		incl including excl excluding inclusive exclusive before after charged received needed promised made earned lost overall closing opening starting ending previous first last next platform how long much took whole combined standard list retail wholesale operating fixed variable`) {
		known[w] = true
	}
	all := amountWords
	for _, m := range measured {
		all += "|" + m.is
	}
	for w := range strings.SplitSeq(strings.ReplaceAll(all, "_", "|"), "|") {
		known[w] = true
	}
	return known
}()

var (
	letters = regexp.MustCompile(`\p{L}+`)
	// otherSign is a character a plain description has no use for, such as a digit or a percent sign.
	otherSign = regexp.MustCompile(`[^\p{L}\s.,;:()'’"-]`)
)

// plain reports whether nothing in a description, without its unit and the one in the name, could change what the value is in.
func plain(d, byName string) bool {
	return !otherSign.MatchString(d) && !slices.ContainsFunc(letters.FindAllString(d, -1), func(w string) bool {
		return !plainWords[strings.ToLower(w)] && (byName == "" || moneyWord(w) != byName && measures[strings.ToLower(w)] != byName)
	})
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
	described, ok := describedUnit(c.Description, byName)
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
	of := name
	for n := len(words) - 1; n > 0 && (measures[words[n]] != "" || currencyCode(words[n]) != ""); n-- {
		of = strings.Join(words[:n], "_")
	}
	for _, m := range measured {
		if slices.Contains(m.units, unit) {
			if !endsIn(of, m.is) || m.units[0] == "ms" && moment.MatchString(name) {
				return ""
			}
			return unit
		}
	}
	if !endsIn(of, amountWords) || notMoney.MatchString(c.Description) {
		return ""
	}
	return unit
}

// describedUnit is the unit a description gives, if any. ok is false when it leaves a doubt about what the value is in. byName is what the name says, which it may say again anywhere.
func describedUnit(d, byName string) (unit string, ok bool) {
	d = strings.Join(strings.Fields(d), " ")
	if m := inCents.FindStringSubmatch(d); m != nil {
		return strings.ToLower(m[1]), true
	}
	beside := d
	if m := stated.FindStringSubmatchIndex(d); m != nil {
		word := d[m[4]:m[5]]
		if unit = moneyWord(word); unit == "" {
			unit = measures[strings.ToLower(word)]
		}
		if unit != "" {
			beside = d[:m[4]] + d[m[5]:]
		}
	}
	if !plain(beside, byName) || unit == "cents" || unit == "pence" {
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

// WithOwnUnit is a page's card and its columns' units with the unit someone gave its figure or chart by hand, which is right whatever the catalogue or the answer said. An empty one is none at all, and % on a share changes nothing, since that is how one is shown.
func WithOwnUnit(card *QueryCard, units []string, unit string) (*QueryCard, []string) {
	out := *card
	if unit == "%" && card.Format == "percent" {
		return &out, units
	}
	out.Unit = unit
	switch {
	case unit != "" && (!isCurrency(unit) || out.Format != "currency"), unit == "" && out.Format == "currency":
		// The answer's way to show it may be of another kind, such as a percentage
		out.Format = ""
	}
	if i := slices.Index(card.Columns, card.display().value); i >= 0 && i < len(units) {
		units = slices.Clone(units)
		units[i] = unit
	}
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
