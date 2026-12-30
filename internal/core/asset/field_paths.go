package asset

import (
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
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
	// tops are what the schema tab called the whole of it, such as an Avro record's name, and options what it called each of several options.
	tops, options []string
	// records are the names of the fields in each of several Avro records that one schema lists, and the messages of a Protobuf one, whose fields are not read.
	records map[string][]string
	// has are the names there are, those that only hold others included, and called the fields by each name they went by, which starts with those in starts.
	has    map[string]bool
	starts map[string]bool
	called map[string][]string
}

// FieldPath is a path without the signs of lists.
func FieldPath(path string) string {
	return strings.ReplaceAll(path, "[]", "")
}

func lastPart(name string) string { return name[strings.LastIndex(name, ".")+1:] }

// FieldsOf reads one schema, which an asset keeps under key. Nothing is left out for being long, but what a reference leads to is read only so far.
func FieldsOf(key, raw string) Fields {
	var out Fields
	var doc any
	notJSON := json.Unmarshal([]byte(raw), &doc)
	_, word := doc.(string)
	switch {
	case OneType(raw), word:
		out = Fields{List: []Field{{Name: key, Column: SchemaColumn{Name: key, Type: strings.TrimSpace(raw)}, was: key}}, tops: []string{"root"}}
	case key == "indexes":
	case notJSON != nil:
		out.tops = []string{"root"}
		doc = nil
		out.records = map[string][]string{}
		for _, m := range message.FindAllStringSubmatch(raw, -1) {
			out.records[m[1]] = nil
		}
		if yaml.Unmarshal([]byte(raw), &doc) != nil {
			break
		}
		if m, ok := doc.(map[string]any); ok {
			out.read(doc)
			if title := firstText(m, "title", "name"); title != "" {
				out.tops = append(out.tops, title, lastPart(title))
			}
		}
	default:
		out.tops = topsOf(doc)
		out.read(doc)
	}
	out.index()
	return out
}

func (f *Fields) read(doc any) {
	r := newFieldReader(doc)
	r.define(doc)
	r.document(doc)
	f.List = r.fields
	if r.records != nil {
		f.records = r.records
	}
	f.options = r.options(doc)
	if !r.full() && !r.cut {
		return
	}
	known := map[string]bool{}
	for _, one := range f.List {
		known[one.Name] = true
	}
	rest := newFieldReader(doc)
	rest.plain = true
	rest.document(doc)
	for _, one := range rest.fields {
		if !known[one.Name] {
			f.List = append(f.List, one)
		}
	}
	for name, in := range rest.records {
		f.records[name] = append(f.records[name], in...)
	}
}

func (f *Fields) index() {
	f.has, f.starts, f.called = map[string]bool{WholeSchema: true}, map[string]bool{}, map[string][]string{}
	call := func(name string, as ...string) {
		for _, a := range as {
			for _, a := range []string{a, strings.TrimSpace(a)} {
				if slices.Contains(f.called[a], name) {
					continue
				}
				f.called[a] = append(f.called[a], name)
				f.starts[a] = true
				for i := range a {
					if a[i] == '.' {
						f.starts[a[:i]] = true
					}
				}
			}
		}
	}
	for _, one := range f.List {
		f.has[one.Name] = true
		for i := range one.Name {
			if one.Name[i] == '.' {
				f.has[one.Name[:i]] = true
			}
		}
		call(one.Name, one.Name, one.was)
	}
	for name := range f.records {
		f.has[name] = true
		call(name, name, lastPart(name))
	}
}

// Whole are the names of all the fields in what name stands for when that is the whole schema or one of its records.
func (f Fields) Whole(name string) (in []string, ok bool) {
	if name != WholeSchema {
		in, ok = f.records[name]
		return in, ok
	}
	for _, one := range f.List {
		in = append(in, one.Name)
	}
	return in, true
}

