package assistant

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Bounds on what a query card keeps: the first rows, enough to see the shape of the answer, with each cell cut short.
const (
	cardRows    = 5
	cardColumns = 20
	cardCell    = 200
)

// QueryCard is what a query_data call shows the person in place of a table in the reply: the statement, the first rows and how many there were.
type QueryCard struct {
	Source    string     `json:"source"`
	Statement string     `json:"statement"`
	Columns   []string   `json:"columns"`
	Rows      [][]string `json:"rows"`
	RowCount  int        `json:"row_count"`
	Truncated bool       `json:"truncated,omitempty"`
	// Format and Unit are how the model asked for a single value to be shown, such as currency in USD. They only change how the card looks, and are empty when the model gave none or gave one outside cardFormats.
	Format string `json:"format,omitempty" enums:"currency,percent,count,number,duration,date"`
	Unit   string `json:"unit,omitempty"`
	// Chart is how the card draws every row the query returned, or nil when it shows them only as a table (chart.go).
	Chart *Chart `json:"chart,omitempty"`
	// Superseded is an earlier query of the turn that the answer does not rest on, which the panel folds to one line without its chart (shownCards).
	Superseded bool `json:"superseded,omitempty"`
	// Withheld is set when the result was shown to the person but not sent to the model, which may not have it.
	Withheld bool `json:"withheld,omitempty"`
	// Basis is what the query covers, in a sentence or two read from its statement, such as "Covers only rows where status is returned.", or empty when that is not certain (querybasis.go).
	Basis string `json:"basis,omitempty"`
	// reading is what was read of the statement, or nil when it could not be read (querychecks.go)
	reading *reading
	// read is every number the model read of the result, for telling which query the answer rests on
	read []float64
} // @name AssistantQueryCard

// cardFormats are the values query_data's format may take; anything else is ignored.
var cardFormats = []string{"currency", "percent", "count", "number", "duration", "date"}

// cardUnit is what a unit may look like: a currency code such as USD, or a short measure such as ms, GB or req/s.
var cardUnit = regexp.MustCompile(`^[A-Za-z%µ°][A-Za-z0-9%µ°/]{0,11}$`)

// The properties the assistant adds to query_data's schema. The catalog's own query_data does not take them, so they are taken off the input before the call (withoutCardFormat).
var cardFormatProperties = map[string]any{
	"format": map[string]any{
		"type":        "string",
		"enum":        cardFormats,
		"description": "Optional. How the card under your answer shows the result when it is a single value: currency for money, percent for a fraction where 0.12 is 12% (for a value already in percent, such as 12, use number with unit %), count for a number of things, number for any other figure, duration for a length of time, date for a date. Leave it out when unsure.",
	},
	"unit": map[string]any{
		"type":        "string",
		"description": "Optional, with format. The currency's ISO code for currency, such as USD or GBP, or the measure for number or duration, such as ms, s, GB or %.",
	},
	"chart": chartProperty,
}

// cardFormat reads the format and unit the model gave query_data, keeping each only when it is one the card knows.
func cardFormat(input json.RawMessage) (format, unit string) {
	var in struct {
		Format any `json:"format"`
		Unit   any `json:"unit"`
	}
	if json.Unmarshal(input, &in) != nil {
		return "", ""
	}
	if f, ok := in.Format.(string); ok && slices.Contains(cardFormats, f) {
		format = f
	}
	if u, ok := in.Unit.(string); ok && cardUnit.MatchString(u) {
		unit = u
	}
	return format, unit
}

// withoutCardFormat is query_data's input as the catalog takes it, without the card's format, unit and chart.
func withoutCardFormat(input json.RawMessage) json.RawMessage {
	var args map[string]json.RawMessage
	if json.Unmarshal(input, &args) != nil {
		return input
	}
	_, hasFormat := args["format"]
	_, hasUnit := args["unit"]
	_, hasChart := args["chart"]
	if !hasFormat && !hasUnit && !hasChart {
		return input
	}
	delete(args, "format")
	delete(args, "unit")
	delete(args, "chart")
	out, err := json.Marshal(args)
	if err != nil {
		return input
	}
	return out
}

