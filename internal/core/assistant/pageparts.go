package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// A person can turn an answer into a page (internal/core/datapage). A page keeps every row, where a card keeps a few, so its queries run once more, and what an answer's card shows of a result is worked out here from the page's rows in the same way.

var (
	// ErrNoResults means an answer rests on no query, so there is nothing to make a page from.
	ErrNoResults = errors.New("the answer has no results to make a page from")
	// ErrStatementCut means one of an answer's queries is longer than its card keeps, so it cannot be run again.
	ErrStatementCut = errors.New("one of the answer's queries is too long to run again")
)

// PageAnswer is an answer as a page starts from it.
type PageAnswer struct {
	// QuestionID is the message that asked, by which one answer is told from another.
	QuestionID int64
	Question   string
	// Words are what Marmot answered, in Markdown.
	Words string
	At    time.Time
	// Cards are the results the answer rests on, in the order it shows them.
	Cards []*QueryCard
	// Holds is what the conversation has read.
	Holds sensitivity.Held
}

// PageAnswer returns the answer a message of the person's conversation belongs to. Messages carry no turn, so an answer is all that stands between two questions.
func (s *Service) PageAnswer(ctx context.Context, userID, conversationID string, messageID int64) (*PageAnswer, error) {
	c, err := s.store.conversation(ctx, userID, conversationID)
	if err != nil {
		return nil, err
	}
	msgs, err := s.store.messages(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(msgs, func(m *Message) bool { return m.ID == messageID })
	if at < 0 {
		return nil, ErrNotFound
	}
	first := at
	for first > 0 && msgs[first].Role != "user" {
		first--
	}
	if msgs[first].Role != "user" {
		return nil, ErrNotFound
	}
	a := &PageAnswer{QuestionID: msgs[first].ID}
	if a.Holds, err = s.store.holds(ctx, c.ID); err != nil {
		return nil, err
	}
	var asked struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(msgs[first].Body, &asked); err != nil {
		return nil, fmt.Errorf("reading a question: %w", err)
	}
	a.Question = oneLine(asked.Text)
	var words []string
	var cards []*QueryCard
	ran := map[*QueryCard]time.Time{}
	for _, m := range msgs[first+1:] {
		if m.Role == "user" {
			break
		}
		switch m.Role {
		case "assistant":
			var body map[string]string
			if err := json.Unmarshal(m.Body, &body); err != nil {
				return nil, fmt.Errorf("reading an answer: %w", err)
			}
			if text := strings.TrimSpace(body["text"]); text != "" && body[withheldKey] == "" {
				words = append(words, text)
			}
		case "query":
			card := &QueryCard{}
			if err := json.Unmarshal(m.Body, card); err != nil {
				return nil, fmt.Errorf("reading a query's card: %w", err)
			}
			if !card.Superseded && utf8.RuneCountInString(card.Statement) > maxMessageRunes {
				return nil, ErrStatementCut
			}
			cards = append(cards, card)
			ran[card] = m.CreatedAt
		}
	}
	a.Words = strings.Join(words, "\n\n")
	a.Cards = pageCards(cards, a.Words, a.Question)
	if len(a.Cards) == 0 {
		return nil, ErrNoResults
	}
	a.At = ran[a.Cards[len(a.Cards)-1]]
	return a, nil
}

// maxPageCards is how many results a page holds (internal/core/datapage).
const maxPageCards = 8

// pageCards are the cards of an answer that its page shows, in the order the answer has them: those the chat shows, and of those it folds the ones holding a figure of the words that nothing else on the page does. The chat folds a query whose figures are all small whole numbers, which may stand for anything, but a page that says 88 parcels are late has to show where 88 is from.
func pageCards(cards []*QueryCard, words, asked string) []*QueryCard {
	on := map[*QueryCard]bool{}
	var shown, folded []*QueryCard
	n := 0
	for _, c := range cards {
		if !c.Superseded {
			on[c] = true
			n++
			shown = append(shown, withDrawn(c)...)
		} else if utf8.RuneCountInString(c.Statement) <= maxMessageRunes {
			folded = append(folded, c)
		}
	}
	if n == 0 {
		return nil
	}
	text := figureText(words)
	dates := dateSpans(text)
	figures := slices.DeleteFunc(append(proseFigures(text), spelled(text)...), func(f proseFigure) bool { return namesThing(text, f, dates) })
	for ; n < maxPageCards; n++ {
		// UnheldFigures is lenient, as it blames an answer: the 24 of a date and the digits of an id hold a figure there. Here one is missing until a result gives it, or the person or a condition did
		told := numbersIn(asked)
		for _, c := range shown {
			told = append(append(told, float64(c.RowCount)), resultFigures(c)...)
			told = append(told, numbersIn(dateText.ReplaceAllString(rowBound.ReplaceAllString(c.Statement, " "), " "))...)
		}
		open := UnheldFigures(words, asked, shown)
		// The one that holds most of what is missing, the later on a tie
		var best *QueryCard
		most := 1
		for _, c := range folded {
			if on[c] {
				continue
			}
			read, held := resultFigures(c), map[string]bool{}
			for _, f := range figures {
				// How many rows a query has is often some small figure by chance, so it needs one that is missing by both
				name := f.name(text)
				if !f.gives(text, told) && (f.gives(text, read) || slices.Contains(open, name) && f.gives(text, []float64{float64(c.RowCount)})) {
					held[name] = true
				}
			}
			if len(held) >= most {
				best, most = c, len(held)
			}
		}
		if best == nil {
			break
		}
		on[best] = true
		shown = append(shown, withDrawn(best)...)
	}
	return slices.DeleteFunc(slices.Clone(cards), func(c *QueryCard) bool { return !on[c] })
}

// withDrawn is a card and, as it keeps only its first rows, one of the rows its chart draws.
func withDrawn(c *QueryCard) []*QueryCard {
	if c.Chart == nil || len(c.Chart.Rows) == 0 {
		return []*QueryCard{c}
	}
	columns := []string{c.Chart.X, c.Chart.Y}
	if len(c.Chart.Rows[0]) > 2 {
		columns = []string{c.Chart.X, c.Chart.Series, c.Chart.Y}
	}
	return []*QueryCard{c, {Columns: columns, Rows: c.Chart.Rows, RowCount: c.RowCount, Truncated: c.Truncated, Format: c.Format, Unit: c.Unit, Chart: &Chart{Y: c.Chart.Y}}}
}

// idName is a column whose numbers tell one thing from the next and count nothing.
var idName = regexp.MustCompile(`(?i)(?:^|_)(?:id|key|code|cd|no|nr|number)$`)

// resultFigures are the figures a result itself gives: its numbers but for ids, and what its chart and columns add up to.
func resultFigures(card *QueryCard) []float64 {
	out := drawnTotals(card.Chart)
	for _, c := range withDrawn(card) {
		totals := map[int]float64{}
		c.eachFigure(func(i int, text string) {
			if v, ok := cellNumber(text); ok && (i >= len(c.Columns) || !idName.MatchString(c.Columns[i])) {
				out = append(out, v)
				totals[i] += v
			}
		})
		if !c.Truncated && len(c.Rows) == c.RowCount {
			for _, v := range totals {
				out = append(out, v)
			}
		}
	}
	return absolute(out)
}

// eachFigure gives each cell with its column's place, as the words were written from it: as chat shows it, never as 3.174e+07.
func (c *QueryCard) eachFigure(give func(column int, text string)) {
	scales := map[int]float64{}
	for _, row := range c.Rows {
		for i, cell := range row {
			if v, ok := cellNumber(cell); ok {
				scales[i] = max(scales[i], math.Abs(v))
			}
		}
	}
	d := c.display()
	for _, row := range c.Rows {
		for i, cell := range row {
			name := ""
			if i < len(c.Columns) {
				name = c.Columns[i]
			}
			give(i, figureAs(cell, scales[i], d.money(name, cell)))
		}
	}
}

// gives reports whether one of the figures read is the one f stands for in text, a percentage as itself or as a fraction.
func (f proseFigure) gives(text string, read []float64) bool {
	f.value, f.other = math.Abs(f.value), math.Abs(f.other)
	if roughBefore.MatchString(plainSpaces(text[:f.start])) {
		f.slack = max(f.slack, roundedTo(text[f.digits:f.end]))
	}
	f.slack = max(f.slack, f.rounded(text[f.digits:f.end]))
	return f.grounded(read) || f.percent(text) && fraction(f).grounded(read)
}

// holds is what a conversation holds, as its last turn left it.
func (s *store) holds(ctx context.Context, conversationID string) (sensitivity.Held, error) {
	var h sensitivity.Held
	if err := s.db.QueryRow(ctx, `SELECT held_class, held_why FROM assistant_conversations WHERE id::text = $1`, conversationID).Scan(&h.Class, &h.Why); err != nil {
		return h, fmt.Errorf("reading what a conversation holds: %w", err)
	}
	h.Class = h.Class.Known()
	return h, nil
}

// PageCard is shown, a card with the source, statement, format, unit, chart and basis an answer gave it, over the rows of a page read at at: the same card, but with every row and with the chart they call for now.
func PageCard(shown QueryCard, columns []string, rows [][]string, truncated bool, at time.Time) *QueryCard {
	q := pageRows(columns, rows, truncated)
	card := &QueryCard{
		Source: shown.Source, Statement: shown.Statement, Columns: q.columns, Rows: q.rows, RowCount: q.count, Truncated: truncated,
		Format: shown.Format, Unit: shown.Unit, Basis: shown.Basis,
	}
	in := map[string]any{"format": shown.Format, "unit": shown.Unit}
	if c := shown.Chart; c != nil && !namedTwice(columns, c.X, c.Y, c.Series) {
		in["chart"] = chartHint{Kind: c.Kind, X: c.X, Y: c.Y, Series: c.Series}
	}
	raw, _ := json.Marshal(in) //nolint:errchkjson // plain strings
	card.Chart = cardChart(raw, q, at)
	card.Chart.ofPart(shown.Statement, q.count, truncated)
	if strings.HasPrefix(card.Basis, "Covers every row") && (truncated || cutsRows(shown.Statement, q.count)) {
		card.Basis = ""
	}
	return card
}

// namedTwice reports whether two columns share one of names, so that a chart kept by its columns' names does not say which it drew.
func namedTwice(columns []string, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		first := slices.Index(columns, name)
		return first >= 0 && slices.Contains(columns[first+1:], name)
	})
}

