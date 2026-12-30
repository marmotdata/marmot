package sensitivity

import (
	"context"
	"regexp"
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
	if a.notPeople {
		// Nobody was shown the names of partitions when they said it of the table
		a.lifts = a.lifts && (!said.OfTable || saysNoMore(a.Name, said.Name))
		*a = a.lifted()
	}
	return a.notPeople
}

// IsNotPeople reports whether Heed took over that the table isn't about people.
func (a Asset) IsNotPeople() bool { return a.notPeople }

// ofNobody are the words in a table's name for what is kept back whether or not it is about people, so that saying it isn't lifts nothing.
var ofNobody = wordLists("password", "passwords", "passwd", "pwd", "passphrase", "passcode", "token", "tokens", "secret", "secrets", "api key", "api keys", "apikey", "apikeys", "private key", "private keys", "credential", "credentials",
	"bank account", "bank accounts", "account number", "account numbers", "iban", "sort code", "card number", "card numbers", "pan", "cvv")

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
	open := a.lifted()
	if a.notPeople || markedWhole(open) {
		return false
	}
	return markedWhole(a) || slices.ContainsFunc(a.Columns, func(c Column) bool { return marked(a, c) && !marked(open, c) })
}

// HeldByName reports whether the whole of a table is held for its name alone, so that saying it isn't about people lifts that.
func (a Asset) HeldByName() bool { return markedWhole(a) && !markedWhole(a.lifted()) }

// lifted is the asset as it is once somebody said that it isn't about people. What a person wrote of the table stays, and so does a name that says itself that the data is sensitive, such as pii_export, or that speaks of secrets.
func (a Asset) lifted() Asset {
	a.notPeople = true
	if a.lifts {
		a.Description = a.unnamed
	}
	return a
}

// saysNoMore reports whether a partition's name has nothing sensitive that the name of its table hasn't.
func saysNoMore(partition, table string) bool {
	// Not within a word, as payroll says more than pay
	own := regexp.MustCompile(`(^|[^\pL])` + regexp.QuoteMeta(table) + `($|[^\pL])`)
	return !sensitiveText(own.ReplaceAllString(partition, " "))
}

// AddPartition takes over the description of a partition, whose rows are the table's too. What only the partition's name says is lifted with the table's name where it says no more.
func (a *Asset) AddPartition(partition *Asset) {
	part := *partition
	part.lifts = part.lifts && saysNoMore(part.Name, a.Name)
	alone := part.lifted().Description
	if a.notPeople {
		a.Description += alone
		return
	}
	if !a.lifts {
		// What the table itself says stays
		a.unnamed = a.Description
	}
	a.Description, a.unnamed, a.lifts = a.Description+part.Description, a.unnamed+alone, a.lifts || part.lifts
}

// MarkedBy is the tag, the glossary term or the description that has the whole asset held: by says which, and what is the tag or the term. It is the name where a plugin's own sentence, such as "PostgreSQL table shop.medical_devices in database shop", has the word from there alone.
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
	switch {
	case !sensitiveText(a.Description):
		return "", ""
	case a.byName && !sensitiveText(a.unnamed):
		return "name", ""
	}
	return "description", ""
}

// madeUp is how plugins describe what has no description of its own, after the name of their provider and up to the name, and after that: "table shop.", "collection db.", " in database shop".
var (
	madeUpStart = regexp.MustCompile(`^ (?:(?:external )?table|(?:materialized )?view|index|data stream|collection) (?:[^\s.]+\.)*$`)
	madeUpEnd   = regexp.MustCompile(`^(?: in (?:database|project|cluster) \S+)?$`)
)

// namedOnly reports whether the plugin of one of an asset's providers made up a description, which has a sensitive word that the asset's name has too and nothing else in it does.
func namedOnly(description, name string, providers []string) bool {
	if name == "" || !sensitiveText(name) {
		return false
	}
	for _, provider := range providers {
		rest, ok := strings.CutPrefix(description, provider)
		if !ok || provider == "" {
			continue
		}
		for from := 0; ; {
			i := strings.Index(rest[from:], name)
			if i < 0 {
				break
			}
			start, end := rest[:from+i], rest[from+i+len(name):]
			if madeUpStart.MatchString(start) && madeUpEnd.MatchString(end) {
				return !sensitiveText(provider + start + end)
			}
			from += i + 1
		}
	}
	return false
}