// queryCard reads a query_data result, a heading with the row count and a markdown table, into a card. ok is false for anything else, such as a refusal.
func queryCard(source, statement, result string) (*QueryCard, bool) {
	lines := strings.Split(result, "\n")
	if len(lines) == 0 {
		return nil, false
	}
	head, ok := strings.CutPrefix(strings.TrimSpace(lines[0]), "# Query result: ")
	if !ok {
		return nil, false
	}
	count, rest, _ := strings.Cut(head, " ")
	n, err := strconv.Atoi(count)
	if err != nil {
		return nil, false
	}
	card := &QueryCard{Source: truncate(source, maxPageField), Statement: truncate(statement, maxMessageRunes), RowCount: n, Truncated: strings.Contains(rest, "truncated"), Columns: []string{}, Rows: [][]string{}}
	table := 0
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			if table > 0 {
				break
			}
			continue
		}
		table++
		cells := tableCells(line)
		switch {
		case table == 1:
			card.Columns = cells
		case table == 2:
			// the separator under the header
		case len(card.Rows) < cardRows:
			card.Rows = append(card.Rows, cells)
		}
	}
	if len(card.Columns) > cardColumns {
		card.Columns = card.Columns[:cardColumns]
		for i, r := range card.Rows {
			if len(r) > cardColumns {
				card.Rows[i] = r[:cardColumns]
			}
		}
	}
	return card, true
}

// wholeDays writes a result's columns of days as days. A source gives DATE_TRUNC('week', ...) as midnight UTC, and a server in another time zone writes that as 01:00+01:00 for the summer half of the year, which reads as a time on the card and to the model.
func wholeDays(result string) string {
	lines := strings.Split(result, "\n")
	var body []int
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "|") {
			body = append(body, i)
		} else if len(body) > 0 {
			break
		}
	}
	if len(body) < 3 {
		return result
	}
	body = body[2:]
	for c := range tableCells(strings.TrimSpace(lines[body[0]])) {
		days, shifted := map[int][2]string{}, false
		for _, i := range body {
			cells := tableCells(strings.TrimSpace(lines[i]))
			if c >= len(cells) || cells[c] == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339, cells[c])
			if err != nil || !at.UTC().Equal(at.UTC().Truncate(24*time.Hour)) {
				days = nil
				break
			}
			_, offset := at.Zone()
			shifted = shifted || offset != 0
			days[i] = [2]string{cells[c], at.UTC().Format(time.DateOnly)}
		}
		if !shifted {
			continue
		}
		for i, d := range days {
			lines[i] = strings.Replace(lines[i], d[0], d[1], 1)
		}
	}
	return strings.Join(lines, "\n")
}

// tableCells splits one markdown table row on the pipes that are not escaped, and unescapes what is left, each cell cut to what a card keeps.
func tableCells(line string) []string {
	cells := splitCells(line)
	for i, c := range cells {
		cells[i] = truncate(c, cardCell)
	}
	return cells
}

// splitCells splits one markdown table row on the pipes that are not escaped, and unescapes what is left.
func splitCells(line string) []string {
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	var cells []string
	var cell strings.Builder
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line) && line[i+1] == '|':
			cell.WriteByte('|')
			i++
		case line[i] == '|':
			cells = append(cells, cell.String())
			cell.Reset()
		default:
			cell.WriteByte(line[i])
		}
	}
	return append(cells, cell.String())
}

// How a query's figures are rounded, the same for the model as for the card the person sees (web/marmot/src/lib/assistant/querycard.ts, roundFigure and formatCell), so the two never tell different figures. The cases in testdata/figures.json hold both to it:
//
//   - Money is shown to the cent, rounded as JavaScript's Math.round rounds
//     the value in cents, half up, so anything under half a cent is 0. A
//     column is money as cardDisplay.money says.
//   - Any other whole number is exact, however big, since it may be an id or a count past what a double holds.
//   - Any other number is a float. One under 1e-9, or under 1e-9 times the
//     largest value in its column, is the residue of floating point
//     arithmetic, such as credits netted off against usage, and is 0.
//   - Under 1e-6 or from 1e15 up it keeps 4 significant digits; from 1e12
//     up it is rounded to a whole number; from 1e4 up it keeps two decimals,
//     since it may be money under any name; otherwise it keeps 6 significant digits.
//   - Rounding is half away from zero, on the value the double holds, as JavaScript's toPrecision rounds.
//   - An exponent carries its sign, as every database driver writes one, so an id such as 123e4567 is text.
var (
	numericCell = regexp.MustCompile(`^[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]\d+)?$`)
	wholeCell   = regexp.MustCompile(`^[-+]?\d+$`)
	// singleFigure is the line a query result gives a single value on, before its table
	singleFigure = regexp.MustCompile(`^(\*\*(.*)\*\*: )(.*)$`)
	// moneyName is a column whose name says it holds money, as the card reads one when the model gave no format for it
	moneyName = regexp.MustCompile(`(?i)usd|cost|amount|spend|price`)
)

