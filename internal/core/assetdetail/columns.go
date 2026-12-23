package assetdetail

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// columnsKey is the key database plugins keep a table's columns under.
const columnsKey = "columns"

// Column is one top-level column or field of an asset.
type Column struct {
	Name string
	// Type is as the source names it. A field that holds others has only the name of what it is, such as record, and one that may be empty has the type it has otherwise.
	Type string
}

// Columns returns the columns every schema of an asset names. whole is false when there is none or one of them cannot be read into columns, so that one that is not listed may still be there.
func Columns(schema map[string]string) (columns []Column, whole bool) {
	keys := make([]string, 0, len(schema))
	for k := range schema {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	whole = len(keys) > 0
	for _, k := range keys {
		found, ok := fieldsOf(k, schema[k])
		columns = append(columns, found...)
		whole = whole && ok
	}
	return columns, whole
}

// PlaceField finds which of an asset's schemas a field belongs to, by the schema's key, so that a marker on it is kept where the schema shows it. key is the schema the caller named, if any, and it is what comes back when there is nothing better. A field the asset does not have is an ErrInvalidInput that names those most like it. Only the first part of a dotted path is looked for, and a schema that cannot be read into fields leaves every one possible.
func PlaceField(schema map[string]string, key, path string) (string, error) {
	keys := make([]string, 0, len(schema))
	if raw, ok := schema[key]; ok {
		if barely(raw) {
			return key, nil
		}
		keys = append(keys, key)
	} else {
		for k := range schema {
			keys = append(keys, k)
		}
		slices.Sort(keys)
	}
	var names, in []string
	unread := false
	for _, k := range keys {
		fields, ok := fieldsOf(k, schema[k])
		if !ok {
			unread = true
			continue
		}
		if slices.ContainsFunc(fields, func(c Column) bool { return IsAt(path, c.Name) }) {
			in = append(in, k)
		}
		for _, c := range fields {
			names = append(names, c.Name)
		}
	}
	switch {
	case slices.Contains(in, columnsKey):
		return columnsKey, nil
	case len(in) == 1 && !barely(schema[in[0]]):
		return in[0], nil
	case len(in) > 0, len(names) == 0, unread && !slices.Contains(keys, columnsKey):
		return key, nil
	}
	return "", fmt.Errorf("%w: there is no column called %q here. %s", ErrInvalidInput, clip(path), offer(names, path))
}

// IsAt reports whether a path leads to a top-level field or into it. The schema tab names a field that has dots in its own name by the last part.
func IsAt(path, name string) bool {
	return path == name || path == name[strings.LastIndex(name, ".")+1:] || strings.HasPrefix(path, name+".") || strings.HasPrefix(path, name+"[")
}

// fieldsOf are the top-level fields of one schema: a list of columns, an Avro record, the properties of a JSON Schema, or the key itself when all it holds is that column's type. ok is false when it is anything else or draws fields from elsewhere.
func fieldsOf(key, raw string) (fields []Column, ok bool) {
	var doc any
	if json.Unmarshal([]byte(raw), &doc) != nil || barely(raw) {
		c := Column{Name: key, Type: strings.TrimSpace(raw)}
		if typed, isObject := doc.(map[string]any); isObject {
			c.Type = typeOf(typed)
		}
		return []Column{c}, barely(raw)
	}
	switch d := doc.(type) {
	case []any:
		return listedFields(d)
	case map[string]any:
		for _, elsewhere := range []string{"$ref", "allOf", "anyOf", "oneOf", "patternProperties", "if"} {
			if _, has := d[elsewhere]; has {
				return nil, false
			}
		}
		if properties, has := d["properties"].(map[string]any); has {
			for name, p := range properties {
				of, _ := p.(map[string]any)
				fields = append(fields, Column{Name: name, Type: typeOf(of)})
			}
			slices.SortFunc(fields, func(a, b Column) int { return strings.Compare(a.Name, b.Name) })
			return fields, len(fields) > 0
		}
		for _, k := range []string{"fields", "columns"} {
			if list, has := d[k].([]any); has {
				return listedFields(list)
			}
		}
	}
	return nil, false
}

func listedFields(list []any) ([]Column, bool) {
	var fields []Column
	for _, item := range list {
		c, _ := item.(map[string]any)
		name := ""
		for _, k := range []string{"column_name", "name", "field", "column"} {
			if s, _ := c[k].(string); name == "" && strings.TrimSpace(s) != "" {
				name = strings.TrimSpace(s)
			}
		}
		if name == "" {
			return nil, false
		}
		fields = append(fields, Column{Name: name, Type: typeOf(c)})
	}
	return fields, len(fields) > 0
}

// typeOf is the type a column's description gives it.
func typeOf(c map[string]any) string {
	for _, k := range []string{"data_type", "type", "column_type"} {
		if t := typeName(c[k]); t != "" {
			return t
		}
	}
	return ""
}

func typeName(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case map[string]any:
		return typeName(t["type"])
	case []any:
		var either []string
		for _, item := range t {
			if name := typeName(item); name != "" && name != "null" {
				either = append(either, name)
			}
		}
		slices.Sort(either)
		return strings.Join(slices.Compact(either), " or ")
	}
	return ""
}

