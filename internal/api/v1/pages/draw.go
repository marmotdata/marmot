package pages

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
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

// Changed gives the figure a result led with before, when it leads with another now.
func (Reader) Changed(before, now datapage.Result) (string, bool) {
	a, b := cardOf(before, time.Time{}), cardOf(now, time.Time{})
	was, wasShown, had := a.Headline()
	_, shown, has := b.Headline()
	return was, had && has && (a.Chart == nil) == (b.Chart == nil) && slices.Equal(a.Columns, b.Columns) && wasShown != shown
}

// Catalog reads what the catalogue says of the tables a page's statements read.
type Catalog struct{ Assets sensitivity.Lookup }

// identifiers are the names in a statement, quoted or not.
var identifiers = regexp.MustCompile("[\\p{L}_][\\p{L}\\p{N}_$]*|\"[^\"]+\"|`[^`]+`")

// Said is the columns of the tables that the statement or its result names, each behind its table and in lower case, the labels on the tables and on the columns it reads, and what it picks its rows by.
func (u Catalog) Said(ctx context.Context, statement string, columns, tables []string) (datapage.Said, error) {
	named := map[string]bool{}
	for _, name := range append(identifiers.FindAllString(statement, -1), columns...) {
		named[strings.ToLower(strings.Trim(name, "\"`"))] = true
	}
	found := map[string]bool{}
	var labels []datapage.Label
	var read []sensitivity.Asset
	for _, mrn := range tables {
		a, err := u.Assets.Asset(ctx, mrn)
		if err != nil {
			return datapage.Said{}, err
		}
		if a == nil {
			continue
		}
		read = append(read, *a)
		for _, c := range a.Columns {
			name := strings.ToLower(c.Name)
			if named[name] || fieldNamed(name, a.Columns, named) {
				found[mrn+" "+name] = true
			}
		}
		for _, tag := range a.Tags {
			labels = append(labels, datapage.Label{On: a.Name, Name: tag})
		}
		for _, term := range a.Terms {
			labels = append(labels, datapage.Label{On: a.Name, Name: term, Term: true})
		}
		for _, c := range sensitivity.ColumnsRead(*a, statement, columns) {
			for _, label := range c.Labels {
				// The catalogue gives a column's tags and terms together
				labels = append(labels, datapage.Label{On: a.Name + "." + c.Name, Name: label, Term: true})
			}
		}
	}
	return datapage.Said{Listed: slices.Sorted(maps.Keys(found)), Labels: labels, PickedBy: sensitivity.PickedBy(statement, read)}, nil
}

// fieldNamed reports whether a statement reads a field inside another: it names the field by its parts, or names what holds it and none of the fields in there, which reads them all.
func fieldNamed(name string, columns []sensitivity.Column, named map[string]bool) bool {
	dot := strings.LastIndex(name, ".")
	if dot < 0 {
		return false
	}
	all := func(name string) bool {
		return !slices.ContainsFunc(strings.Split(name, "."), func(part string) bool { return !named[strings.TrimSuffix(part, "[]")] })
	}
	within := name[:dot+1]
	return all(name) || all(name[:dot]) && !slices.ContainsFunc(columns, func(c sensitivity.Column) bool {
		other := strings.ToLower(c.Name)
		return strings.HasPrefix(other, within) && all(other)
	})
}

