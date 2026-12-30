package tablefacts

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// That sums agree proves that rows are there twice only for figures that add up. A temperature, a rate or a rank agrees too where one row is a copy or an average of others, and a column called value says nothing of which it is. So a Repeat is a fact only where something says that one of its figures adds up: its name, its unit, its description or a person. Any other is a guess, which a person sees on the table's page and no model is told.

var (
	// vague are those of amounts that a figure of any kind may be called or counted by.
	vague = strings.Fields(`per a amount unit num number n capacity in to age since rate ratio`)
	// additive are words of what is counted or measured in parts of a whole, beside amounts.
	additive = append(slices.DeleteFunc(slices.Clone(amounts), func(w string) bool { return slices.Contains(vague, w) || slices.Contains(neverSummed, w) }),
		strings.Fields(`kwh wh joules mj gj tj tonnage weight mass kgs grams lb lbs oz litre litres liter liters gallons barrels bbl hour day minute minutes mins second seconds secs hrs duration distance km miles
			money sales turnover profit loss earnings spend spent expense budget paid payment tax vat salary wages gmv refund discount deposit gdp jpy chf cad aud sek nok dkk pln czk inr cny brl euro
			population people production consumption generation demand supply stock inventory energy electricity traffic headcount bytes kb mb gb tb pcs piece hectare acre ha sqm`)...)
	// vaguePlurals end in an s and don't say what they are of.
	vaguePlurals = strings.Fields(`values vals figures amounts numbers nums measures measurements metrics observations results readings estimates statistics stats data levels degrees temperatures scores points grades series means ages ranks heights lengths widths depths speeds sizes limits thresholds targets coefficients factors margins yields positions celsius units`)
	// numberOf begins what counts something, and unitGiven is a unit in a description, as in "Revenue, in EUR".
	numberOf  = regexp.MustCompile(`(?i)^\W*(?:the )?(?:total |annual |monthly |daily )?(?:number|count|quantity|volume|sum|total) of\b`)
	unitGiven = regexp.MustCompile(`(?i)(?:\bin |\(|unit:? *)(?:thousands? of |millions? of |thousand |million )?(\p{L}+)\b`)
	unitWords = strings.Fields(`unit uom currency ccy`)
)

// countsSomething reports whether the words of a name say that what it holds adds up: a word of a quantity, a number of something, or the plural of what is counted.
func countsSomething(words []string) bool {
	words = slices.DeleteFunc(slices.Clone(words), func(w string) bool { return strings.Trim(w, "0123456789") == "" })
	if len(words) == 0 {
		return false
	}
	if len(words) > 1 && slices.Contains([]string{"n", "num", "number", "no", "nr"}, words[0]) || slices.ContainsFunc(words, func(w string) bool { return slices.Contains(additive, w) }) {
		return true
	}
	last := words[len(words)-1]
	return len(last) > 3 && strings.HasSuffix(last, "s") && !strings.HasSuffix(last, "ss") && !strings.HasSuffix(last, "us") && !strings.HasSuffix(last, "is") && !slices.Contains(vaguePlurals, last)
}

// addsUp reports whether the name of a column or what is said of it tells that its figures add up.
func (t *table) addsUp(c asset.SchemaColumn) bool {
	if t.rated(c) {
		return false
	}
	return countsSomething(sensitivity.Words(c.Name)) || slices.ContainsFunc(t.said(c), func(d string) bool {
		if numberOf.MatchString(d) || slices.ContainsFunc(unitGiven.FindAllStringSubmatch(d, -1), func(m []string) bool { return slices.Contains(additive, strings.ToLower(m[1])) }) {
			return true
		}
		head := strings.TrimSpace(d)
		if at := headOf.FindStringIndex(head); at != nil {
			head = head[:at[0]]
		}
		return countsSomething(sensitivity.Words(head))
	})
}

