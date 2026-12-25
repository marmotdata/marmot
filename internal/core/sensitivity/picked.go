package sensitivity

import (
	"regexp"
	"slices"
	"strings"
)

// A count of everyone says nothing of anyone, and one of the rows where the name is Ana Ruiz says something of her. This file finds the queries that pick rows by a value of something sensitive. It changes no class: it is asked beside Classify by whoever shows figures to people who may not read the data.

// PickedBy is what a query picks its rows by that is sensitive, such as parcels.receiver, or empty. In a table marked sensitive as a whole that is any column but its dates, and the table is what it gives: how many joined this month is about nobody, unless the date is itself marked. assets are the tables the query read. When it cannot read the statement, anything sensitive in one of them is enough, named or not.
func PickedBy(statement string, assets []Asset) string {
	assets = judged(assets)
	plain, whole := withoutComments(divided(statement, assets))
	toks, written, ok := tokensOf(plain, true)
	for i, t := range toks {
		if t.kind == anyLettersToken {
			name := strings.ToLower(t.text)
			toks[i] = token{quotedToken, name}
			// One that is no table's and no column's leaves it open what the statement means
			ok = ok && slices.ContainsFunc(assets, func(a Asset) bool { return a.hasName(name) })
		}
	}
	// What is marked on a table that such a function reads is not among assets
	if by := readsByText(statement); by != "" {
		return by
	}
	if !whole || !ok {
		for _, a := range assets {
			if markedWhole(a) {
				return a.Name
			}
			if on := markedColumn(a); on != "" {
				return on
			}
		}
		return ""
	}
	r := nameFinder{toks: toks, assets: assets}
	picks, joins := r.pickers()
	byDays := r.onlyDays(picks.paths, written)
	for _, a := range assets {
		if on := pickedOf(a, picks.names, picks.columns && !byDays); on != "" {
			return on
		}
	}
	// A name that is no column's can be a table's, whose rows are then compared as a whole, and one after a dot a function of them
	whole = picks.strangeCall || r.oddAlias(written)
	if whole || slices.ContainsFunc(picks.alone, func(n string) bool {
		return !slices.Contains(nowNames, n) && !r.isColumn(n)
	}) || slices.ContainsFunc(picks.paths, r.unknownPath) {
		for _, a := range assets {
			if whole && markedWhole(a) {
				return a.Name
			}
			if on := markedColumn(a); on != "" {
				return on
			}
		}
	}
	// Of a table without its columns only the names in the statement tell what they hold
	for _, a := range assets {
		if len(a.Columns) > 0 {
			continue
		}
		for _, path := range picks.paths {
			if name := path[len(path)-1]; !r.isColumn(name) && sensitiveColumnWord(name) != "" {
				return a.Name + "." + name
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

// unknownPath reports whether a name with others before it is no column's and no field's of a column.
func (r nameFinder) unknownPath(path []string) bool {
	last := len(path) - 1
	if last == 0 || path[last] == "*" || r.isColumn(path[last]) {
		return false
	}
	return last == 1 && slices.Contains(r.tables(), path[0]) || !slices.ContainsFunc(path[:last], r.isColumn)
}

// tables are the names the statement calls its tables by.
func (r nameFinder) tables() []string {
	var out []string
	for i := range r.toks {
		if end := r.path(i + 1); end > i+1 && r.word(i, "from", "join") {
			out = append(out, r.at(end-1).text)
			if r.word(end, "as") {
				end++
			}
			out = append(out, r.at(end).text)
		}
	}
	return out
}

// oddAlias reports whether a table is called by a word of SQL or, in quotes, by what differs from a column's name in capitals alone, so that a name in a condition could be its whole row and look like something else.
func (r nameFinder) oddAlias(written []string) bool {
	for i := range r.toks {
		if !r.word(i, "from", "join") || r.word(i-1, "distinct") {
			continue
		}
		end := r.path(i + 1)
		if end == i+1 {
			continue
		}
		if r.word(end, "as") {
			end++
		}
		switch t := r.at(end); t.kind {
		case wordToken:
			if slices.Contains(expressionWords, t.text) || slices.Contains(nowNames, t.text) {
				return true
			}
		case quotedToken:
			if name := strings.Trim(written[end], "`\""); r.isColumn(t.text) && !slices.ContainsFunc(r.assets, func(a Asset) bool {
				return slices.ContainsFunc(slices.Concat(a.Columns, a.Marked), func(c Column) bool { return c.Name == name })
			}) {
				return true
			}
		}
	}
	return false
}

// hasName reports whether a name in small letters is a part of the asset's or one of its columns'.
func (a Asset) hasName(name string) bool {
	return slices.Contains(mrnPath(a), name) || slices.ContainsFunc(slices.Concat(a.Columns, a.Marked), func(c Column) bool { return isNamed(name, c) })
}

// markedColumn is the first sensitive column of the asset, or empty.
func markedColumn(a Asset) string {
	for _, c := range slices.Concat(a.Columns, a.Marked) {
		if marked(a, c) {
			return a.Name + "." + c.Name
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
	// bareNumber is one in a string, which an interval reads as seconds unless a unit follows.
	bareNumber = regexp.MustCompile(`^\d+$`)
	units      = strings.Fields("day week month quarter year")
	// unitFunctions take a unit as their first or last argument.
	unitFunctions = strings.Fields("date_trunc datetrunc timestamp_trunc datetime_trunc last_day dateadd date_add date_sub date_diff datediff timestamp_diff timestampadd timestampdiff timestamp_add timestamp_sub date_part datepart datename")
	// sorting are the words of ORDER BY and FETCH that no clause begins with.
	sorting = strings.Fields("asc desc nulls first last next row rows only")
	// hours are the units shorter than a day.
	hours = strings.Fields("hour minute second time")
)

// onlyDays reports whether a statement picks its rows by whole days of one column and looks at nothing else. It knows what such a statement is made of, so that whatever could tell one moment, or one person's set of dates, from another is refused for not being known: other functions and units, longer numbers, fractions, joined strings and a query within the query.
func (r nameFinder) onlyDays(paths [][]string, written []string) bool {
	toks, assets, selects := r.toks, r.assets, 0
	for i, t := range toks {
		called := i+1 < len(toks) && toks[i+1].kind == symbolToken && toks[i+1].text == "("
		switch t.kind {
		case stringToken:
			text := strings.Trim(written[i], "'")
			if !dayText.MatchString(text) || bareNumber.MatchString(text) && !r.word(i+1, units...) && !r.compared(i) {
				return false
			}
		case numberToken:
			if len(t.text) > 4 || strings.Contains(t.text, ".") || !r.countsDays(i) {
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
	return of != "" && r.namesOnly(of)
}

// namesOnly reports whether a statement that reads one table and joins none names no column of it but of. On a day that one row has, a count of the rows with a diagnosis says whether that person has one, and so does count(diagnosis) or how many different ones there are, which is 0 or 1.
func (r nameFinder) namesOnly(of string) bool {
	from, depth := -1, 0
	for i := range r.toks {
		switch {
		case r.word(i, "("):
			depth++
		case r.word(i, ")"):
			depth--
		case depth == 0 && r.word(i, "from"):
			if from >= 0 {
				return false
			}
			from = i
		}
	}
	end := r.path(from + 1)
	if from < 0 || end == from+1 {
		return false
	}
	table := []string{}
	for j := from + 1; j < end; j += 2 {
		table = append(table, r.toks[j].text)
	}
	if r.word(end, "as") {
		end++
	}
	if r.isName(end) {
		table = append(table, r.toks[end].text)
		end++
	}
	if end < len(r.toks) && !r.word(end, "where", "group", "having", "order", "limit", "offset", "fetch", ";") {
		return false
	}
	var given []string
	for i := 0; i < len(r.toks); {
		if i == from {
			i = end
			continue
		}
		if !r.isName(i) {
			i++
			continue
		}
		next := r.path(i)
		last, before := r.toks[next-1].text, []string{}
		for j := i; j < next-1; j += 2 {
			before = append(before, r.toks[j].text)
		}
		switch {
		case r.word(i-1, "::"):
			// A type
		case r.word(i-1, "as", ")", "end"):
			given = append(given, last)
		case strings.EqualFold(last, of) && !slices.ContainsFunc(before, func(n string) bool { return !slices.Contains(table, n) }):
		case len(before) == 0 && !r.isColumn(last) && (slices.Contains(given, last) || slices.Contains(nowNames, last) || slices.Contains(sorting, last)):
		default:
			return false
		}
		i = next
	}
	return true
}

// compared reports whether the token at i is on its own one side of a comparison, so that nothing is added to it.
func (r nameFinder) compared(i int) bool {
	return r.word(i-1, "=", "<", ">", "<=", ">=", "<>", "!=") && !r.word(i+1, "+", "-", "*", "::")
}

// countsDays reports whether the number at i, when it is added or taken away, is so from a day, where it stands for days. From a moment it can be seconds.
func (r nameFinder) countsDays(i int) bool {
	if r.word(i+1, "+", "-", "*") {
		return false
	}
	if !r.word(i-1, "+", "-") {
		return !r.word(i-1, "*")
	}
	if r.word(i-2, "(", ",", "=", "<", ">", "<=", ">=", "<>", "!=", "interval") {
		return true
	}
	if r.word(i-2, ")") && r.word(i-3, "(") {
		return r.word(i-4, "current_date", "curdate", "today")
	}
	return r.word(i-2, "current_date", "sysdate") || r.at(i-2).kind == stringToken && r.word(i-3, "date")
}

// nameFinder finds the names in a statement.
type nameFinder struct {
	toks   []token
	assets []Asset
}

func (r nameFinder) at(i int) token {
	if i < 0 || i >= len(r.toks) {
		return token{}
	}
	return r.toks[i]
}

func (r nameFinder) word(i int, texts ...string) bool {
	t := r.at(i)
	return (t.kind == wordToken || t.kind == symbolToken) && slices.Contains(texts, t.text)
}

func (r nameFinder) isName(i int) bool {
	t := r.at(i)
	if t.text == "" {
		return false
	}
	if t.kind != wordToken {
		return t.kind == quotedToken
	}
	return !r.word(i+1, "(") && !slices.Contains(clauseWords, t.text) && (!slices.Contains(expressionWords, t.text) || r.namesColumn(i))
}

// path is where the name that starts at i ends, such as p.receiver, or i when none does.
func (r nameFinder) path(i int) int {
	if !r.isName(i) {
		return i
	}
	for i++; r.word(i, ".") && i+1 < len(r.toks); {
		i += 2
	}
	return i
}

// isColumn reports whether one of the tables has a column of that name.
func (r nameFinder) isColumn(name string) bool {
	return slices.ContainsFunc(r.assets, func(a Asset) bool {
		return slices.ContainsFunc(slices.Concat(a.Columns, a.Marked), func(c Column) bool { return isNamed(name, c) })
	})
}

// namesColumn reports whether a word that means something to SQL, but only where it belongs, stands at i as a name: year does in year = 1980, and neither in extract(year from at) nor in interval '1' year.
func (r nameFinder) namesColumn(i int) bool {
	before, after := r.at(i-1), r.at(i+1)
	if r.word(i-1, ".") {
		return true
	}
	switch text := r.toks[i].text; text {
	case "zone":
		return !r.word(i-1, "time")
	case "at":
		return !r.word(i+1, "time", "local")
	case "time":
		return after.kind != stringToken && !r.word(i+1, "zone") && !r.word(i-1, "::", "as")
	case "date", "timestamp":
		return after.kind != stringToken && after.kind != quotedToken && !r.word(i+1, "with", "without") && !r.word(i-1, "::", "as")
	case "interval":
		return after.kind != stringToken && after.kind != numberToken && !r.word(i+1, "-") && !r.word(i-1, "::", "as")
	default:
		if !slices.Contains(units, text) && !slices.Contains(hours, text) {
			return false
		}
		// After a number it says of what, and behind a bracket or as it is what an expression is called
		if before.kind == numberToken || before.kind == stringToken || r.word(i-1, ")", "as") || r.word(i-1, "(") && r.word(i+1, "from") {
			return false
		}
		return !r.unitOf(i) || r.isColumn(text)
	}
}

// unitOf reports whether the word at i is the first or the last argument of a function that takes a unit there.
func (r nameFinder) unitOf(i int) bool {
	if r.word(i-1, "(") && r.word(i+1, ",") {
		return r.word(i-2, unitFunctions...)
	}
	if !r.word(i-1, ",") || !r.word(i+1, ")") {
		return false
	}
	for j, depth := i-1, 0; j > 0; j-- {
		switch {
		case r.word(j, ")"):
			depth++
		case r.word(j, "(") && depth == 0:
			return r.word(j-1, unitFunctions...)
		case r.word(j, "("):
			depth--
		}
	}
	return false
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
	// strangeCall is whether a condition calls a function that is not known and names no column, or one that finds its columns by itself.
	strangeCall bool
}

// inCall reports whether i stands between the brackets of a function, as FROM does in trim(FROM town), and not in those of a query.
func (r nameFinder) inCall(i int) bool {
	depth := 0
	for i--; i >= 0; i-- {
		switch r.toks[i] {
		case token{symbolToken, ")"}:
			depth++
		case token{symbolToken, "("}:
			if depth--; depth < 0 {
				return i > 0 && r.toks[i-1].kind == wordToken && !slices.Contains(clauseWords, r.toks[i-1].text) && r.toks[i+1].text != "select" && r.toks[i+1].text != "with"
			}
		}
	}
	return false
}

// pickers finds what a statement picks its rows by, and the names of the columns it only joins tables on. A column that is only counted or looked at for being there picks nobody.
func (r nameFinder) pickers() (picks picking, joins []string) {
	toks := r.toks
	word, isName, path := r.word, r.isName, r.path
	const (
		elsewhere = iota
		conditions
		join
		using
		order
	)
	where, counting := elsewhere, 0
	depth := 0
	// Of the condition at hand
	called, named, between := false, false, false
	for i := 0; i < len(toks); {
		if word(i, "and") && between {
			between = false
		} else if word(i, "and", "or", "where", "having", "on", "from", "group", "order", "limit") && !word(i-1, "::", "as") && !(word(i, "from") && r.inCall(i)) {
			picks.strangeCall, called, named, between = picks.strangeCall || called && !named, false, false, false
		}
		between = between || word(i, "between")
		if (where == conditions || where == join || counting > 0) && toks[i].kind == wordToken && word(i+1, "(") && !word(i-1, "::", "as") {
			known := slices.Contains(clauseWords, toks[i].text) || slices.Contains(expressionWords, toks[i].text) || slices.Contains(dayFunctions, toks[i].text)
			called = called || !known
			picks.strangeCall = picks.strangeCall || toks[i].text == "columns"
		}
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
		named = named || r.isColumn(names[len(names)-1])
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
	picks.strangeCall = picks.strangeCall || called && !named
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
	return sensitive(c) || a.tellsOnePerson(c)
}

func sensitive(c Column) bool {
	return sensitiveColumnName(c.Name) || slices.ContainsFunc(c.Labels, sensitiveLabel) || sensitiveText(c.Description)
}
