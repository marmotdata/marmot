package assistant

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A query card may draw its rows as a chart. Which chart is decided here, from the rows the query returned: the model may suggest one on its query_data call, but the suggestion is kept only when it fits the result, and otherwise the kind follows from the result's shape. The chart keeps the rows it draws, as the source gave them, so it is never drawn from figures the model wrote, and it is stored with the card so it survives a reload. The panel lays it out (web/marmot/src/lib/assistant/chart.ts).

// The kinds of chart a card draws. A result that fits none of them, such as a single figure, is shown without one.
const (
	ChartLine      = "line"
	ChartBar       = "bar"
	ChartStacked   = "stacked"
	ChartMultiples = "multiples"
	ChartHeatmap   = "heatmap"
)

// chartKinds are the values the model's chart.kind may take. There is no none: gpt-oss sent it on most queries, daily spend per service included, and a result no chart fits is left without one anyway.
var chartKinds = []string{ChartLine, ChartBar, ChartStacked, ChartMultiples, ChartHeatmap}

// Bounds on what each kind draws, so it stays readable in the 460px panel.
const (
	minLinePoints   = 4
	maxLinePoints   = 500
	minBars         = 2
	maxBarsUnfolded = 12
	// foldAfter is how many bars a long ranking keeps before folding the rest into one
	foldAfter = 7
	// foldShare is the most of the total the folded bar may hold before the fold hides the answer
	foldShare      = 0.5
	minParts       = 2
	maxParts       = 5
	maxMultiples   = 8
	maxHeatmapAxis = 31
	maxHeatmapCell = 400
	minHeatmapCell = 4
	// minHeatmapFill is the least of a heatmap's grid its rows fill
	minHeatmapFill = 0.4
	// chartLabel is as much of a category's name as a chart keeps
	chartLabel = 80
)

// Chart is how a query card draws its rows. Rows hold, for each point, the x value, then the series value for multiples and heatmap, then the y value, as the source gave them, except that a date or time is written in ISO 8601.
type Chart struct {
	Kind   string     `json:"kind" enums:"line,bar,stacked,multiples,heatmap"`
	X      string     `json:"x"`
	Y      string     `json:"y"`
	Series string     `json:"series,omitempty"`
	Rows   [][]string `json:"rows"`
	// Other is the smallest bars of a long ranking, folded into one, or the smallest series of small multiples, folded into one panel whose rows name no series
	Other *ChartOther `json:"other,omitempty"`
	// Partial is the period left off the end of a line because it is not over yet, such as today
	Partial string `json:"partial,omitempty"`
	// Cut is set when the query may have left out rows, as LIMIT 10 does, so that the values drawn add up to no total of all
	Cut bool `json:"cut,omitempty"`
	// unfolded is every bar of a folded ranking that would fit, until ofPart knows whether the query asked for just so many
	unfolded [][]string
} // @name AssistantChart

// ChartOther is the bars a ranking, or the series small multiples, folded into one: how many, and their sum.
type ChartOther struct {
	Count int    `json:"count"`
	Value string `json:"value"`
} // @name AssistantChartOther

// chartHint is the chart the model suggested on query_data.
type chartHint struct {
	Kind   string `json:"kind"`
	X      string `json:"x"`
	Y      string `json:"y"`
	Series string `json:"series"`
}

// chartProperty is the property the assistant adds to query_data's schema beside format and unit.
var chartProperty = map[string]any{
	"type":        "object",
	"description": "Optional. How the card under your answer draws the rows; the server checks it against the result and picks one itself when it does not fit or is left out. line: x a date or time, y a number, at least 4 points. bar: x a category, y a number, a ranking. stacked: 2 to 5 parts of one whole. multiples: x a date, series a category, y a number; past 8 series the smallest fold into one panel. heatmap: x and series two discrete axes such as hour and day, y a number. Name result columns exactly.",
	"properties": map[string]any{
		"kind":   map[string]any{"type": "string", "enum": chartKinds},
		"x":      map[string]any{"type": "string"},
		"y":      map[string]any{"type": "string"},
		"series": map[string]any{"type": "string"},
	},
	"required": []string{"kind"},
}

