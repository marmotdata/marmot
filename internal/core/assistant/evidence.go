package assistant

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// An answer may give a figure only when the conversation read it, the person wrote it or it follows from such figures by simple arithmetic. gpt-oss, whose queries had all failed, answered "A £12,340, B £8,720" for categories that were boards and cables. So every answer is held to what was read: the model is told once which figures nothing holds, and an answer that still gives one says so under it (untraced).
//
// A figure is told from the other numbers an answer has, such as a date, a version, a port or a step, by what stands around it (namesThing). Where the question is not about the data and no query was tried, only amounts of money, figures with a multiplier and numbers from 1,000 up are held to it, since a small number there is mostly a count of what is listed.

// evidence is what a conversation has read.
type evidence struct {
	numbers []float64
	// workable is set once something read gives figures that others can be worked out from in ways invented does not try: the person's words, the page, a chat thread, an earlier query or answer, or a list of things.
	workable bool
	// shares are the percentages that follow from a query's rows: what each value is of its column's total, and how a column changed from its first row to its last.
	shares []float64
	// worked is what follows from the results of queries by simple arithmetic.
	worked workings
	// year is this year, which the model is told, and refused the figures an answer gave that nothing read held.
	year    int
	refused []string
	// text is what was read, for the addresses in it.
	text strings.Builder
	// sources is what the person wrote and what lookups returned, with none of the model's own words, for the currency it names.
	sources strings.Builder
}

// gives notes whether text gives a figure rather than only names of days and the like.
func (e *evidence) gives(text string) {
	dates := dateSpans(text)
	e.workable = e.workable || slices.ContainsFunc(proseFigures(text), func(f proseFigure) bool { return !namesThing(text, f, dates) })
}

// said adds the person's own words.
func (e *evidence) said(text string) {
	e.gives(text)
	e.numbers = append(e.numbers, numbersIn(text)...)
	e.text.WriteString(text + "\n")
}

// answered adds an answer the person was shown, which was itself held to what was read, less the figures it was shown with although nothing held them.
func (e *evidence) answered(text string) {
	e.gives(text)
	refused := numbersIn(strings.Join(e.refused, "\n"))
	e.numbers = append(e.numbers, slices.DeleteFunc(numbersIn(text), func(n float64) bool { return slices.Contains(refused, n) })...)
	e.text.WriteString(text + "\n")
}

// looked adds what a lookup returned: the figures in it, less the digits of dates and ids, and how many things it lists.
func (e *evidence) looked(text string) {
	text = dataTagLine.ReplaceAllString(text, "")
	e.text.WriteString(text + "\n")
	dates := dateSpans(text)
	for _, f := range append(proseFigures(text), spelled(text)...) {
		if within(dates, f.digits) || partOfName(text, f) {
			continue
		}
		e.numbers = append(e.numbers, f.value, f.other)
	}
	lines := 0
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "- ") {
			lines++
		}
	}
	e.numbers = append(e.numbers, float64(lines))
	if i := strings.IndexAny(text, "[{"); i >= 0 {
		var v any
		if json.NewDecoder(strings.NewReader(text[i:])).Decode(&v) == nil {
			e.counted(v)
		}
	}
}

// counted adds the length of every list in a JSON answer and how many of its entries share a value, such as the runs that failed.
func (e *evidence) counted(v any) {
	switch v := v.(type) {
	case map[string]any:
		for _, x := range v {
			e.counted(x)
		}
	case []any:
		e.workable = e.workable || len(v) > 0
		e.numbers = append(e.numbers, float64(len(v)))
		same := map[string]int{}
		for _, x := range v {
			e.counted(x)
			if m, ok := x.(map[string]any); ok {
				for k, field := range m {
					switch field.(type) {
					case string, bool:
						same[fmt.Sprint(k, "\x00", field)]++
					}
				}
			}
		}
		for _, n := range same {
			e.numbers = append(e.numbers, float64(n))
		}
	}
}