// barely reports whether a schema is no more than the type of the column its key names, as NUMERIC or {"type": "DATE"}.
func barely(raw string) bool {
	raw = strings.TrimSpace(raw)
	var c map[string]any
	if json.Unmarshal([]byte(raw), &c) == nil {
		typ, _ := c["type"].(string)
		return typ != "" && !slices.Contains([]string{"object", "array", "record", "enum"}, strings.ToLower(typ)) && c["properties"] == nil && c["fields"] == nil && c["$schema"] == nil
	}
	word, _, _ := strings.Cut(strings.ToLower(raw), " ")
	return raw != "" && len(raw) <= 200 && !strings.ContainsAny(raw, "\n;{") && raw[0] != '[' && raw[0] != '"' && !slices.Contains([]string{"select", "with", "create", "syntax"}, word)
}

const maxOffered = 10

// offer names the fields most like the one asked for, or the first of them all when none is.
func offer(names []string, asked string) string {
	slices.Sort(names)
	names = slices.Compact(names)
	plain := strings.NewReplacer("_", "", "-", "", " ", "", ".", "").Replace
	want := plain(strings.ToLower(asked))
	type near struct {
		name string
		by   int
	}
	var like []near
	for _, name := range names {
		have := plain(strings.ToLower(name))
		by := edits(want, have)
		if len(have) > 2 && len(want) > 2 && (strings.Contains(have, want) || strings.Contains(want, have)) {
			by = min(by, 2)
		}
		if by <= max(2, len(want)/3) && by < max(len(want), len(have)) {
			like = append(like, near{clip(name), by})
		}
	}
	slices.SortStableFunc(like, func(a, b near) int { return a.by - b.by })
	if len(like) > 0 {
		var close []string
		for _, n := range like[:min(3, len(like))] {
			close = append(close, n.name)
		}
		return "Did you mean " + strings.Join(close, " or ") + "?"
	}
	shown := make([]string, 0, maxOffered)
	for _, name := range names[:min(maxOffered, len(names))] {
		shown = append(shown, clip(name))
	}
	more := ""
	if n := len(names) - len(shown); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return "The columns are " + strings.Join(shown, ", ") + more + "."
}

// clip keeps a name to one line of a length that can be read.
func clip(name string) string {
	r := []rune(strings.Join(strings.Fields(name), " "))
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return string(r)
}

// edits is how many letters have to be added, taken away or changed to make one word of the other.
func edits(a, b string) int {
	x, y := []rune(a), []rune(b)
	if len(x) > 100 || len(y) > 100 {
		return 100
	}
	row := make([]int, len(y)+1)
	for j := range row {
		row[j] = j
	}
	for i := range x {
		last := row[0]
		row[0] = i + 1
		for j := range y {
			cost := last
			if x[i] != y[j] {
				cost++
			}
			last = row[j+1]
			row[j+1] = min(cost, last+1, row[j]+1)
		}
	}
	return row[len(y)]
}
