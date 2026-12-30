package sensitivity

import (
	"context"
	"slices"
	"strings"
)

// ofCard is the Source of an origin that Card made, which sets it apart from any other text about an asset.
const ofCard = "card"

// Card is the origin of a card that tells of the assets with these MRNs, such as what fetch gives. A card holds no rows, but once somebody marks a table Marmot tells less of it, as the values it counted in a column. So Columns are what each card had to leave out already, and From is sensitive where the table counted as one about people and clean where somebody had said that it isn't. Classify then finds a card that tells more than Marmot does by now. An asset that no more can be left out of has none, and one that could not be read counts as if nothing had been left out.
func Card(ctx context.Context, catalog Lookup, mrns ...string) []Origin {
	var out []Origin
	for _, mrn := range mrns {
		o := Origin{Kind: Catalog, Source: ofCard, MRNs: []string{mrn}}
		if a, err := catalog.Asset(ctx, mrn); err == nil && a != nil {
			o.Columns = a.leftOut()
			if len(o.Columns) == len(a.Columns) {
				continue
			}
			switch {
			case a.IsNotPeople():
				o.From.Class = Clean
			case a.RowsHeld():
				o.From.Class = Sensitive
			}
		}
		out = append(out, o)
	}
	return out
}

// IsCard reports whether an origin is one that Card made.
func (o Origin) IsCard() bool { return o.Kind == Catalog && o.Source == ofCard }

// card judges what Marmot told of a table by what it tells of it now.
func (c *classifier) card(ctx context.Context, o Origin) Held {
	held := Held{Class: Clean}
	for _, mrn := range o.MRNs {
		a, failed := c.lookup(ctx, mrn)
		switch {
		case failed != nil:
			return *failed
		case a == nil:
			held = held.With(Held{Class: UntracedText, Why: "Read of " + mrn + ", which is no longer in the catalog"})
			continue
		}
		before := map[string]bool{}
		for _, name := range o.Columns {
			before[strings.ToLower(name)] = true
		}
		more := slices.ContainsFunc(a.leftOut(), func(now string) bool { return !before[strings.ToLower(now)] })
		if more || a.RowsHeld() && o.From.Class != Sensitive || !a.IsNotPeople() && o.From.Class == Clean {
			return Held{Class: Sensitive, Why: "Read what Marmot no longer tells of " + a.Name}
		}
	}
	return held
}

// leftOut is the columns of which a card leaves out what they hold: those that ColumnHeld holds, found in one pass, since a table can have thousands.
func (a Asset) leftOut() []string {
	name := func(c Column) string { return strings.ToLower(strings.ReplaceAll(c.Name, "[]", "")) }
	// held are the sensitive columns, and above those that one is nested in
	whole, held, above := markedWhole(a), map[string]bool{}, map[string]bool{}
	for _, c := range slices.Concat(a.Columns, a.Marked) {
		if !whole && (sensitiveColumnName(c.Name) || markedSo(c)) {
			held[name(c)] = true
			for _, parent := range parents(name(c)) {
				above[parent] = true
			}
		}
	}
	var out []string
	for _, c := range a.Columns {
		n := name(c)
		if whole || held[n] || above[n] || slices.ContainsFunc(parents(n), func(parent string) bool { return held[parent] }) {
			out = append(out, c.Name)
		}
	}
	return out
}

// parents is the columns that a nested one is in.
func parents(name string) []string {
	var out []string
	for i := range len(name) {
		if name[i] == '.' {
			out = append(out, name[:i])
		}
	}
	return out
}
