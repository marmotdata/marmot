package sensitivity

import (
	"context"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// The lists of words take some tables to be about people that aren't, such as one of user agents. An administrator can say so, which lifts what the name and the columns of a table together had Marmot think of the whole. What is said of the table or of a column, and what a column's own name says of it, holds as before.

// NotPeople reads what administrators said of tables, by asset. A FieldMarks that is one too has the lookup go by it.
type NotPeople interface {
	SaidNotPeople(ctx context.Context, assetIDs []string) (map[string]assetdetail.NotPeople, error)
}

// SaidNotPeople reads it where marks can tell. Otherwise nobody said anything, and every guess stands.
func SaidNotPeople(ctx context.Context, marks any, assetIDs []string) (map[string]assetdetail.NotPeople, error) {
	if s, ok := marks.(NotPeople); ok && len(assetIDs) > 0 {
		return s.SaidNotPeople(ctx, assetIDs)
	}
	return nil, nil
}

// Heed takes over that somebody said a table isn't about people, unless a column has come since that speaks of them, and reports whether it did.
func (a *Asset) Heed(said assetdetail.NotPeople) bool {
	a.notPeople = said.Name != "" && !slices.ContainsFunc(a.SignsOfPeople(), func(c string) bool {
		return !slices.ContainsFunc(said.Signs, func(known string) bool { return strings.EqualFold(known, c) })
	})
	if said.OfTable && a.notPeople {
		// Anybody who may edit assets can put a table under another as a partition of it
		of := schemaColumns(said.TableSchema)
		a.notPeople = !slices.ContainsFunc(a.Columns, func(c Column) bool {
			return !slices.ContainsFunc(of, func(known Column) bool { return strings.EqualFold(known.Name, c.Name) })
		})
	}
	return a.notPeople
}

// IsNotPeople reports whether Heed took over that the table isn't about people.
func (a Asset) IsNotPeople() bool { return a.notPeople }

// SignsOfPeople are the columns that speak of people, or that hold what is sensitive by their names.
func (a Asset) SignsOfPeople() []string {
	out := []string{}
	for _, c := range a.Columns {
		m := meaningOf(c.Name)
		if m.sensitive != "" || !m.aggregate && (m.part || m.own || m.login || m.role || m.named || m.age || m.account || m.someone || m.someoneInText && isText(c.Type) || matchList(words(c.Name), comesLater) != "") {
			out = append(out, c.Name)
		}
	}
	return out
}

// comesLater are words that say little of a table that has such a column. In one that was said not to be about people, a column that comes with one since may well be of somebody.
var comesLater = wordLists("nickname", "nick", "handle", "person", "people", "contact", "gender", "sex", "race", "birthplace", "occupation", "employer", "owner", "photo", "avatar", "bio")

// RowsHeld reports whether some of a table's columns are kept from models and public pages only because it is taken to be about people, by name or by its columns.
func (a Asset) RowsHeld() bool {
	open := a
	open.notPeople = true
	return !a.notPeople && !markedWhole(a) && slices.ContainsFunc(a.Columns, func(c Column) bool { return marked(a, c) && !marked(open, c) })
}

// MarkedBy is the tag, the glossary term or the description that has the whole asset held: by says which, and what is the tag or the term. It is the name where the description, as that of a source which says "PostgreSQL table shop.medical_devices", has the word from there alone.
func (a Asset) MarkedBy() (by, what string) {
	for _, t := range a.Tags {
		if sensitiveLabel(t) {
			return "tag", t
		}
	}
	for _, t := range a.Terms {
		if sensitiveLabel(t) {
			return "term", t
		}
	}
	if sensitiveText(a.Description) {
		if a.Name != "" && !sensitiveText(strings.ReplaceAll(a.Description, a.Name, " ")) {
			return "name", ""
		}
		return "description", ""
	}
	return "", ""
}