// cardChart is the chart for a query_data result: the model's suggestion when it fits the rows, otherwise the one their shape calls for, or nil for none. now finds a period that is not over yet.
func cardChart(input json.RawMessage, q *queryResult, now time.Time) *Chart {
	if len(q.columns) == 0 || len(q.rows) < 2 {
		return nil
	}
	t := chartTable{columns: q.columns, rows: q.rows, complete: q.whole, now: now}
	var in struct {
		Chart *chartHint `json:"chart"`
	}
	var c *Chart
	if json.Unmarshal(input, &in) == nil && in.Chart != nil {
		c = t.fit(*in.Chart)
	}
	if c == nil {
		c = t.infer()
	}
	// A chart of values that all read as zero, as sums of rows that cancel out do, draws only their noise: prod's axis read -9.69E-8 USD
	if c != nil {
		format, unit := cardFormat(input)
		if zeroChart(c, cardDisplay{value: c.Y, format: format, unit: unit}) {
			return nil
		}
	}
	return c
}

// ofPart marks the chart of a result of n rows that may not be all. Its parts are then no shares of a whole, so they are drawn as a ranking.
func (c *Chart) ofPart(statement string, n int, truncated bool) {
	if c == nil {
		return
	}
	bars := c.unfolded
	c.unfolded = nil
	if !truncated && !cutsRows(statement, n) {
		return
	}
	c.Cut = true
	// Someone who asked for the top ten gets ten bars, not seven and the sum of three
	if bars != nil {
		c.Rows, c.Other = bars, nil
	}
	if c.Kind == ChartStacked {
		c.Kind = ChartBar
	}
}

// lastBound and firstBound are the bounds that end a statement or begin it, whose number alone says whether they left out rows. noBound is one that never does, and anyBound any other.
var (
	lastBound  = regexp.MustCompile(`(?i)\b(?:limit|fetch\s+(?:first|next))\s+(\d+)(?:\s+rows?\s+only|\s+with\s+ties)?[\s;]*$`)
	firstBound = regexp.MustCompile(`(?i)^\s*select\s+(?:distinct\s+)?top\s*\(?\s*(\d+)\b\s*\)?`)
	noBound    = regexp.MustCompile(`(?i)\b(?:offset|skip)\s+0\b(?:\s+rows?\b)?`)
	anyBound   = regexp.MustCompile(`(?i)\b(?:rownum|tablesample|percent|fetch\s+(?:first|next)|(?:limit|offset|skip|top)\s*[\d$:?@({']|(?:limit|skip)\s+\w+\()`)
	// inCypher is an arrow or a line between two nodes, which SQL would read as a comment
	inCypher = regexp.MustCompile(`--\s*[(>]`)
)

