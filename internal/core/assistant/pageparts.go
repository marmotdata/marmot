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
			if card.Superseded {
				continue
			}
			if utf8.RuneCountInString(card.Statement) > maxMessageRunes {
				return nil, ErrStatementCut
			}
			a.Cards = append(a.Cards, card)
			a.At = m.CreatedAt
		}
	}
	if len(a.Cards) == 0 {
		return nil, ErrNoResults
	}
	a.Words = strings.Join(words, "\n\n")
	return a, nil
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
		// The words were written from the figures as chat shows them, never from 3.174e+07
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
				e.said(figureAs(cell, scales[i], d.money(name, cell)))
			}
		}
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