// document reads a whole document, which may be a list of columns too.
func (r *fieldReader) document(doc any) {
	list, isList := doc.([]any)
	if m, ok := doc.(map[string]any); ok && m["properties"] == nil && m["fields"] == nil {
		if columns, ok := m["columns"].([]any); ok {
			list, isList = columns, true
		}
	}
	if !isList {
		r.within("", doc, nil, 0)
		return
	}
	if isRecords(list) {
		r.records = map[string][]string{}
		for _, one := range list {
			before := len(r.fields)
			r.within("", one, nil, 0)
			record, _ := one.(map[string]any)
			if name := firstText(record, "name"); name != "" {
				in := r.records[name]
				for _, f := range r.fields[before:] {
					in = append(in, f.Name)
				}
				r.records[name] = in
			}
		}
		return
	}
	for _, item := range list {
		c, _ := item.(map[string]any)
		name := firstText(c, "column_name", "name", "field", "column")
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
	if list, ok := doc.([]any); ok && !isRecords(list) && !slices.ContainsFunc(list, func(one any) bool {
		c, _ := one.(map[string]any)
		return firstText(c, "column_name", "name") != ""
	}) {
		return []string{"root"}
	}
	d, ok := doc.(map[string]any)
	if !ok {
		return nil
	}
	if name := firstText(d, "name"); name != "" && d["fields"] != nil {
		return []string{lastPart(name)}
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf", "not"} {
		if d[key] != nil {
			return []string{"root"}
		}
	}
	var out []string
	if d["properties"] == nil && d["columns"] == nil {
		out = append(out, "root")
	}
	if inner, ok := d["schema"].(map[string]any); ok && firstText(d, "schemaFormat") != "" {
		out = append(out, topsOf(inner)...)
	}
	return out
}

// Has reports whether name is a field here, one that holds fields or the whole.
func (f Fields) Has(name string) bool { return name == WholeSchema || f.has[name] }

// options are the titles or descriptions of what the document says something is one of, the longest first.
func (r *fieldReader) options(node any) []string {
	found := map[string]bool{}
	var look func(any)
	look = func(node any) {
		switch n := node.(type) {
		case []any:
			for _, one := range n {
				look(one)
			}
		case map[string]any:
			for _, key := range []string{"anyOf", "oneOf", "allOf"} {
				parts, _ := n[key].([]any)
				for _, one := range parts {
					as, _ := one.(map[string]any)
					for _, o := range []map[string]any{as, r.resolve(one)} {
						if name := firstText(o, "title", "description"); name != "" {
							// The schema tab showed what is after its last dot
							for _, as := range []string{name, lastPart(name), strings.TrimSpace(lastPart(name))} {
								if as != "" {
									found[as] = true
								}
							}
						}
					}
				}
			}
			for _, one := range n {
				look(one)
			}
		}
	}
	look(node)
	return slices.SortedFunc(maps.Keys(found), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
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

// message is one of a Protobuf schema, whose fields are not read here.
var message = regexp.MustCompile(`\bmessage\s+(\w+)\s*\{`)

// unnamed is how the schema tab called one of several options that has no title.
var unnamed = regexp.MustCompile(`^Option \d+$`)

// Meant are the names of the fields a path may mean: the field of that name or, failing that, those the schema tab used to call so. With old set the path is known to be from then, when the name of one field could stand for others too, and all of them are given.
func (f Fields) Meant(path string, old bool) []string {
	found := map[string]bool{}
	take := func(names []string) {
		for _, name := range names {
			found[name] = true
		}
	}
	plain := FieldPath(path)
	if plain != "" && f.Has(plain) {
		if !old {
			return []string{plain}
		}
		found[plain] = true
	}
	call := func(path string) {
		if take(f.called[path]); len(f.called[path]) == 0 {
			take(f.called[strings.TrimSpace(path)])
		}
	}
	call(plain)
	rest := []string{path}
	for _, top := range f.tops {
		// The whole of a list, or one of several options, could stand under another row of the same name
		for under, ok := path, true; ok; {
			if FieldPath(under) == top {
				found[WholeSchema] = true
			}
			before := under
			if under, ok = strings.CutPrefix(before, top+"."); !ok {
				under, ok = strings.CutPrefix(before, top+"[].")
			}
			if ok {
				call(FieldPath(under))
				rest = append(rest, under)
			}
		}
	}
	if len(found) > 0 && !old {
		return slices.Sorted(maps.Keys(found))
	}
	// A list of what a reference leads to had a row of its own, called after the list, and so had each option
	for _, twice := range []bool{false, true} {
		if twice && len(found) > 0 {
			break
		}
		longest := 0
		for i, path := range rest {
			for _, kept := range f.without(path, twice) {
				if len(kept) == 0 && i > 0 {
					found[WholeSchema] = true
				}
				names := f.called[strings.Join(kept, ".")]
				if len(names) == 0 || twice && len(kept) < longest {
					continue
				}
				if twice && len(kept) > longest {
					longest = len(kept)
					clear(found)
				}
				take(names)
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// without gives the parts of an older path that may be names of fields, in each way there is to leave out those of options and those of lists. With twice set any part that is there twice in a row may be one of a list, not only one that has its sign.
func (f Fields) without(path string, twice bool) [][]string {
	const most = 64
	var out [][]string
	steps := 0
	var look func(rest string, kept []string)
	look = func(rest string, kept []string) {
		if steps++; steps > most*len(path) || len(out) >= most {
			return
		}
		if rest == "" {
			out = append(out, slices.Clone(kept))
			return
		}
		part, after, _ := strings.Cut(rest, ".")
		name := FieldPath(part)
		if more := append(slices.Clip(kept), name); f.starts[strings.Join(more, ".")] {
			look(after, more)
		}
		if unnamed.MatchString(name) || len(kept) > 0 && kept[len(kept)-1] == name && (twice || name != part) {
			look(after, kept)
		}
		for _, o := range f.options {
			if after, ok := strings.CutPrefix(rest, o); ok {
				if after = strings.TrimPrefix(after, "[]"); after == "" || after[0] == '.' {
					look(strings.TrimPrefix(after, "."), kept)
				}
			}
		}
	}
	look(path, nil)
	return out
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