// cutsRows reports whether a statement may have left out rows of a result of n. Only a bound of more rows than came back, with nothing after it that could read the rows it kept, left out none. One in a value to compare with = left out none of these rows either. Losing a total that is right does less harm than one of the top ten told as the total of all.
func cutsRows(statement string, n int) bool {
	reached := func(number string) bool {
		most, err := strconv.Atoi(number)
		return err != nil || most <= n
	}
	tokens, ok := sqlTokens(statement)
	if !ok || inCypher.MatchString(statement) {
		rest := noBound.ReplaceAllString(statement, " ")
		for _, bound := range []*regexp.Regexp{lastBound, firstBound} {
			if m := bound.FindStringSubmatchIndex(rest); m != nil {
				if reached(rest[m[2]:m[3]]) {
					return true
				}
				rest = rest[:m[0]] + " " + rest[m[1]:]
			}
		}
		return anyBound.MatchString(rest)
	}
	word := func(i int, words ...string) bool {
		return i >= 0 && i < len(tokens) && tokens[i].kind == tokWord && tokens[i].is(words...)
	}
	symbol := func(i int, symbols ...string) bool {
		return i >= 0 && i < len(tokens) && tokens[i].kind == tokSymbol && tokens[i].is(symbols...)
	}
	number := func(i int) bool { return i < len(tokens) && tokens[i].kind == tokNumber }
	// ends reports whether nothing from i on reads the rows kept
	ends := func(i int) bool {
		for word(i, "row", "rows", "only", "with", "ties") && !word(i+1, "as") || word(i, "offset") && number(i+1) && tokens[i+1].text == "0" {
			if word(i, "offset") {
				i++
			}
			i++
		}
		return i >= len(tokens) || symbol(i, ";") || word(i, "format", "settings")
	}
	// picks says of each open bracket whether a bound in it leaves out none of the rows: after = one anywhere within only picks a value, and after EXISTS one directly in it
	const all, own = "all", "own"
	var picks []string
	for i, t := range tokens {
		switch {
		case symbol(i, "("):
			pick := ""
			if len(picks) > 0 && picks[len(picks)-1] == all || symbol(i-1, "=") {
				pick = all
			} else if word(i-1, "exists") {
				pick = own
			}
			picks = append(picks, pick)
			continue
		case symbol(i, ")"):
			picks = picks[:max(0, len(picks)-1)]
			continue
		case t.kind != tokWord, len(picks) > 0 && picks[len(picks)-1] != "", i > 0 && tokens[i-1].is(".", "as", ",") && !t.is("rownum"):
			// A value or a name
			continue
		}
		at, front, below := i+1, false, false
		switch {
		case word(i, "tablesample"):
			return true
		case word(i, "rownum"):
			if !symbol(at, "<", "<=") {
				return true
			}
			below = symbol(at, "<")
			at++
		case word(i, "top") && (word(i-1, "select") || word(i-1, "distinct", "all") && word(i-2, "select")) && (number(at) || symbol(at, "(", "@", ":", "?")):
			front = true
			if symbol(at, "(") {
				at++
			}
		case word(i, "fetch") && word(at, "first", "next"):
			at++
		case word(i, "limit", "offset", "skip") && (number(at) || symbol(at, ":", "?", "@", "(") || at < len(tokens) && tokens[at].kind == tokString || symbol(at+1, "(") && tokens[at].kind == tokWord && !word(at, "in", "and", "or", "not")):
			if !word(i, "limit") {
				if word(i-1, "with") || number(at) && tokens[at].text == "0" {
					continue
				}
				return true
			}
			if number(at) && tokens[at].text == "0" && symbol(at+1, ",") {
				at += 2
			}
		default:
			continue
		}
		if len(picks) > 0 || !number(at) || reached(tokens[at].text) || below && tokens[at].text == strconv.Itoa(n+1) || front && (word(at+1, "percent") || word(at+2, "percent")) || !front && !ends(at+1) {
			return true
		}
	}
	return false
}

// zeroChart reports whether every value a chart draws reads as zero, as the card shows it.
func zeroChart(c *Chart, d cardDisplay) bool {
	values := make([]string, 0, len(c.Rows)+1)
	for _, row := range c.Rows {
		values = append(values, row[len(row)-1])
	}
	if c.Other != nil {
		values = append(values, c.Other.Value)
	}
	for _, text := range values {
		if v, ok := cellNumber(text); !ok || !aboutZero(v, d.money(c.Y, text)) {
			return false
		}
	}
	return true
}

// chartTable is a query's whole result, as cardChart reads it.
type chartTable struct {
	columns  []string
	rows     [][]string
	complete bool
	now      time.Time
}

// column is the index of the column named name, exactly or else in another case, or -1.
func (t chartTable) column(name string) int {
	if i := slices.Index(t.columns, name); i >= 0 {
		return i
	}
	for i, c := range t.columns {
		if name != "" && strings.EqualFold(c, name) {
			return i
		}
	}
	return -1
}

// cell is row r's value in column c, empty where the row is short.
func (t chartTable) cell(r, c int) string {
	if c < len(t.rows[r]) {
		return t.rows[r][c]
	}
	return ""
}