// queried adds a query's result: every number in it, how many rows and different values it has, and, when it is whole, each column's total and the shares of it.
func (e *evidence) queried(text string) {
	text = strings.TrimSpace(dataTagLine.ReplaceAllString(text, ""))
	e.said(text)
	q, _ := readResult(text)
	e.tabled(q.columns, q.rows, q.whole)
}

func (e *evidence) tabled(columns []string, rows [][]string, whole bool) {
	e.numbers = append(e.numbers, float64(len(rows)))
	if whole {
		e.worked.add(len(columns), rows)
	}
	for c := range columns {
		var values []float64
		total, different := 0.0, map[string]bool{}
		for _, row := range rows {
			if c >= len(row) {
				continue
			}
			different[row[c]] = true
			if v, ok := cellNumber(row[c]); ok {
				values = append(values, v)
				total += v
			}
		}
		e.numbers = append(e.numbers, float64(len(different)))
		if !whole || len(values) < 2 {
			continue
		}
		e.numbers = append(e.numbers, total)
		if total != 0 {
			for _, v := range values {
				e.shares = append(e.shares, 100*v/total)
			}
		}
		if first := values[0]; first != 0 {
			e.shares = append(e.shares, 100*(values[len(values)-1]-first)/first)
		}
	}
}

var (
	fence      = regexp.MustCompile("(?s)```([^\\n`]*)\\n(.*?)(?:```|$)")
	inlineCode = regexp.MustCompile("`([^`\\n]*)`")
	linkTarget = regexp.MustCompile(`\]\([^)\s]*\)`)
	webAddress = regexp.MustCompile(`https?://[^\s<>()\[\]"'` + "`" + `*|]+`)
	// onlyFigure is inline code that is a figure and not code, as gpt-oss writes some of its answers.
	onlyFigure = regexp.MustCompile(`^[\s$£€¥]*-?\d[\d.,\x{00A0}\x{2009}\x{202F} ]*(?:%|[kKM]|[A-Z]{3})?\s*$`)
)

// figureText is an answer without its code, SQL and addresses, whose numbers are not figures it gives. A block in no language that holds no SQL may be a table of figures, so it stays.
func figureText(answer string) string {
	answer = fence.ReplaceAllStringFunc(answer, func(m string) string {
		parts := fence.FindStringSubmatch(m)
		if strings.TrimSpace(parts[1]) != "" || strings.Contains(strings.ToLower(parts[2]), "select") {
			return "\n"
		}
		return parts[2]
	})
	answer = inlineCode.ReplaceAllStringFunc(answer, func(m string) string {
		if code := strings.Trim(m, "`"); onlyFigure.MatchString(code) {
			return code
		}
		return " "
	})
	answer = webAddress.ReplaceAllString(linkTarget.ReplaceAllString(answer, "]"), " ")
	// Bold and italics stand between a figure and the words that say what it is
	return strings.NewReplacer("**", "", "__", "").Replace(answer)
}

const monthNames = `(?:Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|June?|July?|Aug(?:ust)?|Sept?(?:ember)?|Oct(?:ober)?|Nov(?:ember)?|Dec(?:ember)?)`

// dateText are dates and times as answers and results write them.
var dateText = regexp.MustCompile(strings.ReplaceAll(`\b\d{4}[-‑–]\d{2}(?:[-‑–]\d{2})?(?:[T ]\d{2}:\d{2}[\d:.]*)?(?:Z|[+-]\d{2}:?\d{2})?\b`+
	`|\b\d{1,2}/\d{1,2}/\d{2,4}\b|\b\d{1,2}:\d{2}(?::\d{2})?\b|\b\d{1,2}\s?(?:am|pm)\b`+
	`|\b\d{1,2}(?:st|nd|rd|th)?(?:\s?[–-]\s?\d{1,2}(?:st|nd|rd|th)?|\s(?:to|and)\s\d{1,2}(?:st|nd|rd|th)?)?(?:\sof)?\s`+monthNames+`\b(?:,?\s\d{4}\b)?`+
	`|\b`+monthNames+`\.?\s(?:\d{1,2}(?:st|nd|rd|th)?\b(?:\s?[–-]\s?\d{1,2}\b|\s(?:to|and)\s\d{1,2}\b)?(?:,?\s\d{4}\b)?|\d{4}\b)`, `\s`, `[\s\x{00A0}\x{2009}\x{202F}]`))

