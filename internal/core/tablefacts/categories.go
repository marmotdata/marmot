package tablefacts

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const (
	// maxCounted is how many columns of a table are counted, as many as its card shows.
	maxCounted = 80
	// maxCategories is how many columns of a table have their values listed, each by a statement of its own.
	maxCategories = 5
	// maxKinds is the most values a category has, and maxValue the most characters one has. A column past either is no category and none of its values are kept.
	maxKinds = 50
	maxValue = 40
	// minShared is how many rows must share a value for it to be kept, so that none stands for one person or one event.
	minShared = 10
)

// plainName is a column a statement can name in every engine. A field nested in another, which is written with a dot, is no column of its own.
var plainName = regexp.MustCompile(`^[\pL_][\pL\pN_ $#-]*$`)

// measurable are the columns of a table that Marmot may count: those of its own whose name says which is meant and that nothing marks as sensitive.
func measurable(a *asset.Asset, about *sensitivity.Asset) []asset.SchemaColumn {
	columns := asset.Columns(a.Schema)
	times := map[string]int{}
	for _, c := range columns {
		times[strings.ToLower(c.Name)]++
	}
	return slices.DeleteFunc(columns, func(c asset.SchemaColumn) bool {
		return times[strings.ToLower(c.Name)] > 1 || !plainName.MatchString(c.Name) || about.ColumnHeld(c.Name)
	})
}

// The words that say of a column that its values are kinds of something, and of whom, by its name alone. A column's values are read only on such a word: one that merely has few values may hold the names of the people who work somewhere.

// firmKinds are never what a person is called, so a column with one is read whatever its values look like. The first are the ones a filter names most.
var firmKinds = strings.Fields(`status state stage phase type kind priority severity currency country region unit language locale
	st sts stat typ ccy curr sev prio lvl flg flag
	estado tipo divisa pais moneda prioridad statut etat devise pays priorite zustand waehrung prioritaet situacao moeda prioridade`)

// looseKinds may be named after people, as a channel, a source or a class in a school is.
var looseKinds = strings.Fields(`category class classification method channel level tier plan mode reason outcome result source origin segment grade rating size colour color format group code
	cat chan grp cd categoria categorie kategorie klasse canal metodo motivo metode raison`)

// people are the words that make a column about who and not what: agent_code and created_by, but not driver_status, since there the last word says what it holds.
var people = strings.Fields(`by who agent agents rep reps salesperson salesman salesrep employee emp staff driver user usr customer cust client member patient buyer guest doctor nurse teacher tutor coach pupil student
	seller vendor clerk author owner manager mgr boss supervisor lead leader assignee assigned operator handler reporter approver reviewer sender recipient signer courier picker packer cashier contact person people consultant officer technician engineer analyst host creator editor name initials
	empleado cliente usuario vendedor nombre mitarbeiter kunde benutzer fahrer employe vendeur utilisateur nom funcionario`)

// categoryRank is how likely a column's values are kinds that a filter names, the lowest the most, and whether they may be read at all.
func categoryRank(c asset.SchemaColumn) (rank int, firm, ok bool) {
	kind := strings.ToLower(c.Type)
	isEnum := strings.Contains(kind, "enum")
	if !isEnum && slices.ContainsFunc(otherTypes, func(t string) bool { return strings.Contains(kind, t) }) {
		return 0, false, false
	}
	words := sensitivity.Words(c.Name)
	if len(words) == 0 {
		return 0, false, false
	}
	rank = -1
	for _, w := range words {
		if i := slices.Index(firmKinds, w); i >= 0 && (rank < 0 || i < rank) {
			rank, firm = i, true
		}
	}
	if !firm {
		for _, w := range words {
			if i := slices.Index(looseKinds, w); i >= 0 && (rank < 0 || len(firmKinds)+i < rank) {
				rank = len(firmKinds) + i
			}
		}
	}
	if rank < 0 && isEnum {
		// The values are written in the table's definition
		rank = len(firmKinds) + len(looseKinds)
	}
	last := slices.Contains(firmKinds, words[len(words)-1])
	// status_name and type_name say what something is called and not who
	of := slices.ContainsFunc(words, func(w string) bool { return slices.Contains(people, w) && !(w == "name" && firm) })
	return rank, firm, rank >= 0 && (last || !of)
}

// otherTypes are parts of the names of types that hold no kinds. Everything else may, since a database's own enums are called whatever someone called them.
var otherTypes = strings.Fields(`bool date time interval json xml uuid guid byte blob binary numeric decimal double real float money [] array struct record map tuple row( geo point vector inet cidr variant`)

// blankPadded is a type whose values are filled up with blanks that no comparison counts.
var blankPadded = regexp.MustCompile(`^(?:character|char|bpchar|nchar)(?:\(|$)`)

// categories are the columns whose values are worth listing, the likeliest first.
func categories(columns []asset.SchemaColumn) []asset.SchemaColumn {
	ranks := map[string]int{}
	var out []asset.SchemaColumn
	for _, c := range columns {
		if rank, _, ok := categoryRank(c); ok {
			ranks[c.Name] = rank
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b asset.SchemaColumn) int { return ranks[a.Name] - ranks[b.Name] })
	return out[:min(len(out), maxCategories)]
}

// plainValue is a value that reads as a label. Anything with quotes, brackets, an @ or a line break is left out, and so is a run of digits long enough for a phone or an account.
var (
	plainValue = regexp.MustCompile(`^[\pL\pN][\pL\pN\pM _./&+:#%()-]*$`)
	longNumber = regexp.MustCompile(`[0-9]{7}`)
	// calledLike is how a person's name is written: two or three words with a capital each, or initials between them.
	calledLike = regexp.MustCompile(`^\p{Lu}[\p{Ll}'-]+(?: \p{Lu}\.?)?(?: \p{Lu}[\p{Ll}'-]+){1,2}$`)
)

// keepable sorts what a column holds into what may be kept and how many values may not, or says why it is no category.
func keepable(c asset.SchemaColumn, groups []Value) (kept []Value, others int, why string) {
	_, firm, _ := categoryRank(c)
	if len(groups) > maxKinds {
		return nil, 0, "holds many values"
	}
	named := 0
	for _, v := range groups {
		if utf8.RuneCountInString(v.Value) > maxValue {
			return nil, 0, "holds long values"
		}
		if !v.Number && calledLike.MatchString(v.Value) {
			named++
		}
	}
	if !firm && named > 0 && 2*named >= len(groups) {
		return nil, 0, "may hold names"
	}
	for _, v := range groups {
		tidy := v.Value == "" || plainValue.MatchString(v.Value) && line(v.Value) == v.Value && !longNumber.MatchString(v.Value)
		if v.Rows < minShared || !tidy || !firm && calledLike.MatchString(v.Value) {
			others++
			continue
		}
		kept = append(kept, v)
	}
	slices.SortStableFunc(kept, func(a, b Value) int {
		if a.Rows != b.Rows {
			return int(min(1, max(-1, b.Rows-a.Rows)))
		}
		return strings.Compare(a.Value, b.Value)
	})
	return kept, others, ""
}