func (t chartTable) numeric(c int) bool {
	for r := range t.rows {
		if _, ok := cellNumber(t.cell(r, c)); !ok {
			return false
		}
	}
	return true
}

func (t chartTable) temporal(c int) bool {
	for r := range t.rows {
		if _, ok := chartTime(t.cell(r, c)); !ok {
			return false
		}
	}
	return true
}

// discrete is a column whose values name categories: text, or whole numbers such as an hour or a weekday.
func (t chartTable) discrete(c int) bool {
	for r := range t.rows {
		v := t.cell(r, c)
		if v == "" || (!wholeCell.MatchString(v) && numericCell.MatchString(v)) {
			return false
		}
	}
	return !t.temporal(c)
}

// category is a discrete column that is not a number, as a ranking's labels are.
func (t chartTable) category(c int) bool {
	return t.discrete(c) && !t.numeric(c)
}

// identifying matches a column whose numbers say which thing or when rather than how much: an id, a key, a code or a year, as client_id, clientId or postcode. A word that only ends in the same letters, such as paid, is not one.
var identifying = regexp.MustCompile(`(?i:^|[_\s.-])(?i:u?u?ids?|key|code|ref|reference|year|zip|postcode|zipcode|phone|telephone|port|version)$|[a-z0-9](?:Id|ID|Key|Code|Ref|Year)$`)

// names reports whether a column's numbers name things, so that no length or shade says anything of them.
func (t chartTable) names(c int) bool {
	return identifying.MatchString(strings.TrimSpace(t.columns[c]))
}

// fit is the chart the model suggested, or nil when the result does not fit it.
func (t chartTable) fit(h chartHint) *Chart {
	x, y := t.column(h.X), t.column(h.Y)
	if x < 0 || y < 0 || x == y || t.names(y) {
		return nil
	}
	s := -1
	if h.Series != "" {
		if s = t.column(h.Series); s < 0 || s == x || s == y {
			return nil
		}
	}
	switch h.Kind {
	case ChartLine:
		if s >= 0 {
			return t.multiples(x, s, y)
		}
		return t.line(x, y)
	case ChartMultiples:
		if s < 0 {
			return nil
		}
		return t.multiples(x, s, y)
	case ChartBar:
		if s >= 0 || !t.discrete(x) {
			return nil
		}
		return t.bar(x, y)
	case ChartStacked:
		if s >= 0 || !t.discrete(x) {
			return nil
		}
		return t.stacked(x, y)
	case ChartHeatmap:
		if s < 0 {
			return nil
		}
		return t.heatmap(x, s, y)
	}
	return nil
}

// infer is the chart the result's shape calls for, read only from a plain shape: a number beside a date or a category, or beside two of them. Anything else has no chart unless the model names its columns.
func (t chartTable) infer() *Chart {
	n := len(t.columns)
	if n < 2 || n > 3 {
		return nil
	}
	// The value is the last numeric column; the others say where it goes
	y := -1
	for c := n - 1; c >= 0 && y < 0; c-- {
		if t.numeric(c) && !t.names(c) {
			y = c
		}
	}
	if y < 0 {
		return nil
	}
	var axes []int
	for c := range n {
		if c != y {
			axes = append(axes, c)
		}
	}
	if n == 2 {
		switch a := axes[0]; {
		case t.temporal(a):
			return t.line(a, y)
		case t.category(a):
			if shareColumn.MatchString(t.columns[y]) && t.wholeOfParts(y) {
				if c := t.stacked(a, y); c != nil {
					return c
				}
			}
			return t.bar(a, y)
		}
		return nil
	}
	a, b := axes[0], axes[1]
	switch {
	case t.temporal(a) && t.discrete(b):
		return t.multiples(a, b, y)
	case t.temporal(b) && t.discrete(a):
		return t.multiples(b, a, y)
	case t.discrete(a) && t.discrete(b):
		// The axis with more values runs across, as hours do beside days
		if t.count(b) > t.count(a) {
			a, b = b, a
		}
		if c := t.heatmap(a, b, y); c != nil {
			return c
		}
		// Rows that are each one thing, with its id or its group beside its name, are a ranking of those things
		for _, x := range []int{a, b} {
			if t.category(x) && !t.names(x) && t.distinct(x) {
				return t.bar(x, y)
			}
		}
	}
	return nil
}