func dateSpans(text string) [][]int { return dateText.FindAllStringIndex(text, -1) }

func within(spans [][]int, at int) bool {
	return slices.ContainsFunc(spans, func(s []int) bool { return s[0] <= at && at < s[1] })
}

// partOfName reports whether a number's digits belong to a word, as in gpt-4, orders_2024, #42, 3rd or v1.2.
func partOfName(text string, f proseFigure) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:f.digits])
	if unicode.IsLetter(before) || strings.ContainsRune("_#@/\\", before) {
		return true
	}
	if text[f.digits] == '-' && unicode.IsLetter(before) {
		return true
	}
	if before == '-' || before == '.' {
		if r, _ := utf8.DecodeLastRuneInString(text[:f.digits-1]); unicode.IsLetter(r) {
			return true
		}
	}
	rest := text[f.end:]
	return strings.HasPrefix(rest, "_") || ordinalEnd.MatchString(rest)
}

var (
	ordinalEnd = regexp.MustCompile(`^(?:st|nd|rd|th|s|x|xx)\b`)
	// namedBefore are the words after which a number is a name or a place in an order.
	namedBefore = regexp.MustCompile(`(?i)(?:\b(?:version|v|release|port|ports|step|steps|page|option|section|line|rfc|http|status|code|error|sqlstate|week|phase|tls|oauth|sql|localhost)\s*|(?:localhost|\w\.[\w.-]+|\d):)$`)
	// windowBefore is a span or a cut the question or the query set, such as the last 30 days or the top 5.
	windowBefore = regexp.MustCompile(`(?i)\b(?:last|past|next|previous|first|top|bottom|latest|every|within)\s+$`)
	agoAfter     = regexp.MustCompile(`(?i)^\s*(?:seconds?|minutes?|hours?|days?|weeks?|months?|years?)\s+(?:ago|old|later|earlier)\b`)
	listMarker   = regexp.MustCompile(`(?m)^[\s>]*(?:\|\s*)?$`)
	markerAfter  = regexp.MustCompile(`^(?:[.)]\s|\s*\|)`)
	yearBefore   = regexp.MustCompile(`(?i)(?:\b(?:in|of|since|from|to|until|by|during|for|year|and|through|early|late|before|after|end)\s+|[(–/-]\s?)$`)
	yearsThing   = regexp.MustCompile(`^\s+(?:[a-z]+)`)
	notAThing    = regexp.MustCompile(`^\s+(?:and|to|or|was|were|is|are|had|has|the|with|so|but|than|through|until|as|at|on|by|in|compared|versus|vs|came|saw|that|which|it|there|we|only|alone|so far)\b`)
	roughBefore  = regexp.MustCompile(`(?i)(?:\b(?:about|around|roughly|nearly|almost|over|under|approximately|some|just|than|circa)\s+|[~≈]\s?)$`)
	// letterAfter is the end of a name such as 12A. A small letter may be a unit
	letterAfter = regexp.MustCompile(`^[A-Z]\b`)
	// runOfDays is what follows the first day of a run, as in Monday 14 to Sunday 20 December
	runOfDays    = regexp.MustCompile(`^\s*(?:to|and|until|-|–)\s*(?:\pL+day\s+)?\d{1,2}(?:st|nd|rd|th)?\s+` + monthNames + `\b`)
	percentAfter = regexp.MustCompile(`(?i)^\s?(?:%|per ?cent\b)`)
	unitAfter    = regexp.MustCompile(`^[\s\x{00A0}\x{202F}]?(kB|KB|MB|GB|TB|KiB|MiB|GiB|TiB|ms|milliseconds?|s|seconds?|min|minutes?|h|hours?|days?|weeks?)\b`)
	numberWord   = regexp.MustCompile(`(?i)\b(?:(twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety)(?:-(one|two|three|four|five|six|seven|eight|nine))?|(four|five|six|seven|eight|nine|ten|eleven|twelve|thirteen|fourteen|fifteen|sixteen|seventeen|eighteen|nineteen))\b`)
)