// Units is the unit of each column of a statement's result, or nil when the catalogue states none.
func (u Catalog) Units(ctx context.Context, statement string, columns, tables []string) []string {
	read := make([][]assistant.StatedColumn, 0, len(tables))
	for _, mrn := range tables {
		a, err := u.Assets.Asset(ctx, mrn)
		if err != nil {
			log.Warn().Err(err).Str("asset", mrn).Msg("Could not read the units of a page's figures")
			return nil
		}
		if a == nil {
			// What it calls its columns is not known, so nor is whose column a name is
			if len(tables) > 1 {
				return nil
			}
			continue
		}
		var stated []assistant.StatedColumn
		for _, c := range append(slices.Clone(a.Columns), a.Marked...) {
			at := slices.IndexFunc(stated, func(s assistant.StatedColumn) bool { return strings.EqualFold(s.Name, c.Name) })
			if at < 0 {
				stated = append(stated, assistant.StatedColumn{Name: c.Name, Description: c.Description})
			} else if c.Description != "" {
				// A person's words stand beside the source's, and two that differ state nothing
				stated[at].Description += "\n" + c.Description
			}
		}
		read = append(read, stated)
	}
	units := assistant.ColumnUnits(statement, columns, read)
	if !slices.ContainsFunc(units, func(unit string) bool { return unit != "" }) {
		return nil
	}
	return units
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
	if r.Truncated && strings.HasPrefix(shown.Basis, "Covers every row") {
		// Read from the statement, which does not know that the page kept only the first rows
		shown.Basis = ""
	}
	return assistant.PageCard(shown, columns, r.Rows, r.Truncated, at)
}

// draftOf is the page an answer starts: its question as the title, then its words and its results in the order it shows them.
func draftOf(a *assistant.PageAnswer) datapage.Draft {
	d := datapage.Draft{Title: llm.RedactMessage(a.Question), MadeFrom: a.QuestionID, Asked: a.Question, Words: a.Words, WrittenFor: a.At, Holds: a.Holds}
	if short := []rune(safetext.Line(d.Title)); len(short) > maxTitle {
		d.Title = string(short[:maxTitle-1]) + "…"
	}
	for _, c := range a.Cards {
		q := datapage.Query{Source: c.Source, Statement: c.Statement, Format: c.Format, Unit: c.Unit, Basis: c.Basis, Extra: c.Superseded, Named: c.Columns}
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
			if r.Unread() {
				whole = false
				continue
			}
			s, all := assistant.SameAsCard(a.Cards[i], cardOf(r, a.At))
			same, whole = s, whole && all
		}
		return same, whole
	}
	return d
}

// drawn is a page with its results beside the parts that show them, as whoever looks may see it.
func drawn(p *datapage.View) Page {
	out := Page{Mine: p.Mine, Owner: p.Owner, Shared: p.Shared, ID: p.ID, Title: p.Title, Version: p.Version, TakenAt: p.TakenAt, CanUndo: p.CanUndo, Parts: make([]Part, 0, len(p.Parts))}
	for _, part := range p.Parts {
		// That words are hidden is for the owner to put right, and nothing to anyone else
		if part.Hidden && !p.Mine {
			continue
		}
		d := Part{Kind: part.Kind, Text: part.Text, Stale: part.Stale, Hidden: part.Hidden}
		if part.Kind == datapage.KindResult {
			r := p.Results[part.Result]
			if p.Mine {
				d.Failed = r.Failed
			}
			if r.Unread() {
				// That it is missing is for the owner to put right too
				if !p.Mine {
					continue
				}
				d.Missing = &Missing{Source: r.Source, Columns: make([]string, 0, len(r.Columns))}
				for _, c := range r.Columns {
					d.Missing.Columns = append(d.Missing.Columns, c.Name)
				}
				out.Parts = append(out.Parts, d)
				continue
			}
			at := p.ReadAt(r)
			if at.Before(p.TakenAt) {
				d.ReadAt = &at
			}
			d.Result, d.Units = assistant.WithUnits(cardOf(r, at), r.Units)
			if part.Unit != nil {
				if p.Mine {
					d.Format = &d.Result.Format
				}
				d.Result, d.Units = assistant.WithOwnUnit(d.Result, d.Units, *part.Unit)
			}
			d.Was = r.Was
			// What it covers stays, or its figures would say more than is so
			if !p.MayQuery {
				d.Result.Statement = ""
			}
		} else if at := p.WrittenFor(part); at.Before(p.TakenAt) {
			d.WrittenFor = &at
		}
		out.Parts = append(out.Parts, d)
	}
	return out
}