// shareColumn is a value column named as a part of a whole, such as share or pct_of_total.
var shareColumn = regexp.MustCompile(`(?i)(share|percent|pct|proportion|fraction|ratio)`)

// wholeOfParts is whether a column's values add up to one whole, as 1 or as 100.
func (t chartTable) wholeOfParts(y int) bool {
	sum := 0.0
	for r := range t.rows {
		v, _ := cellNumber(t.cell(r, y))
		sum += v
	}
	return math.Abs(sum-1) < 0.02 || math.Abs(sum-100) < 2
}

// distinct is whether no two rows share their values in the given columns.
func (t chartTable) distinct(cols ...int) bool {
	seen := make(map[string]bool, len(t.rows))
	for r := range t.rows {
		var key strings.Builder
		for _, c := range cols {
			key.WriteString(t.cell(r, c))
			key.WriteByte(0)
		}
		if seen[key.String()] {
			return false
		}
		seen[key.String()] = true
	}
	return true
}

// count is how many different values a column holds.
func (t chartTable) count(c int) int {
	seen := map[string]bool{}
	for r := range t.rows {
		seen[t.cell(r, c)] = true
	}
	return len(seen)
}

// nonNegative is whether every value in a numeric column is 0 or more.
func (t chartTable) nonNegative(y int) bool {
	for r := range t.rows {
		if v, _ := cellNumber(t.cell(r, y)); v < 0 {
			return false
		}
	}
	return true
}

// point is one timed value of a line, with its row's other cells.
type point struct {
	at    time.Time
	x     string
	cells []string
}

// timed is the rows with the time in column x read, in time order, without the last period when it is not over yet.
func (t chartTable) timed(x int, rest ...int) (points []point, partial string) {
	for r := range t.rows {
		at, _ := chartTime(t.cell(r, x))
		p := point{at: at, x: isoTime(t.cell(r, x), at)}
		for _, c := range rest {
			p.cells = append(p.cells, t.cell(r, c))
		}
		points = append(points, p)
	}
	slices.SortStableFunc(points, func(a, b point) int { return a.at.Compare(b.at) })
	last := points[len(points)-1].at
	if end, ok := periodEnd(points, last); ok && !t.now.Before(last) && t.now.Before(end) {
		partial = points[len(points)-1].x
		points = slices.DeleteFunc(points, func(p point) bool { return p.at.Equal(last) })
	}
	return points, partial
}

func (t chartTable) line(x, y int) *Chart {
	if !t.temporal(x) || !t.numeric(y) || !t.distinct(x) || !t.complete {
		return nil
	}
	points, partial := t.timed(x, y)
	if len(points) < minLinePoints || len(points) > maxLinePoints {
		return nil
	}
	c := &Chart{Kind: ChartLine, X: t.columns[x], Y: t.columns[y], Partial: partial, Rows: make([][]string, 0, len(points))}
	for _, p := range points {
		c.Rows = append(c.Rows, []string{p.x, p.cells[0]})
	}
	return c
}