// plainSpaces is text with its no-break and thin spaces as plain ones, which \s does not match: gpt-oss writes one before a % or a unit.
func plainSpaces(text string) string {
	return strings.NewReplacer("\u00a0", " ", "\u2009", " ", "\u202f", " ").Replace(text)
}

// namesThing reports whether a number in an answer names something, such as a day, a version or a step, and is no figure to hold it to.
func namesThing(text string, f proseFigure, dates [][]int) bool {
	if f.money {
		return false
	}
	if within(dates, f.digits) || partOfName(text, f) {
		return true
	}
	before, after := plainSpaces(text[:f.start]), plainSpaces(text[f.end:])
	if letterAfter.MatchString(after) || runOfDays.MatchString(after) {
		return true
	}
	line := before[strings.LastIndex(before, "\n")+1:]
	switch {
	case listMarker.MatchString(line) && markerAfter.MatchString(after) && f.value < 100:
		return true
	case namedBefore.MatchString(line):
		return true
	case windowBefore.MatchString(line) && f.value <= 366, agoAfter.MatchString(after):
		return true
	}
	digits := text[f.digits:f.end]
	if len(digits) == 4 && f.value >= 1900 && f.value <= 2100 {
		counts := yearsThing.MatchString(after) && !notAThing.MatchString(after)
		return !counts && (yearBefore.MatchString(line) || !strings.HasPrefix(after, " "))
	}
	return false
}

// spelled are the numbers an answer writes in words, from four up: a smaller one is rarely a figure.
func spelled(text string) []proseFigure {
	units := strings.Fields("zero one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen")
	tens := strings.Fields("twenty thirty forty fifty sixty seventy eighty ninety")
	var out []proseFigure
	for _, m := range numberWord.FindAllStringSubmatchIndex(text, -1) {
		part := func(i int) string {
			if m[i] < 0 {
				return ""
			}
			return strings.ToLower(text[m[i]:m[i+1]])
		}
		v := 0
		if t := part(2); t != "" {
			v = 20 + 10*slices.Index(tens, t) + max(slices.Index(units, part(4)), 0)
		} else {
			v = slices.Index(units, part(6))
		}
		out = append(out, proseFigure{text: text[m[0]:m[1]], value: float64(v), other: float64(v), start: m[0], digits: m[0], end: m[1]})
	}
	return out
}

// lists reports whether an answer itself lists n things, in bullets, in a table or in the sentence after it names how many.
func lists(answer string, f proseFigure) bool {
	bullets, rows := 0, -2
	for line := range strings.Lines(answer) {
		switch line = strings.TrimSpace(line); {
		case strings.HasPrefix(line, "- "), strings.HasPrefix(line, "* "), strings.HasPrefix(line, "• "):
			bullets++
		case strings.HasPrefix(line, "|"):
			rows++
		}
	}
	rest, _, _ := strings.Cut(answer[f.end:], ".")
	parts := len(strings.FieldsFunc(strings.NewReplacer(" and ", ",", ", and ", ",", ";", ",").Replace(rest), func(r rune) bool { return r == ',' }))
	return f.value > 1 && (f.value == float64(bullets) || f.value == float64(rows) || parts > 1 && f.value == float64(parts))
}

