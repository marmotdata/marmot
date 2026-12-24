package pages

import (
	"time"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/safetext"
)

// maxTitle is how much of a question becomes a page's title.
const maxTitle = 120

// Reader reads a page's results with the code that reads them for chat answers.
type Reader struct{}

// Unheld gives the figures in a text that neither results nor what the person asked hold.
func (Reader) Unheld(text, asked string, results []datapage.Result) []string {
	cards := make([]*assistant.QueryCard, 0, len(results))
	for _, r := range results {
		// A period that is over or not changes only which points a line draws
		cards = append(cards, cardOf(r, time.Time{}))
	}
	return assistant.UnheldFigures(text, asked, cards)
}

// Again is a query about to run again, without what was said of its earlier rows.
func (Reader) Again(q datapage.Query) datapage.Query {
	q.Basis = assistant.BasisAgain(q.Basis)
	return q
}

// cardOf is a result as an answer in chat would show it, with all of its rows.
func cardOf(r datapage.Result, at time.Time) *assistant.QueryCard {
	shown := assistant.QueryCard{Source: r.Source, Statement: r.Statement, Format: r.Format, Unit: r.Unit, Basis: r.Basis}
	if c := r.Chart; c != nil {
		shown.Chart = &assistant.Chart{Kind: c.Kind, X: c.X, Y: c.Y, Series: c.Series}
	}
	columns := make([]string, 0, len(r.Columns))
	for _, c := range r.Columns {
		columns = append(columns, c.Name)
	}
	return assistant.PageCard(shown, columns, r.Rows, r.Truncated, at)
}

// draftOf is the page an answer starts: its question as the title, then its words and its results in the order it shows them.
func draftOf(a *assistant.PageAnswer) datapage.Draft {
	d := datapage.Draft{Title: a.Question, MadeFrom: a.QuestionID, Asked: a.Question, Words: a.Words, WrittenFor: a.At, Holds: a.Holds}
	if short := []rune(safetext.Line(d.Title)); len(short) > maxTitle {
		d.Title = string(short[:maxTitle-1]) + "…"
	}
	for _, c := range a.Cards {
		q := datapage.Query{Source: c.Source, Statement: c.Statement, Format: c.Format, Unit: c.Unit, Basis: c.Basis}
		if c.Chart != nil {
			q.Chart = &datapage.Chart{Kind: c.Chart.Kind, X: c.Chart.X, Y: c.Chart.Y, Series: c.Chart.Series}
		}
		d.Queries = append(d.Queries, q)
	}
	d.Same = func(results []datapage.Result) (same, whole bool) {
		same, whole = len(results) == len(a.Cards), true
		for i, r := range results {
			if !same {
				break
			}
			s, all := assistant.SameAsCard(a.Cards[i], cardOf(r, a.At))
			same, whole = s, whole && all
		}
		return same, whole
	}
	return d
}

// drawn is a page with its results beside the parts that show them.
func drawn(p *datapage.Page) Page {
	out := Page{ID: p.ID, Title: p.Title, Version: p.Version, TakenAt: p.TakenAt, CanUndo: p.CanUndo, Parts: make([]Part, 0, len(p.Parts))}
	for _, part := range p.Parts {
		d := Part{Kind: part.Kind, Text: part.Text, Stale: part.Stale, Hidden: part.Hidden}
		if part.Kind == datapage.KindResult {
			d.Result = cardOf(p.Results[part.Result], p.TakenAt)
		} else if part.WrittenFor.Before(p.TakenAt) {
			d.WrittenFor = &part.WrittenFor
		}
		out.Parts = append(out.Parts, d)
	}
	return out
}
