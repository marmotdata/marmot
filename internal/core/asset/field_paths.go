package asset

import (
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// WholeSchema is the name of everything a schema describes, for what is said of it as a whole.
const WholeSchema = "$"

// Field is a field of a schema by the one name that what is said of it is kept under and looked up by: its own name after those of the fields it is in, with dots between and without the sign of a list, such as customer.email or lines.sku. What only the way a schema is written adds, such as an Avro record's name or one of several options, is no part of it.
type Field struct {
	Name string
	// Column is the field as Columns has it.
	Column SchemaColumn
	// Said are the parts of the document that describe it: where it stands and what that refers to.
	Said []map[string]any
	// was is what the schema tab called it before it knew its name, with only the last part of a name that has dots in it.
	was string
}

// Fields are what one schema of an asset describes.
type Fields struct {
	List []Field
	// tops are what the schema tab called the whole of it, such as an Avro record's name.
	tops []string
}

// FieldPath is a path without the signs of lists.
func FieldPath(path string) string {
	return strings.TrimSpace(strings.ReplaceAll(path, "[]", ""))
}

func lastPart(name string) string { return name[strings.LastIndex(name, ".")+1:] }

// FieldsOf reads one schema, which an asset keeps under key. Nothing is left out for being long, but what a reference leads to is read only so far.
func FieldsOf(key, raw string) Fields {
	if OneType(raw) {
		return Fields{List: []Field{{Name: key, Column: SchemaColumn{Name: key, Type: strings.TrimSpace(raw)}, was: key}}, tops: []string{"root"}}
	}
	var doc any
	if key == "indexes" || json.Unmarshal([]byte(raw), &doc) != nil {
		return Fields{}
	}
	out := Fields{tops: topsOf(doc)}
	r := newFieldReader(doc)
	r.define(doc)
	r.document(doc)
	out.List = r.fields
	if r.full() {
		known := map[string]bool{}
		for _, f := range out.List {
			known[f.Name] = true
		}
		rest := newFieldReader(doc)
		rest.plain = true
		rest.document(doc)
		for _, f := range rest.fields {
			if !known[f.Name] {
				out.List = append(out.List, f)
			}
		}
	}
	return out
}

// document reads a whole document, which may be a list of columns too.
func (r *fieldReader) document(doc any) {
	list, isList := doc.([]any)
	if m, ok := doc.(map[string]any); ok && m["properties"] == nil && m["fields"] == nil {
		if columns, ok := m["columns"].([]any); ok {
			list, isList = columns, true
		}
	}
	if !isList || isRecords(list) {
		r.within("", doc, nil, 0)
		return
	}
	for _, item := range list {
		c, _ := item.(map[string]any)
		name := strings.TrimSpace(firstText(c, "column_name", "name", "field", "column"))
		if name == "" {
			continue
		}
		if r.full() {
			return
		}
		r.add(SchemaColumn{Name: name, Type: firstText(c, "data_type", "type", "column_type"), Comment: firstText(c, "comment", "description", "doc", "remarks")}, "", c, 0, c)
	}
}

// topsOf are the names of the rows that stood for a whole document in the schema tab.
func topsOf(doc any) []string {
	var out []string
	switch d := doc.(type) {
	case []any:
		if isRecords(d) {
			for _, record := range d {
				out = append(out, topsOf(record)...)
			}
		}
	case map[string]any:
		if name := firstText(d, "name"); name != "" && d["fields"] != nil {
			return []string{lastPart(name)}
		}
		for _, key := range []string{"anyOf", "oneOf", "allOf", "not"} {
			if d[key] != nil {
				return []string{"root"}
			}
		}
		if d["properties"] == nil && d["columns"] == nil {
			out = append(out, "root")
		}
		if inner, ok := d["schema"].(map[string]any); ok && firstText(d, "schemaFormat") != "" {
			out = append(out, topsOf(inner)...)
		}
	}
	return out
}

// Has reports whether name is a field here, one that holds fields or the whole.
func (f Fields) Has(name string) bool {
	return name == WholeSchema || slices.ContainsFunc(f.List, func(o Field) bool { return o.Name == name || strings.HasPrefix(o.Name, name+".") })
}

// saying are the parts of a document that say something of the field described at node: itself, what it refers to, what it is made of and what it is a list of, with the last what it resolves to.
func (r *fieldReader) saying(node map[string]any) []map[string]any {
	var out []map[string]any
	been := map[uintptr]bool{}
	var look func(any)
	look = func(node any) {
		if list, ok := node.([]any); ok {
			for _, one := range list {
				look(one)
			}
			return
		}
		n, _ := node.(map[string]any)
		if name, ok := node.(string); ok {
			n = r.named[name]
		}
		if n == nil || been[reflect.ValueOf(n).Pointer()] {
			return
		}
		been[reflect.ValueOf(n).Pointer()] = true
		out = append(out, n)
		if firstText(n, "$ref") != "" {
			look(r.follow(n))
		}
		for _, key := range []string{"allOf", "anyOf", "oneOf", "items", "values", "type"} {
			look(n[key])
		}
	}
	look(node)
	return append(out, r.resolve(node))
}

func last(list []map[string]any) map[string]any { return list[len(list)-1] }

var message = regexp.MustCompile(`\bmessage\s+(\w+)\s*\{`)

// IsMessage reports whether name is that of a message in a Protobuf schema, whose fields are not read here.
func IsMessage(raw, name string) bool {
	return slices.ContainsFunc(message.FindAllStringSubmatch(raw, -1), func(m []string) bool { return m[1] == name })
}

// unnamed is how the schema tab called one of several options that has no title.
var unnamed = regexp.MustCompile(`^Option \d+$`)

// Meant are the names of the fields a path may mean: the field of that name or, failing that, those the schema tab used to call so. With old set the path is known to be from then, when the name of one field could stand for others too, and all of them are given.
func (f Fields) Meant(path string, old bool) []string {
	path = FieldPath(path)
	found := map[string]bool{}
	if path != "" && f.Has(path) {
		if !old {
			return []string{path}
		}
		found[path] = true
	}
	called := func(path string) {
		for _, o := range f.List {
			if o.Name == path || o.was == path {
				found[o.Name] = true
			}
		}
	}
	called(path)
	parts := strings.Split(path, ".")
	if slices.Contains(f.tops, parts[0]) {
		if parts = parts[1:]; len(parts) == 0 {
			found[WholeSchema] = true
		} else {
			called(strings.Join(parts, "."))
		}
	}
	if len(found) == 0 {
		// A list of what a reference leads to had a row of its own, called after the list, and so had each option
		var kept []string
		for _, p := range parts {
			if !unnamed.MatchString(p) && (len(kept) == 0 || kept[len(kept)-1] != p) {
				kept = append(kept, p)
			}
		}
		called(strings.Join(kept, "."))
	}
	return slices.Sorted(maps.Keys(found))
}

// OneType reports whether a schema is no more than the type of the one column its key names, as NUMERIC or {"type": "DATE"}.
func OneType(raw string) bool {
	raw = strings.TrimSpace(raw)
	var c map[string]any
	if json.Unmarshal([]byte(raw), &c) == nil {
		typ, _ := c["type"].(string)
		return typ != "" && !slices.Contains([]string{"object", "array", "record", "enum"}, strings.ToLower(typ)) && c["properties"] == nil && c["fields"] == nil && c["$schema"] == nil
	}
	word, _, _ := strings.Cut(strings.ToLower(raw), " ")
	return raw != "" && len(raw) <= 200 && !strings.ContainsAny(raw, "\n;{") && raw[0] != '[' && raw[0] != '"' && !slices.Contains([]string{"select", "with", "create", "syntax"}, word)
}
