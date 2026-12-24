package sensitivity

import (
	"regexp"
	"slices"
	"strings"
)

// A count of everyone says nothing of anyone, and one of the rows where the name is Ana Ruiz says something of her. This file finds the queries that pick rows by a value of something sensitive. It changes no class: it is asked beside Classify by whoever shows figures to people who may not read the data.

// PickedBy is what a query picks its rows by that is sensitive, such as parcels.receiver, or empty. In a table marked sensitive as a whole that is any column but its dates, and the table is what it gives: how many joined this month is about nobody, unless the date is itself marked. assets are the tables the query read. When it cannot read the statement, a sensitive name in it is enough.
func PickedBy(statement string, assets []Asset) string {
	plain, _ := withoutComments(statement)
	toks, written, ok := strictTokens(plain)
	if !ok {
		for _, a := range assets {
			if on := pickedOf(a, identifier.FindAllString(strings.ToLower(statement), -1), true); on != "" {
				return on
			}
		}
		return ""
	}
	picks, joins := pickers(toks)
	byDays := onlyDays(picks.paths, toks, written, assets)
	for _, a := range assets {
		if on := pickedOf(a, picks.names, picks.columns && !byDays); on != "" {
			return on
		}
	}
	// A name that is no column's can be a table's, whose rows are then compared as a whole
	if slices.ContainsFunc(picks.alone, func(n string) bool {
		return !slices.Contains(nowNames, n) && !slices.ContainsFunc(assets, func(a Asset) bool {
			return slices.ContainsFunc(slices.Concat(a.Columns, a.Marked), func(c Column) bool { return isNamed(n, c) })
		})
	}) {
		for _, a := range assets {
			for _, c := range slices.Concat(a.Columns, a.Marked) {
				if marked(a, c) {
					return a.Name + "." + c.Name
				}
			}
		}
	}
	// A row of another table can stand for the person it is joined to by such a column
	if picks.columns {
		for _, a := range assets {
			for _, c := range slices.Concat(a.Columns, a.Marked) {
				if sensitive(c) && slices.ContainsFunc(joins, func(n string) bool { return isNamed(n, c) }) {
					return a.Name + "." + c.Name
				}
			}
		}
	}
	return ""
}

// pickedOf is what names name of the asset that is sensitive. any is whether some column picks rows, which is enough in a table marked as a whole.
func pickedOf(a Asset, names []string, any bool) string {
	if any && markedWhole(a) {
		return a.Name
	}
	for _, c := range slices.Concat(a.Columns, a.Marked) {
		if marked(a, c) && slices.ContainsFunc(names, func(n string) bool { return isNamed(n, c) }) {
			return a.Name + "." + c.Name
		}
	}
	return ""
}

var (
	// dayType is a type of column that holds a day or a moment. One of a time of day alone holds neither.
	dayType = regexp.MustCompile(`(?i)^(?:nullable\()?(?:small)?(?:date(?:time)?|timestamp(?:_?(?:tz|ntz|ltz))?)(?:32|64|2)?\b`)
	// dayText is what a string says that names whole days: a day or month, with the midnight it begins or ends at, a number of days or a unit.
	dayText = regexp.MustCompile(`(?i)^(?:\d{4}-\d{2}(?:-\d{2}(?:[ t](?:00:00(?::00(?:\.0+)?)?|23:59(?::59(?:\.9+)?)?)(?: ?(?:z|utc|[+-]00(?::?00)?))?)?)?|(?:\d{1,4} )?(?:day|week|month|quarter|year)s?|\d{1,4})$`)
	// nowNames are the names of the present day and moment.
	nowNames = []string{"current_date", "current_timestamp", "localtimestamp", "sysdate", "systimestamp", "today"}
	// dayFunctions are the functions that turn days into days or parts of the calendar, or count what fits.
	dayFunctions = strings.Fields("count sum avg min max coalesce round cast now getdate getutcdate curdate today current_date current_timestamp date timestamp date_trunc datetrunc timestamp_trunc datetime_trunc last_day date_add date_sub timestamp_add timestamp_sub dateadd date_diff datediff extract date_part datepart year quarter month week day")
	// hours are the units shorter than a day.
	hours = strings.Fields("hour minute second time")
)

// onlyDays reports whether a statement picks its rows by whole days of one column and by nothing else. It knows what such a statement is made of, so that whatever could tell one moment, or one person's set of dates, from another is refused for not being known: other functions and units, longer numbers, fractions, joined strings and a query within the query.
func onlyDays(paths [][]string, toks []token, written []string, assets []Asset) bool {
	selects := 0
	for i, t := range toks {
		called := i+1 < len(toks) && toks[i+1].kind == symbolToken && toks[i+1].text == "("
		switch t.kind {
		case stringToken:
			if !dayText.MatchString(strings.Trim(written[i], "'")) {
				return false
			}
		case numberToken:
			if len(t.text) > 4 || strings.Contains(t.text, ".") {
				return false
			}
		case symbolToken:
			if t.text == "/" || t.text == "%" || t.text == "||" {
				return false
			}
		case wordToken:
			if t.text == "select" {
				selects++
			}
			known := slices.Contains(clauseWords, t.text) || slices.Contains(expressionWords, t.text) || slices.Contains(dayFunctions, t.text)
			if slices.Contains(hours, t.text) || called && !known {
				return false
			}
		}
	}
	if selects != 1 {
		return false
	}
	of := ""
	for _, path := range paths {
		name := path[len(path)-1]
		if len(path) == 1 && slices.Contains(nowNames, name) {
			continue
		}
		known := false
		for _, a := range assets {
			for _, c := range slices.Concat(a.Columns, a.Marked) {
				if !strings.EqualFold(c.Name, name) {
					continue
				}
				// What people marked carries no type of its own, and two tables can both have the name
				if marked(a, c) || c.Type != "" && !dayType.MatchString(strings.TrimSpace(c.Type)) {
					return false
				}
				known = known || c.Type != ""
			}
		}
		if !known || of != "" && !strings.EqualFold(of, name) {
			return false
		}
		of = name
	}
	return of != ""
}

