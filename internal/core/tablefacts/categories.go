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
	// minSharedPeople is the same in a table about customers or users, which is also the fewest rows it must have for anything to be kept of it.
	minSharedPeople = 50
)

// plainName is a column a statement can name in every engine. A field nested in another, which is written with a dot, is no column of its own.
var plainName = regexp.MustCompile(`^[\pL_][\pL\pN_ $#-]*$`)

// measurable are the columns of a table that Marmot may count: those of its own whose name says which is meant and that could be read without anything sensitive. Of a table about customers or users those that name a kind are counted, and no other.
func measurable(a *asset.Asset, about *sensitivity.Asset) []asset.SchemaColumn {
	columns := asset.Columns(a.Schema)
	times := map[string]int{}
	for _, c := range columns {
		times[strings.ToLower(c.Name)]++
	}
	people, closed := aboutPeople(about)
	if closed {
		return nil
	}
	return slices.DeleteFunc(columns, func(c asset.SchemaColumn) bool {
		held := about.ReadHeld
		if people {
			held = func(name string) bool { return !kindOfPeople(c) || about.ColumnHeld(name) }
		}
		return times[strings.ToLower(c.Name)] > 1 || !plainName.MatchString(c.Name) || held(c.Name)
	})
}

// closedTables are further words that keep a table about people from being read at all, in its name or that of its schema or database, one or several.
var closedTables = strings.Fields(`clinic clinical hospital therapy therapie therapist counselling counseling diagnosis diagnose prescription symptom allergy allergie illnesse disease`)

func aboutPeople(about *sensitivity.Asset) (people, closed bool) {
	if people, closed = about.AboutPeople(); !people || closed {
		return people, closed
	}
	for _, name := range []string{about.Name, about.Schema, about.Database} {
		if slices.ContainsFunc(sensitivity.Words(name), func(w string) bool {
			one := strings.TrimSuffix(w, "s")
			return slices.ContainsFunc([][]string{closedTables, ofPerson}, func(list []string) bool { return slices.Contains(list, w) || slices.Contains(list, one) })
		}) {
			return true, true
		}
	}
	return true, false
}

// floorOf is how many rows of a table must share a value.
func floorOf(about *sensitivity.Asset) int64 {
	if people, _ := aboutPeople(about); people {
		return minSharedPeople
	}
	return minShared
}

// kinds are the words that say of a column by its name alone that its values are kinds of something, those a filter names most first. Words for what may be called after people are left out, such as channel, source, group and class, since no pattern tells a name from a label.
var kinds = strings.Fields(`status state stage phase type kind category priority severity currency country region method level tier plan mode outcome unit grade rating size colour color format language locale
	environment env platform os browser carrier department role
	st sts stat typ cat ccy curr sev prio lvl flg flag
	estado tipo categoria divisa pais moneda prioridad statut etat categorie devise pays priorite zustand kategorie waehrung prioritaet situacao moeda prioridade`)

// peopleKinds are those of kinds that say nothing of a person's worth, home or work, which the rest may in a table about people: a grade, a size, a unit, a department, st for a street.
var peopleKinds = strings.Fields(`status state stage type kind category priority currency country region tier plan method mode language locale platform environment env role
	sts typ cat ccy curr
	estado tipo categoria divisa pais moneda statut etat categorie devise pays zustand kategorie waehrung situacao moeda`)

// kindOfPeople reports whether a column of a table about people names a kind that may be counted.
func kindOfPeople(c asset.SchemaColumn) bool {
	rank, ok := categoryRank(c)
	return ok && rank < len(kinds) && slices.Contains(peopleKinds, kinds[rank])
}

// listedEnum is an enum whose type has its values, as MySQL and ClickHouse write it.
var listedEnum = regexp.MustCompile(`\benum\d*\(`)

// suffixes may stand after a kind and change nothing: country_code is a country.
var suffixes = strings.Fields(`code cd`)

// ofPerson are the words that make a kind one of a person's own circumstances. The sensitivity check knows most of what holds these by other words.
var ofPerson = strings.Fields(`hiv std pregnancy pregnant immigration immigrant visa residency residence refugee asylum ethnic race racial religious faith gender sex sexual marital family disability health medical mental covid cancer tumour tumor diabetes disease illness injury suicide abuse arrest detention parole deportation care patient treatment vaccination vaccine immunization addiction smoking smoker drinking alcohol drug criminal conviction probation veteran union political caste tribe blood genetic fertility`)

// categoryRank is how likely a column's values are kinds that a filter names, the lowest the most, and whether they may be read at all. The kind must be the last word, since what comes after it says whose or what of it the column holds: a region_head is a person.
func categoryRank(c asset.SchemaColumn) (rank int, ok bool) {
	kind := strings.ToLower(c.Type)
	if !strings.Contains(kind, "enum") && slices.ContainsFunc(otherTypes, func(t string) bool { return strings.Contains(kind, t) }) {
		return 0, false
	}
	words := sensitivity.Words(c.Name)
	for len(words) > 1 && slices.Contains(suffixes, words[len(words)-1]) {
		words = words[:len(words)-1]
	}
	if len(words) == 0 || slices.ContainsFunc(words, func(w string) bool { return slices.Contains(ofPerson, w) }) {
		return 0, false
	}
	if rank = slices.Index(kinds, words[len(words)-1]); rank < 0 && listedEnum.MatchString(kind) {
		// The catalogue has the values of such an enum already, in the column's type
		rank = len(kinds)
	}
	return rank, rank >= 0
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
		if rank, ok := categoryRank(c); ok {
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
)

// keepable sorts what a column holds into what may be kept and how many values may not, or says why it is no category.
func keepable(groups []Value, floor int64) (kept []Value, others int, why string) {
	if len(groups) > maxKinds {
		return nil, 0, "holds many values"
	}
	for _, v := range groups {
		if utf8.RuneCountInString(v.Value) > maxValue {
			return nil, 0, "holds long values"
		}
	}
	for _, v := range groups {
		tidy := v.Value == "" || (v.Number || plainValue.MatchString(v.Value) && line(v.Value) == v.Value) && !longNumber.MatchString(v.Value)
		if v.Rows < floor || !tidy {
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