func (t chartTable) multiples(x, s, y int) *Chart {
	if !t.temporal(x) || !t.discrete(s) || !t.numeric(y) || !t.distinct(x, s) || !t.complete {
		return nil
	}
	if t.count(s) < 2 {
		return nil
	}
	points, partial := t.timed(x, s, y)
	times := map[int64]bool{}
	for _, p := range points {
		times[p.at.UnixNano()] = true
	}
	if len(times) < minLinePoints {
		return nil
	}
	// The series with the most in total comes first, as the one the panel marks
	total := map[string]float64{}
	var order []string
	for _, p := range points {
		if _, ok := total[p.cells[0]]; !ok {
			order = append(order, p.cells[0])
		}
		v, _ := cellNumber(p.cells[1])
		total[p.cells[0]] += v
	}
	slices.SortStableFunc(order, func(a, b string) int { return compareDesc(total[a], total[b]) })
	c := &Chart{Kind: ChartMultiples, X: t.columns[x], Y: t.columns[y], Series: t.columns[s], Partial: partial}
	// Past maxMultiples series, the smallest fold into one panel of their sum at each time, last: prod's spend per service had 23, and gave a table of 232 rows
	var folded []string
	if len(order) > maxMultiples {
		order, folded = order[:maxMultiples-1], order[maxMultiples-1:]
	}
	for _, name := range order {
		for _, p := range points {
			if p.cells[0] == name {
				c.Rows = append(c.Rows, []string{p.x, truncate(name, chartLabel), p.cells[1]})
			}
		}
	}
	if len(folded) > 0 {
		sums := map[string]float64{}
		var at []string
		sum := 0.0
		for _, p := range points {
			if !slices.Contains(folded, p.cells[0]) {
				continue
			}
			if _, ok := sums[p.x]; !ok {
				at = append(at, p.x)
			}
			v, _ := cellNumber(p.cells[1])
			sums[p.x] += v
			sum += v
		}
		for _, x := range at {
			c.Rows = append(c.Rows, []string{x, "", strconv.FormatFloat(sums[x], 'f', -1, 64)})
		}
		c.Other = &ChartOther{Count: len(folded), Value: strconv.FormatFloat(roundFigure(sum, sum), 'f', -1, 64)}
	}
	if len(c.Rows) > maxLinePoints {
		return nil
	}
	return c
}

// ranked is the rows of a category and a value, largest first.
func (t chartTable) ranked(x, y int) (rows [][]string, values []float64) {
	order := make([]int, len(t.rows))
	values = make([]float64, len(t.rows))
	for r := range t.rows {
		order[r] = r
		values[r], _ = cellNumber(t.cell(r, y))
	}
	slices.SortStableFunc(order, func(a, b int) int { return compareDesc(values[a], values[b]) })
	sorted := make([]float64, len(order))
	for i, r := range order {
		rows = append(rows, []string{truncate(t.cell(r, x), chartLabel), t.cell(r, y)})
		sorted[i] = values[r]
	}
	return rows, sorted
}

func (t chartTable) bar(x, y int) *Chart {
	if !t.numeric(y) || !t.nonNegative(y) || !t.distinct(x) {
		return nil
	}
	rows, values := t.ranked(x, y)
	c := &Chart{Kind: ChartBar, X: t.columns[x], Y: t.columns[y], Rows: rows}
	switch n := len(rows); {
	case n < minBars:
		return nil
	case n <= foldAfter+1:
		return c
	case !t.complete:
		// A fold sums every row, so it needs them all
		return nil
	default:
		total, folded := sumOf(values), sumOf(values[foldAfter:])
		if n > maxBarsUnfolded && (total == 0 || folded/total > foldShare) {
			return nil
		}
		if n <= maxBarsUnfolded {
			c.unfolded = rows
		}
		c.fold(total, folded)
		return c
	}
}

func sumOf(values []float64) float64 {
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum
}

// fold makes the bars after the first few one, whose value is their sum.
func (c *Chart) fold(total, folded float64) {
	c.Other = &ChartOther{Count: len(c.Rows) - foldAfter, Value: strconv.FormatFloat(roundFigure(folded, total), 'f', -1, 64)}
	c.Rows = c.Rows[:foldAfter]
}

func (t chartTable) stacked(x, y int) *Chart {
	if !t.numeric(y) || !t.nonNegative(y) || !t.distinct(x) || !t.complete {
		return nil
	}
	if n := len(t.rows); n < minParts || n > maxParts {
		return nil
	}
	rows, values := t.ranked(x, y)
	if values[0] <= 0 {
		return nil
	}
	return &Chart{Kind: ChartStacked, X: t.columns[x], Y: t.columns[y], Rows: rows}
}