// currencies are the ISO 4217 codes a unit may name a currency by, as JavaScript's Intl knows them; the card holds the same list (querycard.ts), and testdata/figures.json holds both to it.
var currencies = strings.Fields("AED AFN ALL AMD ANG AOA ARS AUD AWG AZN BAM BBD BDT BGN BHD BIF BMD BND BOB BRL BSD BTN BWP BYN BZD CAD CDF CHF CLP CNY COP CRC CUC CUP CVE CZK DJF DKK DOP DZD EGP ERN ETB EUR FJD FKP GBP GEL GHS GIP GMD GNF GTQ GYD HKD HNL HRK HTG HUF IDR ILS INR IQD IRR ISK JMD JOD JPY KES KGS KHR KMF KPW KRW KWD KYD KZT LAK LBP LKR LRD LSL LYD MAD MDL MGA MKD MMK MNT MOP MRU MUR MVR MWK MXN MYR MZN NAD NGN NIO NOK NPR NZD OMR PAB PEN PGK PHP PKR PLN PYG QAR RON RSD RUB RWF SAR SBD SCR SDG SEK SGD SHP SLE SLL SOS SRD SSP STN SVC SYP SZL THB TJS TMT TND TOP TRY TTD TWD TZS UAH UGX USD UYU UZS VES VND VUV WST XAF XCD XCG XDR XOF XPF XSU YER ZAR ZMW ZWG ZWL")

// isCurrency reports whether a unit names a currency, such as USD or gbp; a measure such as min or kWh does not.
func isCurrency(unit string) bool {
	return len(unit) == 3 && slices.Contains(currencies, strings.ToUpper(unit))
}

// cardDisplay is how a card shows a query's columns: the format and unit the model gave, which apply to its value column, the one a chart draws or the single value.
type cardDisplay struct {
	value  string
	format string
	unit   string
}

// display is how this card shows its columns.
func (c *QueryCard) display() cardDisplay {
	d := cardDisplay{format: c.Format, unit: c.Unit}
	switch {
	case c.Chart != nil:
		d.value = c.Chart.Y
	case len(c.Columns) == 1:
		d.value = c.Columns[0]
	}
	return d
}

// currency is the currency the card shows its money in, by its code: the model's unit, or USD for a column named for it, as the card reads them (querycard.ts, formatCell); empty when it names none.
func (c *QueryCard) currency() string {
	if isCurrency(c.Unit) && c.Format != "percent" && c.Format != "count" && c.Format != "duration" && c.Format != "date" {
		return strings.ToUpper(c.Unit)
	}
	for _, col := range c.Columns {
		if usdColumn.MatchString(col) {
			return "USD"
		}
	}
	// A sum of amount_usd under another name is still in dollars, though the card shows it plainly
	for _, m := range moneyIdentifier.FindAllStringSubmatch(c.Statement, -1) {
		if isCurrency(m[1]) {
			return strings.ToUpper(m[1])
		}
	}
	return ""
}

// usdColumn is a column the card shows in US dollars by its name alone
var usdColumn = regexp.MustCompile(`(?i)usd`)

// moneyIdentifier is a column in a query named for money and, after it, a currency's code, such as amount_usd or cost_gbp
var moneyIdentifier = regexp.MustCompile(`(?i)\b\w*(?:cost|amount|spend|price)\w*_([a-z]{3})\b`)

// money reports whether a cell of a column is shown as money, to the cent: the value column when the model said currency, or gave a currency as its unit without saying it is something else, and otherwise a fractional value in a column named as money. The card decides the same way (querycard.ts, formatCell).
func (d cardDisplay) money(column, text string) bool {
	if column != "" && column == d.value {
		switch {
		case d.format == "currency":
			return true
		case d.format != "" && d.format != "number":
			return false
		case isCurrency(d.unit):
			return true
		case d.format == "number":
			return false
		}
	}
	return moneyName.MatchString(column) && !wholeCell.MatchString(text)
}

// figureNoise is how small a value is, absolutely or beside the largest in its column, before it is the residue of floating point arithmetic.
const figureNoise = 1e-9

