package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if c := shown.Chart; c != nil {
		in["chart"] = chartHint{Kind: c.Kind, X: c.X, Y: c.Y, Series: c.Series}
	}
	raw, _ := json.Marshal(in) //nolint:errchkjson // plain strings
	card.Chart = cardChart(raw, q, at)
	return card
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
	first := &queryResult{columns: now.Columns, rows: now.Rows, count: now.RowCount, truncated: now.Truncated}
	again := first.card(now.Source, now.Statement)
	same = card.RowCount == now.RowCount && card.Truncated == now.Truncated && slices.Equal(card.Columns, again.Columns) && slices.EqualFunc(card.Rows, again.Rows, slices.Equal[[]string])
	whole = card.RowCount == len(card.Rows)
	if card.Chart != nil {
		same = same && reflect.DeepEqual(card.Chart, now.Chart)
		whole = whole || card.Chart.Other == nil && card.Chart.Partial == "" && len(card.Chart.Rows) == card.RowCount && len(card.Columns) == len(card.Chart.Rows[0])
	}
	return same, whole && !card.Truncated
}

// UnheldFigures are the figures in words that nothing on cards holds or gives by simple arithmetic, as an answer in chat is held to what it read.
func UnheldFigures(words string, cards []*QueryCard) []string {
	e := &evidence{}
	for _, c := range cards {
		// A bound the query names, such as orders over 500, is no figure of its result and still true
		e.said(c.Statement)
		for _, row := range c.Rows {
			e.said(strings.Join(row, "\n"))
		}
		e.numbers = append(e.numbers, float64(c.RowCount))
		e.tabled(c.Columns, c.Rows, !c.Truncated)
		if c.Chart != nil && c.Chart.Other != nil {
			e.numbers = append(e.numbers, float64(c.Chart.Other.Count))
			if v, err := strconv.ParseFloat(c.Chart.Other.Value, 64); err == nil {
				e.numbers = append(e.numbers, v)
			}
		}
	}
	return e.invented(words, true, nil)
}

// laterSentence starts each sentence of a basis after its first (basis).
var laterSentence = regexp.MustCompile(` (?:Rows with no value in|The column \S+ never holds) `)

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