func pageRows(columns []string, rows [][]string, truncated bool) *queryResult {
	q := &queryResult{columns: columns, rows: make([][]string, len(rows)), count: len(rows), truncated: truncated, whole: !truncated}
	// wholeDays writes over the rows
	for i, row := range rows {
		q.rows[i] = slices.Clone(row)
	}
	q.wholeDays()
	return q
}

// SameAsCard reports whether now, the card of a query that ran again, shows what card did, and whether card shows all of its result: a card keeps the first rows and those its chart draws.
func SameAsCard(card, now *QueryCard) (same, whole bool) {
	rows, truncated := now.Rows, now.Truncated
	// The model may have asked for fewer rows than a page keeps
	if card.Truncated && len(rows) > card.RowCount {
		rows, truncated = rows[:card.RowCount], true
	}
	// A period that was not over when the query ran may be over by the time the answer was saved
	at := time.Time{}
	if card.Chart != nil && card.Chart.Partial != "" {
		at, _ = chartTime(card.Chart.Partial)
	}
	again := PageCard(*card, now.Columns, rows, truncated, at)
	if card.Chart != nil && again.Chart != nil {
		// An older card doesn't say so, and may draw its rows as parts of a whole
		if again.Chart.Cut && !card.Chart.Cut && card.Chart.Kind == ChartStacked && again.Chart.Kind == ChartBar {
			again.Chart.Kind = ChartStacked
		}
		again.Chart.Cut = card.Chart.Cut
		// An older card folded the last of a top ten into one bar
		if c := again.Chart; card.Chart.Other != nil && c.Other == nil && c.Kind == ChartBar && len(c.Rows) > foldAfter {
			values := make([]float64, len(c.Rows))
			for i, row := range c.Rows {
				values[i], _ = cellNumber(row[1])
			}
			c.fold(sumOf(values), sumOf(values[foldAfter:]))
		}
	}
	first := (&queryResult{columns: again.Columns, rows: again.Rows}).card("", "")
	same = card.RowCount == again.RowCount && card.Truncated == truncated && slices.Equal(card.Columns, first.Columns) && slices.EqualFunc(card.Rows, first.Rows, slices.Equal[[]string]) && (card.Chart == nil || reflect.DeepEqual(card.Chart, again.Chart))
	whole, longest := card.RowCount == len(card.Rows), cardCell
	if c := card.Chart; !whole && c != nil {
		whole, longest = c.Other == nil && c.Partial == "" && len(c.Rows) == card.RowCount && len(card.Columns) == len(c.Rows[0]), chartLabel
	}
	cut := len(now.Columns) > cardColumns || slices.ContainsFunc(rows, func(row []string) bool {
		return slices.ContainsFunc(row, func(cell string) bool { return utf8.RuneCountInString(cell) > longest })
	})
	return same, whole && !cut && !card.Truncated
}