// cellNumber is a cell's value when it is a number, whole or not.
func cellNumber(text string) (float64, bool) {
	if !numericCell.MatchString(text) {
		return 0, false
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

// figure is one cell as the model reads it: a whole number as written, a float rounded, and anything else as written. scale is the largest absolute value in the cell's column.
func figure(text string, scale float64) string {
	if wholeCell.MatchString(text) {
		return text
	}
	v, ok := cellNumber(text)
	if !ok {
		return text
	}
	return strconv.FormatFloat(roundFigure(v, scale), 'f', -1, 64)
}

// moneyFigure is a cell shown as money as the model reads it: to the cent, as the card shows it. Anything that is not a number is as written.
func moneyFigure(text string) string {
	v, ok := cellNumber(text)
	if !ok {
		return text
	}
	return strconv.FormatFloat(cents(v), 'f', 2, 64)
}

// figureAs is a cell as the model reads it, as money when the card shows it so.
func figureAs(text string, scale float64, money bool) string {
	if money {
		return moneyFigure(text)
	}
	return figure(text, scale)
}

// cents is v rounded to the cent as the card rounds it, Math.round(v * 100) / 100: half up, on the double v * 100 gives. It is never -0.
func cents(v float64) float64 {
	// The conversion rounds v * 100 to a double first, so arm64 cannot fuse it into x-r below.
	x := float64(v * 100)
	r := math.Floor(x)
	if x-r >= 0.5 {
		r++
	}
	if r == 0 {
		return 0
	}
	return r / 100
}

// roundFigure is a float rounded as the card shows it, with noise as 0.
func roundFigure(v, scale float64) float64 {
	abs := math.Abs(v)
	switch {
	case abs < figureNoise || abs < figureNoise*scale:
		return 0
	case abs >= 1e15 || abs < 1e-6:
		return roundSignificant(v, 4)
	case abs >= 1e12:
		return math.Round(v)
	case abs >= 1e4:
		return roundSignificant(v, len(strconv.FormatInt(int64(abs), 10))+2)
	default:
		return roundSignificant(v, 6)
	}
}

// roundSignificant rounds v to digits significant digits, half away from zero on the exact value the double holds.
func roundSignificant(v float64, digits int) float64 {
	// Forty digits are exact enough to tell a tie from a value either side of it
	mantissa, exp, _ := strings.Cut(strconv.FormatFloat(math.Abs(v), 'e', 40, 64), "e")
	all := strings.Replace(mantissa, ".", "", 1)
	e, err := strconv.Atoi(exp)
	if err != nil {
		return v
	}
	kept := []byte(all[:digits])
	if all[digits] >= '5' {
		i := digits - 1
		for ; i >= 0 && kept[i] == '9'; i-- {
			kept[i] = '0'
		}
		if i < 0 {
			kept = append([]byte{'1'}, kept...)
			e++
		} else {
			kept[i]++
		}
	}
	r, err := strconv.ParseFloat(string(kept[:digits])+"e"+strconv.Itoa(e-digits+1), 64)
	if err != nil {
		return v
	}
	if v < 0 {
		return -r
	}
	return r
}

// cleanFigures is a query result as the model reads it, with each figure shown as the card shows it: money to the cent, 929.3999999999999 as 929.4, 1.5e+06 as 1500000 and noise as 0. gpt-oss repeated the noise to the person as the answer, and told $141.35 where the card showed $141.34. Only the single value and the table are read; the card keeps the values as the source gave them.
func cleanFigures(result string, d cardDisplay) string {
	lines := strings.Split(result, "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if start < 0 && strings.HasPrefix(trimmed, "|") {
			start = i
		} else if start >= 0 && !strings.HasPrefix(trimmed, "|") {
			end = i
			break
		}
	}
	head := len(lines)
	if start >= 0 {
		head = start
	}
	for i := range lines[:head] {
		if m := singleFigure.FindStringSubmatch(lines[i]); m != nil {
			v, ok := cellNumber(m[3])
			if ok {
				lines[i] = m[1] + figureAs(m[3], math.Abs(v), d.money(m[2], m[3]))
			}
		}
	}
	// The header and the line under it, then the rows
	if start < 0 || end-start < 3 {
		return strings.Join(lines, "\n")
	}
	header := splitCells(strings.TrimSpace(lines[start]))
	for c := range header {
		header[c] = strings.TrimSpace(header[c])
	}
	rows := make([][]string, 0, end-start-2)
	var scales []float64
	for _, line := range lines[start+2 : end] {
		cells := splitCells(strings.TrimSpace(line))
		for c := range cells {
			cells[c] = strings.TrimSpace(cells[c])
			for len(scales) <= c {
				scales = append(scales, 0)
			}
			if v, ok := cellNumber(cells[c]); ok {
				scales[c] = max(scales[c], math.Abs(v))
			}
		}
		rows = append(rows, cells)
	}
	for r, cells := range rows {
		for c := range cells {
			column := ""
			if c < len(header) {
				column = header[c]
			}
			cells[c] = strings.ReplaceAll(figureAs(cells[c], scales[c], d.money(column, cells[c])), "|", "\\|")
		}
		lines[start+2+r] = "| " + strings.Join(cells, " | ") + " |"
	}
	return strings.Join(lines, "\n")
}

// cannotTell is an answer that says the figure is not to be had.
var cannotTell = regexp.MustCompile(`(?i)\b(?:can(?:no|['’])t|can not|could ?n[o'’]t|could not|unable to|was ?n[o'’]t able to|was not able to)\s+(?:\w+\s+){0,2}(?:find|locate|calculate|answer|determine|tell|give|work out|provide|get|say|compute)\b|\b(?:is|are|there is|there are|has|have|holds?|contains?|with)\s+no\s+(?:\w+\s+){0,3}(?:tables?|columns?|fields?|data|records? of|information)\b|\b(?:does|do|did)\s?n[o'’]t\s+(?:have|hold|record|store|contain|include|track)\b|\b(?:does|do|did) not (?:have|hold|record|store|contain|include|track)\b|\bnone of (?:them|these|those|the)(?: tables)? (?:holds?|contains?|records?|stores?|has|have)\b|\bno (?:\w+ ){0,2}(?:tables?|columns?|sources?|assets?) (?:\w+ ){0,5}(?:holds?|contains?|records?|stores?|has|have|match(?:es)?|with|that)\b|\b(?:cannot|can['’]t|could not) be (?:worked out|calculated|found|answered|determined)\b`)

// answerFigures are the figures an answer gives, less the numbers in it that name something, such as a date.
func answerFigures(answer string) []proseFigure {
	text := figureText(answer)
	dates := dateSpans(text)
	var figures []proseFigure
	for _, f := range proseFigures(text) {
		if !namesThing(text, f, dates) {
			figures = append(figures, f)
		}
	}
	return figures
}

// restsOn is the card an answer rests on: the one whose figures it gives most, the later on a tie, or nil when it gives none of any card's.
func restsOn(cards []*QueryCard, answer string) *QueryCard {
	figures := answerFigures(answer)
	var on *QueryCard
	best := 0
	for _, c := range cards {
		n := 0
		for _, f := range figures {
			if f.grounded(c.read) {
				n++
			}
		}
		if n > 0 && n >= best {
			on, best = c, n
		}
	}
	return on
}

// shownCards is the cards a turn shows, in the order the queries ran. A query that found no rows is left out once a later one found some, as a query on today that came back empty before one on the latest day answered, so no empty card sits over the answer. Of the queries that found rows, the one the answer rests on is the one whose figures it gives most, the later on a tie, and the last when it gives none; any other that holds no figure the answer gives beyond those the first holds is superseded, such as a query run again with the filter the first lacked, and folds to one line with no chart. Under an answer that says the figure is not to be had and gives none of any card's, every card is superseded: "0 Staff pay" stood last under an answer that no table holds pay. In prod, a turn drew its chart from a first query over every record type while its answer read the second, over Usage alone; Qwen's answer to the second said several services came to $0.00, which the first's noise held too.
func shownCards(cards []*QueryCard, answer string) []*QueryCard {
	figures := proseFigures(answer)
	cites := func(c *QueryCard) int {
		n := 0
		for _, f := range figures {
			if f.specific && f.grounded(c.read) {
				n++
			}
		}
		return n
	}
	var anchor *QueryCard
	best := 0
	for _, c := range cards {
		if c.RowCount == 0 {
			continue
		}
		if n := cites(c); anchor == nil || n >= best {
			anchor, best = c, n
		}
	}
	unused := best == 0 && cannotTell.MatchString(answer) && restsOn(cards, answer) == nil
	if unused {
		anchor = nil
	}
	out := make([]*QueryCard, 0, len(cards))
	for i, card := range cards {
		if card.RowCount == 0 && slices.ContainsFunc(cards[i+1:], func(c *QueryCard) bool { return c.RowCount > 0 }) {
			continue
		}
		card.Superseded = (card.RowCount > 0 || unused) && card != anchor && !slices.ContainsFunc(figures, func(f proseFigure) bool {
			return f.specific && f.grounded(card.read) && (anchor == nil || !f.grounded(anchor.read))
		})
		card.Basis = card.basis()
		out = append(out, card)
	}
	return out
}