func (t chartTable) heatmap(x, s, y int) *Chart {
	if !t.discrete(x) || !t.discrete(s) || !t.numeric(y) || !t.distinct(x, s) || !t.complete {
		return nil
	}
	nx, ns := t.count(x), t.count(s)
	if nx < 2 || ns < 2 || nx > maxHeatmapAxis || ns > maxHeatmapAxis || len(t.rows) < minHeatmapCell || len(t.rows) > maxHeatmapCell {
		return nil
	}
	// A grid needs its axes to cross: when each row has a value of its own on one of them, as an id beside a name, or most cells are empty, it is a list drawn as scattered squares
	if t.distinct(x) || t.distinct(s) || float64(len(t.rows)) < minHeatmapFill*float64(nx*ns) {
		return nil
	}
	c := &Chart{Kind: ChartHeatmap, X: t.columns[x], Y: t.columns[y], Series: t.columns[s], Rows: make([][]string, 0, len(t.rows))}
	for r := range t.rows {
		c.Rows = append(c.Rows, []string{truncate(t.cell(r, x), chartLabel), truncate(t.cell(r, s), chartLabel), t.cell(r, y)})
	}
	return c
}

func compareDesc(a, b float64) int {
	switch {
	case a > b:
		return -1
	case a < b:
		return 1
	}
	return 0
}

// chartLayouts are the ways a source writes a date or a time: ISO 8601 and SQL's, and Go's own, which the catalogue's query result uses for a timestamp.
var chartLayouts = []string{
	"2006-01-02",
	"2006-01",
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z07",
	"2006-01-02 15:04:05.999999999 -0700 MST",
	"2006-01-02 15:04:05.999999999 -0700",
}