// rowBound is how many rows a statement asks for, which no result's figure is to be taken from.
var rowBound = regexp.MustCompile(`(?i)\b(?:limit|offset|top|fetch\s+(?:first|next))\s*\(?\s*\d+`)

// UnheldFigures are the figures in words that nothing on cards holds or gives by simple arithmetic, as an answer in chat is held to what it read. asked is what the person asked, whose figures are their own, such as a target.
func UnheldFigures(words, asked string, cards []*QueryCard) []string {
	e := &evidence{year: time.Now().Year()}
	e.said(asked)
	for _, c := range cards {
		// A bound the query names, such as orders over 500, is no figure of its result and still true
		e.said(dateText.ReplaceAllString(rowBound.ReplaceAllString(c.Statement, " "), " "))
		c.eachFigure(func(_ int, text string) { e.said(text) })
		e.numbers = append(e.numbers, float64(c.RowCount))
		e.tabled(c.Columns, c.Rows, !c.Truncated)
		e.numbers = append(e.numbers, drawnTotals(c.Chart)...)
	}
	return e.invented(words, true, nil)
}

// drawnTotals are the figures a chart gives beside its result's own: what it folded, and the total over time of each series, which the model is told to cite, with and without a last period that was not over.
func drawnTotals(c *Chart) []float64 {
	if c == nil {
		return nil
	}
	var out []float64
	if c.Other != nil {
		out = append(out, float64(c.Other.Count))
		if v, err := strconv.ParseFloat(c.Other.Value, 64); err == nil {
			out = append(out, v)
		}
	}
	if c.Kind != ChartLine && c.Kind != ChartMultiples {
		return out
	}
	total, last := map[string]float64{}, map[string]float64{}
	for _, row := range c.Rows {
		series := strings.Join(row[1:len(row)-1], "")
		v, _ := cellNumber(row[len(row)-1])
		total[series], last[series] = total[series]+v, v
	}
	for series, sum := range total {
		out = append(out, sum, sum-last[series])
	}
	return out
}

// laterSentence starts each sentence of a basis after its first (basis).
var laterSentence = regexp.MustCompile(` (?:Rows with no value in|The column .+? never holds) `)

// BasisAgain is what a query covers when it runs again: its basis without the sentences on what a column never held, which were read from its values and not from the statement.
func BasisAgain(basis string) string {
	starts := laterSentence.FindAllStringIndex(basis, -1)
	if len(starts) == 0 {
		return basis
	}
	out := basis[:starts[0][0]]
	for i, at := range starts {
		end := len(basis)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		if sentence := basis[at[0]:end]; strings.HasPrefix(sentence, " Rows") {
			out += sentence
		}
	}
	return out
}