// unitFactors are what a figure in one unit may have been read as in another: a size in bytes, or a time in a smaller or larger unit.
func unitFactors(unit string) []float64 {
	switch unit {
	case "kB", "KB", "KiB":
		return []float64{1e3, 1 << 10}
	case "MB", "MiB":
		return []float64{1e6, 1 << 20, 1e3, 1 << 10}
	case "GB", "GiB":
		return []float64{1e9, 1 << 30, 1e6, 1 << 20, 1e3, 1 << 10}
	case "TB", "TiB":
		return []float64{1e12, 1 << 40, 1e9, 1 << 30}
	case "":
		return nil
	}
	return []float64{1e3, 60, 24, 7, 3600, 1440, 86400, 6e4, 3.6e6, 1.0 / 1e3, 1.0 / 60, 1.0 / 24, 1.0 / 7, 1.0 / 3600, 1.0 / 86400}
}

// invented are the figures an answer gives that nothing read holds, in its order. strict holds it to every figure, where the question is about the data or a query was tried. A figure stands when it was read at the precision it is written to, when it counts what the answer lists, when it follows from a result (workings) or from two or three others in the answer that stand, and when it is excused. Money in a currency other than currencies, the cards' own, never stands, unless they name none.
func (e *evidence) invented(answer string, strict bool, currencies []string) []string {
	text := figureText(answer)
	dates := dateSpans(text)
	figures := proseFigures(text)
	if strict {
		figures = append(figures, spelled(text)...)
		slices.SortStableFunc(figures, func(a, b proseFigure) int { return a.start - b.start })
	}
	wrongCurrency := func(f proseFigure) bool {
		return f.currency != "" && len(currencies) > 0 && !slices.Contains(currencies, f.currency)
	}
	// own are the figures the answer gives that stand, and exact what those that were read were read as
	var own, exact []float64
	var open []proseFigure
	for _, f := range figures {
		if namesThing(text, f, dates) {
			continue
		}
		if roughBefore.MatchString(plainSpaces(text[:f.start])) {
			f.slack = max(f.slack, roundedTo(text[f.digits:f.end]))
		}
		if wrongCurrency(f) {
			open = append(open, f)
			continue
		}
		if v, ok := f.source(e.numbers); ok {
			own, exact = append(own, f.value), append(exact, v)
			continue
		}
		if f.percent(text) && (f.value == 0 || f.value == 100) {
			continue
		}
		if (strict || f.percent(text) || f.money || f.checked || f.value >= 1000) && !e.excused(text, f) {
			open = append(open, f)
		}
	}
	if len(open) == 0 {
		return nil
	}
	read := absolute(e.numbers)
	worked, shares := e.worked.all()
	worked = append(worked, read...)
	_, between := follows(exact, nil)
	shares = slices.Concat(shares, absolute(e.shares), absolute(between))
	stands := func(f proseFigure, numbers, percentages []float64) bool {
		// "3,570.44 less" stands for -3570.44
		f.value, f.other = math.Abs(f.value), math.Abs(f.other)
		if f.percent(text) {
			return f.grounded(percentages) || f.grounded(shares) || fraction(f).grounded(worked)
		}
		f.slack = max(f.slack, f.rounded(text[f.digits:f.end]))
		if f.grounded(numbers) || f.grounded(worked) || lists(text, f) {
			return true
		}
		m := unitAfter.FindStringSubmatch(plainSpaces(text[f.end:]))
		return m != nil && slices.ContainsFunc(unitFactors(m[1]), func(by float64) bool {
			in := f
			in.value, in.other, in.slack = f.value*by, f.value*by, f.slack*by
			return in.grounded(read)
		})
	}
	// What stands may in turn be what another figure was worked out from
	for more := true; more; {
		more = false
		numbers, percentages := follows(absolute(own), e.worked.parts)
		open = slices.DeleteFunc(open, func(f proseFigure) bool {
			if wrongCurrency(f) || !stands(f, numbers, percentages) {
				return false
			}
			own, more = append(own, f.value), true
			return true
		})
	}
	var out []string
	for _, f := range open {
		out = append(out, f.name(text))
	}
	return out
}

func absolute(values []float64) []float64 {
	out := make([]float64, len(values))
	for i, v := range values {
		out[i] = math.Abs(v)
	}
	return out
}