// chartTime reads a cell as a date or a time.
func chartTime(text string) (time.Time, bool) {
	if len(text) < 7 || text[4] != '-' {
		return time.Time{}, false
	}
	for _, layout := range chartLayouts {
		if at, err := time.Parse(layout, text); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// isoTime is a date or time as the panel reads it: a date alone when it is midnight, otherwise ISO 8601 with its offset.
func isoTime(text string, at time.Time) string {
	if len(text) == len("2006-01") {
		return at.Format("2006-01-02")
	}
	if at.Hour() == 0 && at.Minute() == 0 && at.Second() == 0 && at.Nanosecond() == 0 {
		return at.Format("2006-01-02")
	}
	return at.Format(time.RFC3339)
}

// periodEnd is when the period starting at last ends, judged by the spacing of the points: a day, a week, a month or an hour. ok is false when the spacing is none of these.
func periodEnd(points []point, last time.Time) (time.Time, bool) {
	var step time.Duration
	for i := 1; i < len(points); i++ {
		if d := points[i].at.Sub(points[i-1].at); d > 0 && (step == 0 || d < step) {
			step = d
		}
	}
	day := 24 * time.Hour
	switch {
	case step == time.Hour:
		return last.Add(time.Hour), true
	case step == day:
		return last.AddDate(0, 0, 1), true
	case step == 7*day:
		return last.AddDate(0, 0, 7), true
	case step >= 28*day && step <= 31*day && last.Day() == 1:
		return last.AddDate(0, 1, 0), true
	}
	return time.Time{}, false
}

// chartNote tells the model what the card draws, so its answer reads the same figures, and what the chart left out. A chart supports the answer and never replaces it: gpt-oss wrote only that spend by service was "shown in the bar chart below", so the note asks for the answer in words and, for a ranking, gives the total the card heads it with and the largest, as the card shows them. d is how the card shows its values, whose format says when they do not add up. facts holds names and figures from the result, so it goes inside the data tag, and asks outside it.
func chartNote(c *Chart, d cardDisplay) (facts string, asks []fixedWords) {
	if c == nil {
		return "", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n## The chart\nThe card draws these rows as a %s chart of %s by %s", chartWord[c.Kind], c.Y, c.X)
	if c.Series != "" {
		fmt.Fprintf(&b, " and %s", c.Series)
	}
	b.WriteString(".")
	if c.Other != nil {
		unit := "bar"
		if c.Kind == ChartMultiples {
			unit = "panel"
		}
		fmt.Fprintf(&b, " It folds the %d smallest into one %s, of %s in all.", c.Other.Count, unit, figureAs(c.Other.Value, 0, d.money(c.Y, c.Other.Value)))
	}
	if c.Partial != "" {
		fmt.Fprintf(&b, " It leaves out %s, which is not over yet.", c.Partial)
		asks = append(asks, chartPartial)
	}
	ask := chartAnswer
	if (c.Kind == ChartBar || c.Kind == ChartStacked) && len(c.Rows) > 0 {
		ask = chartLargest
		if total, ok := chartTotal(c, d.format); ok {
			ask = chartRanked
			text := strconv.FormatFloat(total, 'f', -1, 64)
			fmt.Fprintf(&b, " The total, which the card shows over the chart, is %s.", figureAs(text, total, d.money(c.Y, text)))
		}
		largest, _ := cellNumber(c.Rows[0][1])
		fmt.Fprintf(&b, " The largest is %s at %s.", c.Rows[0][0], figureAs(c.Rows[0][1], math.Abs(largest), d.money(c.Y, c.Rows[0][1])))
	}
	// gpt-oss summed each service's days in its head and called them thousands: the totals are worked out for it
	if totals := seriesTotals(c, d); len(totals) > 0 {
		ask = chartTotals
		fmt.Fprintf(&b, " Each %s's total over the span the chart draws, largest first: %s.", c.Series, strings.Join(totals, ", "))
	}
	if c.Cut {
		asks = append(asks, chartCut)
	}
	return b.String(), append(asks, ask)
}

// seriesTotals is each series of small multiples with the sum of its values, as "EC2 256.65", in the order the panel draws them, largest first, each shown as the card shows the values; none when the values do not add up or may not all be there.
func seriesTotals(c *Chart, d cardDisplay) []string {
	if c.Cut || c.Kind != ChartMultiples || d.format == "percent" || notAdditive.MatchString(c.Y) {
		return nil
	}
	var order []string
	sums := map[string]float64{}
	for _, row := range c.Rows {
		if _, ok := sums[row[1]]; !ok {
			order = append(order, row[1])
		}
		v, _ := cellNumber(row[2])
		sums[row[1]] += v
	}
	scale := 0.0
	for _, v := range sums {
		scale = max(scale, math.Abs(v))
	}
	out := make([]string, 0, len(order))
	for _, name := range order {
		text := strconv.FormatFloat(sums[name], 'f', -1, 64)
		label := name
		if name == "" && c.Other != nil {
			label = fmt.Sprintf("the %d others", c.Other.Count)
		}
		out = append(out, label+" "+figureAs(text, scale, d.money(c.Y, text)))
	}
	return out
}

// chartTotal is the sum of a ranking's values, the folded bar's included, when they are all there and add up to something, as spend does and an average does not. The panel shows the same total over the chart (additive in web/marmot/src/lib/assistant/chart.ts).
func chartTotal(c *Chart, format string) (float64, bool) {
	if c.Cut || format == "percent" || notAdditive.MatchString(c.Y) {
		return 0, false
	}
	total := 0.0
	for _, row := range c.Rows {
		v, _ := cellNumber(row[len(row)-1])
		total += v
	}
	if c.Other != nil {
		v, _ := cellNumber(c.Other.Value)
		total += v
	}
	return total, true
}

// notAdditive is a column whose values do not add up: an average, a rate, a share or an extreme.
var notAdditive = regexp.MustCompile(`(?i)(avg|average|mean|median|rate|ratio|pct|percent|share|p\d\d|min|max|latency|duration)`)

var chartWord = map[string]string{
	ChartLine:      "line",
	ChartBar:       "bar",
	ChartStacked:   "100% bar",
	ChartMultiples: "small multiples line",
	ChartHeatmap:   "heatmap",
}