// picking is what a statement picks its rows by.
type picking struct {
	// names are those in its conditions and in what it groups or sorts by.
	names []string
	// columns is whether a condition holds a name at all.
	columns bool
	// paths are the names in its conditions, each with those before it.
	paths [][]string
	// alone are the names without a table before them, and those of every column of a table, such as p.*.
	alone []string
}

// pickers finds what a statement picks its rows by, and the names of the columns it only joins tables on. A column that is only counted or looked at for being there picks nobody.
func pickers(toks []token) (picks picking, joins []string) {
	at := func(i int) token {
		if i < 0 || i >= len(toks) {
			return token{}
		}
		return toks[i]
	}
	word := func(i int, texts ...string) bool {
		t := at(i)
		return (t.kind == wordToken || t.kind == symbolToken) && slices.Contains(texts, t.text)
	}
	isName := func(i int) bool {
		t := at(i)
		return t.kind == quotedToken || t.kind == wordToken && !slices.Contains(clauseWords, t.text) && !slices.Contains(expressionWords, t.text) && !word(i+1, "(")
	}
	// path is where the name that starts at i ends, such as p.receiver
	path := func(i int) int {
		if !isName(i) {
			return i
		}
		for i++; word(i, ".") && i+1 < len(toks); {
			i += 2
		}
		return i
	}
	const (
		elsewhere = iota
		conditions
		join
		using
		order
	)
	where, counting := elsewhere, 0
	depth := 0
	for i := 0; i < len(toks); {
		if counting == 0 && word(i, "(") {
			depth++
		} else if counting == 0 && word(i, ")") {
			depth--
		}
		switch {
		case counting > 0 && word(i, "("):
			counting++
		case counting > 0 && word(i, ")"):
			counting--
		case word(i, "count") && word(i+1, "("):
			inside := i + 2
			if word(inside, "distinct") {
				inside++
			}
			if end := path(inside); word(end, ")") {
				i = end + 1
				continue
			}
			// Only what fits a condition is counted
			counting = 1
			i += 2
			continue
		case counting > 0 || depth > 0:
			// FROM and the like belong to a function here, as in extract(year FROM at)
		case word(i, "where", "having"):
			where = conditions
		case word(i, "on"):
			where = join
		case word(i, "using"):
			where = using
		case word(i, "group", "order"):
			where = order
		case word(i, "select", "from", "join", "left", "right", "inner", "full", "cross", "limit", "offset"):
			where = elsewhere
		}
		if where == elsewhere && counting == 0 || !isName(i) {
			i++
			continue
		}
		end := path(i)
		var names []string
		for j := i; j < end; j += 2 {
			names = append(names, toks[j].text)
		}
		only := word(end, "is") && (word(end+1, "null") || word(end+1, "not") && word(end+2, "null"))
		switch {
		case only:
		case word(i-1, "::", "as"):
			// A type
		case where == using && counting == 0:
			joins = append(joins, names...)
		case where == join && counting == 0 && word(i-1, "on", "and", "(") && word(end, "="):
			// One column that equals another, and nothing done to either
			other := path(end + 1)
			if other == end+1 || other < len(toks) && !word(other, "and", ")", ";", "where", "group", "having", "order", "limit", "join", "inner", "left", "right", "full", "cross") {
				picks.names, picks.columns, picks.paths = append(picks.names, names...), true, append(picks.paths, names)
				break
			}
			for j := end + 1; j < other; j += 2 {
				names = append(names, toks[j].text)
			}
			joins, end = append(joins, names...), other
		case where == order && counting == 0:
			picks.names = append(picks.names, names...)
		default:
			picks.names, picks.columns, picks.paths = append(picks.names, names...), true, append(picks.paths, names)
			if len(names) == 1 {
				picks.alone = append(picks.alone, names[0])
			} else if names[len(names)-1] == "*" {
				picks.alone = append(picks.alone, "*")
			}
		}
		i = end
	}
	return picks, joins
}

// isNamed reports whether a name in a statement, in lower case, is the column's or a part of a nested field's.
func isNamed(name string, c Column) bool {
	column := strings.ToLower(c.Name)
	return name == column || slices.ContainsFunc(strings.Split(column, "."), func(part string) bool { return name == strings.TrimSuffix(part, "[]") })
}

func markedWhole(a Asset) bool { return labelled(a) != "" || sensitiveText(a.Description) }

// marked reports whether a column is sensitive, or tells one person from the next in a table about people.
func marked(a Asset, c Column) bool {
	return sensitive(c) || personTable(a.Name) && matchList(words(c.Name), onePerson) != ""
}

func sensitive(c Column) bool {
	return sensitiveColumnName(c.Name) || slices.ContainsFunc(c.Labels, sensitiveLabel) || sensitiveText(c.Description)
}