// fraction is a percentage as the fraction a query may give it as.
func fraction(f proseFigure) proseFigure {
	f.value, f.other, f.slack = f.value/100, f.value/100, f.slack/100
	return f
}

// onlyDigits is a figure without its sign, separators and currency.
func onlyDigits(figure string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, figure)
}

// roundedTo is how far a figure said to be rough may be from what it stands for: a unit of its last digit that is not zero.
func roundedTo(digits string) float64 {
	bare := onlyDigits(digits)
	zeros := len(bare) - len(strings.TrimRight(bare, "0"))
	if strings.Contains(digits, ".") || zeros == 0 {
		return 0
	}
	return math.Pow(10, float64(zeros))
}

// unknownAddresses are the web addresses an answer writes outside code whose host nothing read names, and those on this Marmot's own address that are no page or API of it: gpt-oss made up one for Airflow, and then a page of Marmot for it.
func (e *evidence) unknownAddresses(answer, own string) []string {
	answer = fence.ReplaceAllString(answer, "\n")
	read := strings.ToLower(e.text.String())
	var out []string
	for _, m := range webAddress.FindAllString(answer, -1) {
		m = strings.TrimRight(m, ".,;:!?")
		u, err := url.Parse(m)
		if err != nil || u.Host == "" || slices.Contains(out, m) {
			continue
		}
		// Marmot's own host is in much of what is read, so an address on it has to be real or read whole
		known := u.Host
		if o, err := url.Parse(own); err == nil && strings.EqualFold(o.Host, u.Host) {
			known = m
		}
		if _, ok := docsLink(m); ok || ownAddress(m, own) || strings.Contains(read, strings.ToLower(known)) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// ownAddress reports whether an address is this Marmot's own: the address itself, a page of it or its API.
func ownAddress(address, own string) bool {
	path, ok := strings.CutPrefix(strings.ToLower(address), strings.ToLower(own))
	return own != "" && ok && (path == "" || strings.HasPrefix(path, "/api/") || KnownPage(address[len(own):]))
}

// readSoFar is what a conversation has read before a turn: what the person wrote, what they were shown and what the model's history still holds of its lookups. What the model wrote and the person never saw is left out, and so is a figure they saw that nothing held, or one refused in one turn would pass in the next.
func readSoFar(msgs []*Message, chat pastResults) *evidence {
	e := &evidence{}
	for _, m := range msgs {
		var body struct {
			Text     string `json:"text"`
			Withheld string `json:"withheld"`
			Untraced string `json:"untraced"`
		}
		switch m.Role {
		case "user":
			if json.Unmarshal(m.Body, &body) == nil {
				e.said(body.Text)
				e.sources.WriteString(body.Text + "\n")
			}
		case "assistant":
			if json.Unmarshal(m.Body, &body) == nil && body.Withheld == "" {
				if body.Untraced != "" {
					e.refused = append(e.refused, strings.Split(body.Untraced, "\n")...)
				}
				e.answered(body.Text)
			}
		case "query":
			var card QueryCard
			// The model was never sent the result of one that was withheld
			if json.Unmarshal(m.Body, &card) == nil && !card.Withheld {
				// A unit a card kept was named by something then
				e.sources.WriteString(card.Unit + "\n")
				for _, row := range card.Rows {
					e.said(strings.Join(row, "\n"))
				}
				e.numbers = append(e.numbers, float64(card.RowCount))
				e.tabled(card.Columns, card.Rows, !card.Truncated && card.RowCount == len(card.Rows))
			}
		}
	}
	if chat != nil {
		chat.TrimResults(func(r llm.PastResult) (string, bool) {
			if r.Tool == "query_data" && !r.IsError {
				e.queried(r.Content)
				e.sources.WriteString(currencySources("", r.Content))
			} else {
				e.looked(r.Content)
				if r.Tool != toolDocs && r.Tool != toolDocsPage {
					e.sources.WriteString(r.Content + "\n")
				}
			}
			return "", false
		})
	}
	return e
}