// byUnit are the figures of a table whose unit stands in a column of its own that holds only units that add up. A bare unit or currency is about the one figure the table has.
func (t *table) byUnit(columns []asset.SchemaColumn, valuesOf func(column string) []Value) map[string]bool {
	out := map[string]bool{}
	var figures []asset.SchemaColumn
	for _, u := range columns {
		words := sensitivity.Words(u.Name)
		if len(words) == 0 || !slices.Contains(unitWords, words[len(words)-1]) {
			continue
		}
		values := valuesOf(u.Name)
		if len(values) == 0 || slices.ContainsFunc(values, func(v Value) bool {
			return saysRate.MatchString(v.Value) || strings.Contains(v.Value, "/") || words[len(words)-1] != "currency" && words[len(words)-1] != "ccy" && !countsSomething(sensitivity.Words(v.Value))
		}) {
			continue
		}
		if figures == nil {
			figures = summable(columns, Table{}, t)
		}
		of := strings.Join(words[:len(words)-1], " ")
		for _, c := range figures {
			if strings.Join(sensitivity.Words(c.Name), " ") == of || of == "" && len(figures) == 1 {
				out[c.Name] = true
			}
		}
	}
	return out
}

// Confirmed is who said that a guess is right, and when.
type Confirmed struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
} // @name RepeatConfirmed

// rightID is the source of the row that keeps a person's word that a line is right. It is stored as a refusal is, so that it outlives counts and pipelines and moves with its table just the same.
func rightID(id string) string { return "right:" + id }

// confirmed is who said that a repeat is right, as long as one of the figures they saw is still in it and of the type it was.
func (list refusals) confirmed(p Repeat, column string, columns []asset.SchemaColumn) *Confirmed {
	i := slices.IndexFunc(list, func(f refusal) bool { return f.Right && f.id == rightID(p.ID) })
	if i < 0 {
		return nil
	}
	f := list[i]
	names := f.columns()
	if len(names) != len(f.Types) || len(names) == 0 || names[0] != column {
		return nil
	}
	same := func(at int) bool {
		return slices.ContainsFunc(columns, func(c asset.SchemaColumn) bool { return c.Name == names[at] && c.Type == f.Types[at][0] })
	}
	for at := 1; same(0) && at < len(names); at++ {
		if same(at) && slices.ContainsFunc(p.Same, func(a Agreement) bool { return a.Column == names[at] }) {
			return &Confirmed{By: f.By, At: f.at}
		}
	}
	return nil
}

// ForPerson is the reader for the page of whoever looks at it themselves, which gives guesses as well. Nothing it gives may reach a model.
func (r *Reader) ForPerson() *Reader {
	if r == nil {
		return nil
	}
	to := *r
	to.guesses = true
	return &to
}

// Confirm keeps the word of a person that a guess they saw is right. sees is what they may view, since a join names a second table.
func (r *Reader) Confirm(ctx context.Context, a *asset.Asset, sees Sees, id, by string) error {
	measured, err := r.ForPerson().Of(ctx, a)
	if err != nil {
		return err
	}
	typeOf := map[string]string{}
	for _, c := range asset.Columns(a.Schema) {
		typeOf[c.Name] = c.Type
	}
	for _, m := range measured {
		i := slices.IndexFunc(m.Repeats, func(p Repeat) bool { return p.ID == id })
		if i < 0 {
			continue
		}
		if !m.Repeats[i].Guess {
			// Somebody else was quicker, whose name stays
			return nil
		}
		names := []string{m.Column}
		for _, s := range m.Repeats[i].Same {
			names = append(names, s.Column)
		}
		path, err := json.Marshal(names)
		if err != nil {
			return err
		}
		f := refusal{id: rightID(id), path: string(path), Join: true, Right: true, By: by, at: r.now()}
		for _, n := range names {
			f.Types = append(f.Types, [2]string{typeOf[n]})
		}
		if err := r.store.unsay(ctx, a.ID, f.id); err != nil {
			return err
		}
		return r.store.refuse(ctx, a.ID, f)
	}
	joins, err := r.ForPerson().Joins(ctx, a, sees)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(joins, func(j KnownJoin) bool { return j.ID == id })
	if i < 0 {
		return ErrNoLine
	}
	if j := joins[i]; j.Guess {
		return r.store.refuse(ctx, a.ID, refusal{id: rightID(id), path: joinRow{columns: j.Columns}.path(), Types: j.types, Join: true, Right: true, To: j.To.ID, By: by, at: r.now()})
	}
	return nil
}

// unsay deletes what a person said of a line.
func (s store) unsay(ctx context.Context, assetID, id string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND field_path <> '' AND kind = '`+kindRefused+`' AND source = $2`, assetID, id); err != nil {
		return fmt.Errorf("taking back what was said of a line of a table: %w", err)
	}
	return nil
}
