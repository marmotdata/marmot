package sensitivity

import (
	"slices"
	"strings"
)

// A count of everyone says nothing of anyone, and one of the rows where the name is Ana Ruiz says something of her. This file finds the queries that pick rows by a value of something sensitive. It changes no class: it is asked beside Classify by whoever shows figures to people who may not read the data.

// PickedBy is what a query picks its rows by a value of, such as parcels.receiver, or empty when it is nothing sensitive. For a table marked sensitive as a whole every column counts, and the table is what it gives. assets are the tables the query read. When it cannot read the statement it takes any value in it for one.
func PickedBy(statement string, assets []Asset) string {
	plain, _ := withoutComments(statement)
	toks, written, ok := strictTokens(plain)
	if !ok {
		return pickedUnread(statement, assets)
	}
	toks, written = withoutTop(toks, written, assets)
	for _, piece := range conditions(toks, written, assets) {
		if !piece.value {
			continue
		}
		for _, a := range assets {
			if markedWhole(a) {
				return a.Name
			}
			for _, c := range slices.Concat(a.Columns, a.Marked) {
				if marked(a, c) && slices.ContainsFunc(piece.names, func(n string) bool { return names(n, c) }) {
					return a.Name + "." + c.Name
				}
			}
		}
	}
	return ""
}

// pickedUnread is PickedBy for a statement outside the grammar of strictTokens.
func pickedUnread(statement string, assets []Asset) string {
	if !strings.ContainsAny(statement, `'"0123456789`) {
		return ""
	}
	for _, a := range assets {
		if markedWhole(a) {
			return a.Name
		}
		for _, c := range selectedColumns(slices.Concat(a.Columns, a.Marked), statement, nil, false) {
			if marked(a, c) {
				return a.Name + "." + c.Name
			}
		}
	}
	return ""
}

// condition is one comparison of a statement, or another piece of it: the names in it and whether it holds a value.
type condition struct {
	names []string
	value bool
}

// conditions splits a statement at what stands between two comparisons, without the numbers that only say how many rows to give, which column to sort by or that count(1) counts.
func conditions(toks []token, written []string, assets []Asset) []condition {
	out := []condition{{}}
	skip := false
	word := func(i int) string {
		if i < 0 || i >= len(toks) || toks[i].kind != wordToken && toks[i].kind != symbolToken {
			return ""
		}
		return toks[i].text
	}
	for i, t := range toks {
		last := &out[len(out)-1]
		if t.kind == wordToken && slices.Contains([]string{"and", "or", "on", "where", "group", "having", "order", "limit", "offset"}, t.text) {
			skip = slices.Contains([]string{"group", "order", "limit", "offset"}, t.text)
			out = append(out, condition{})
			continue
		}
		switch t.kind {
		case stringToken:
			last.value = true
		case numberToken:
			ofCount := word(i-1) == "(" && word(i+1) == ")" && word(i-2) == "count"
			last.value = last.value || !skip && !ofCount
		case quotedToken:
			last.names = append(last.names, t.text)
			// Some dialects write a string between double quotes, so one that names nothing the query read is a value
			alias := word(i-1) == "." || word(i+1) == "." || word(i-1) == "as"
			last.value = last.value || strings.HasPrefix(written[i], `"`) && !alias && !slices.ContainsFunc(assets, func(a Asset) bool { return namesIn(a, t.text) })
		case wordToken:
			last.names = append(last.names, t.text)
		}
	}
	return out
}

func namesIn(a Asset, name string) bool {
	return slices.Contains(tableNames(a), name) || strings.EqualFold(a.Schema, name) || strings.EqualFold(a.Database, name) ||
		slices.ContainsFunc(slices.Concat(a.Columns, a.Marked), func(c Column) bool { return names(name, c) })
}

// names reports whether a name in a statement, in lower case, is the column's or a part of a nested field's.
func names(name string, c Column) bool {
	column := strings.ToLower(c.Name)
	return name == column || slices.ContainsFunc(strings.Split(column, "."), func(part string) bool { return name == strings.TrimSuffix(part, "[]") })
}

func markedWhole(a Asset) bool { return labelled(a) != "" || sensitiveText(a.Description) }

// marked reports whether a column is sensitive, or tells one person from the next in a table about people.
func marked(a Asset, c Column) bool {
	return sensitiveColumnName(c.Name) || slices.ContainsFunc(c.Labels, sensitiveLabel) || sensitiveText(c.Description) ||
		personTable(a.Name) && matchList(words(c.Name), onePerson) != ""
}
