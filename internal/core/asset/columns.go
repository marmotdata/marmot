package asset

import (
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Bounds on what is read out of one nested schema document, past what a person would model: it is whatever a source holds, and a type that refers to itself has no end.
const (
	maxSchemaDepth  = 12
	maxSchemaFields = 1000
	maxSchemaSteps  = 10000
)

// SchemaColumn is a column of a table, or a field of a message or a response.
type SchemaColumn struct {
	// Name is the column's name, a nested field's with the names above it, such as customer.email, or lines[].sku when there are many of them.
	Name string
	Type string
	// Comment is what its source says of it.
	Comment string
	// Nullable is whether it may hold no value, or nil when its plugin does not say.
	Nullable *bool
	// Values are all it may hold, as its source declares them in an enum or a constraint, or none when it does not.
	Values []string
}

// listedEnum is a type that has its values in it, as MySQL, MariaDB, ClickHouse and DuckDB write it, and listedValue one of them.
var (
	listedEnum = regexp.MustCompile(`(?i)^(?:(?:nullable|lowcardinality)\()*enum(?:8|16)?\(((?:\s*'(?:[^'\\]|''|\\.)*'\s*(?:=\s*-?\d+\s*)?,?)+)\)+$`)
	// nullableEnum is how ClickHouse says that the column may hold no value.
	nullableEnum = regexp.MustCompile(`(?i)^(?:lowcardinality\()?nullable\(`)
	listedValue  = regexp.MustCompile(`'((?:[^'\\]|''|\\.)*)'`)
)

var (
	// quotedInType is a quoted part of a type with the comma before it and an enum's number after it. The last quote may be missing, as in a type that was cut.
	quotedInType = regexp.MustCompile(`(?:,\s*)?'(?:[^'\\]|\\.|'')*(?:'|\\?$)(?:\s*=\s*-?\d+)?`)
	// barelyListed is a list of values that stand without quotes or in double ones.
	barelyListed = regexp.MustCompile(`(?i)\b(enum(?:8|16)?|set)\s*\((?:"(?:[^"\\]|\\.|"")*(?:"|\\?$)|[^()"])*(?:\)|$)`)
	// oddlyListed is a list that is still there after both, which is cut with all that follows.
	oddlyListed = regexp.MustCompile(`(?i)\b(?:(enum(?:8|16)?)(?:\s*:|(?:\s+\w+)?\s*[(<\[{])|(set)\s*\()`)
)

// TypeAlone is a column's type without the values it lists, for a reader who may not have what the column holds: Enum8('open' = 1) is Enum8. Any other quoted part goes with them, such as a time zone.
func TypeAlone(kind string) string {
	if !strings.ContainsAny(kind, `'(<[{:`) {
		return kind
	}
	if strings.Contains(kind, `\`) {
		// Sources differ on whether a backslash hides the quote after it, so the list and all that follows goes
		if i := strings.IndexByte(kind, '\''); i >= 0 {
			kind = strings.TrimRight(kind[:i], " (")
		}
	}
	kind = barelyListed.ReplaceAllString(quotedInType.ReplaceAllString(kind, ""), "$1")
	if cut := oddlyListed.FindStringSubmatchIndex(kind); cut != nil {
		kind = kind[:max(cut[3], cut[5])]
	}
	return strings.TrimSpace(strings.ReplaceAll(kind, "()", ""))
}

// NotRead stands for the type of a column that is a schema nobody can read.
const NotRead = "schema not readable"

// anyJSON is how a document or a list of anything starts, and emptyJSON one with nothing in it.
var (
	anyJSON   = regexp.MustCompile(`^\s*[\[{]\s*["\[{]`)
	emptyJSON = regexp.MustCompile(`^\s*(?:\[\s*\]|\{\s*\})\s*$`)
)

// Unread reports whether a column of a schema is a whole value of it that Columns could not read, such as a sample row, which may hold anything a row does.
func Unread(schema map[string]string, c SchemaColumn) bool {
	raw, whole := schema[c.Name]
	kind := strings.TrimSpace(raw)
	if !whole || raw != c.Type || kind == "" || emptyJSON.MatchString(kind) {
		return false
	}
	return anyJSON.MatchString(kind) || (kind[0] == '[' || kind[0] == '{') && json.Valid([]byte(kind))
}

// Lists reports whether the column's type lists values.
func (c SchemaColumn) Lists() bool { return TypeAlone(c.Type) != c.Type }

func valuesOfType(kind string) []string {
	m := listedEnum.FindStringSubmatch(strings.TrimSpace(kind))
	if m == nil {
		return nil
	}
	var out []string
	for _, v := range listedValue.FindAllStringSubmatch(m[1], -1) {
		if strings.Contains(v[1], `\`) {
			return nil
		}
		out = append(out, strings.ReplaceAll(v[1], "''", "'"))
	}
	return out
}

// Columns are the columns an asset's schema describes, however its plugin stores them: a JSON list of columns, a JSON Schema, an Avro record, or one value for each column with its type. A list of columns goes before a document kept beside it, which describes the same fields once more. A value that is none of these is a column named by its key with the value as its type.
func Columns(schema map[string]string) []SchemaColumn {
	var listed, described, bare []SchemaColumn
	seen := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(schema)) {
		raw := strings.TrimSpace(schema[key])
		var doc any
		if raw != "" && (raw[0] == '[' || raw[0] == '{') && json.Unmarshal([]byte(raw), &doc) == nil {
			list, isList := doc.([]any)
			// MongoDB keeps a collection's indexes, which have names as well, beside its columns.
			if isList && key == "indexes" {
				continue
			}
			if isList && !isRecords(list) {
				if columns := listedColumns(raw); len(columns) > 0 {
					listed = append(listed, columns...)
					continue
				}
			} else if fields := readFields(doc); len(fields) > 0 {
				for _, c := range fields {
					// The answers of an API describe the same field one after another.
					if id := c.Name + "\x00" + c.Type; !seen[id] {
						seen[id] = true
						described = append(described, c)
					}
				}
				continue
			}
			if one, _ := doc.(map[string]any); firstText(one, "type") != "" {
				bare = append(bare, SchemaColumn{Name: key, Type: firstText(one, "type"), Comment: firstText(one, "description")})
				continue
			}
		}
		bare = append(bare, SchemaColumn{Name: key, Type: schema[key]})
	}
	if len(listed) > 0 {
		return listed
	}
	return append(described, bare...)
}

// listedColumns reads a JSON list of columns, by the names plugins give a column's name, type and comment. None when it is a list of anything else.
func listedColumns(raw string) []SchemaColumn {
	var list []map[string]any
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	var out []SchemaColumn
	for _, m := range list {
		c := SchemaColumn{
			Name:    firstText(m, "column_name", "name", "field", "column"),
			Type:    firstText(m, "data_type", "type", "column_type"),
			Comment: firstText(m, "comment", "description", "doc", "remarks"),
		}
		if c.Name == "" {
			continue
		}
		c.Values = valuesOfType(c.Type)
		if allowed, ok := m["allowed_values"].([]any); ok {
			c.Values = nil
			for _, v := range allowed {
				s, ok := v.(string)
				if !ok {
					// A list with a part left out is wrong
					c.Values = nil
					break
				}
				c.Values = append(c.Values, s)
			}
		}
		for _, key := range []string{"is_nullable", "nullable", "isNullable"} {
			switch v := m[key].(type) {
			case bool:
				c.Nullable = &v
			case string:
				if yes := strings.EqualFold(v, "yes") || strings.EqualFold(v, "true"); yes || strings.EqualFold(v, "no") || strings.EqualFold(v, "false") {
					c.Nullable = &yes
				}
			}
		}
		if c.Nullable == nil && nullableEnum.MatchString(c.Type) && len(c.Values) > 0 {
			nullable := true
			c.Nullable = &nullable
		}
		if required, ok := m["required"].(bool); ok && c.Nullable == nil {
			nullable := !required
			c.Nullable = &nullable
		}
		out = append(out, c)
	}
	return out
}

// PrimaryKey is the names of the columns that make up a table's primary key, or none when its source does not say.
func PrimaryKey(schema map[string]string) []string {
	var out []string
	for _, raw := range schema {
		var list []map[string]any
		if json.Unmarshal([]byte(raw), &list) != nil {
			continue
		}
		for _, m := range list {
			if part, _ := m["is_primary_key"].(bool); part {
				out = append(out, firstText(m, "column_name", "name", "field", "column"))
			}
		}
	}
	return out
}

func firstText(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// fieldReader collects the fields of one JSON Schema or Avro document.
type fieldReader struct {
	root any
	out  []SchemaColumn
	// named are the Avro types the document defines, which it uses again by name.
	named map[string]map[string]any
	// refs is where each reference of the document leads, and been the objects already read under a name.
	refs  map[string]map[string]any
	been  map[visit]bool
	steps int
	// plain reads a document as it is written, without bounds and without what a reference or a type's name leads to.
	plain bool
	// fields are out by the names that Fields gives them, and was the older name of each.
	fields []Field
	was    map[string]string
	// records are the names of the fields in each record of a document that lists several.
	records map[string][]string
	// cut is whether something was too deep to be read.
	cut bool
}

type visit struct {
	above  string
	object uintptr
}

func newFieldReader(doc any) *fieldReader {
	return &fieldReader{root: doc, named: map[string]map[string]any{}, refs: map[string]map[string]any{}, been: map[visit]bool{}, was: map[string]string{}}
}

func readFields(doc any) []SchemaColumn {
	r := newFieldReader(doc)
	r.define(doc)
	r.within("", doc, nil, 0)
	return r.out
}

// define keeps every Avro type of a document that has a name, by it and by its full name.
func (r *fieldReader) define(node any) {
	switch n := node.(type) {
	case []any:
		for _, one := range n {
			r.define(one)
		}
	case map[string]any:
		if name := firstText(n, "name"); name != "" && slices.Contains([]string{"record", "error", "enum", "fixed"}, firstText(n, "type")) {
			r.named[name] = n
			if space := firstText(n, "namespace"); space != "" {
				r.named[space+"."+name] = n
			}
		}
		for _, one := range n {
			r.define(one)
		}
	}
}

func (r *fieldReader) full() bool {
	return !r.plain && (len(r.out) >= maxSchemaFields || r.steps > maxSchemaSteps)
}

// tooDeep reports whether a type may be one that refers to itself. What is read as written ends by itself, but its names get longer with each step down.
func (r *fieldReader) tooDeep(depth int) bool {
	deep := !r.plain && depth > maxSchemaDepth || depth > 10*maxSchemaDepth
	r.cut = r.cut || deep
	return deep
}

// add keeps a column whose own name is the last part of its name after above. said are the parts of the document that describe it.
func (r *fieldReader) add(c SchemaColumn, above string, inside any, depth int, said ...map[string]any) {
	r.out = append(r.out, c)
	f := Field{Name: FieldPath(c.Name), Column: c, Said: said, was: lastPart(FieldPath(c.Name[len(above):]))}
	if before := r.was[FieldPath(strings.TrimSuffix(above, "."))]; before != "" {
		f.was = before + "." + f.was
	}
	r.was[f.Name] = f.was
	if len(said) > 0 && last(said)["allOf"] != nil {
		// The schema tab has no row for a field made of parts, only for what is in it
		r.was[f.Name] = r.was[FieldPath(strings.TrimSuffix(above, "."))]
	}
	r.fields = append(r.fields, f)
	r.within(c.Name+".", inside, nil, depth+1)
}

// within adds the fields node holds, each named after above: those of a record or an object, or of what an array or a union is made of. required are the fields that the object node is a part of says must be there.
func (r *fieldReader) within(above string, node any, required []any, depth int) {
	if r.steps++; r.tooDeep(depth) || r.full() {
		return
	}
	if union, ok := node.([]any); ok {
		for _, one := range union {
			r.within(above, one, required, depth+1)
		}
		return
	}
	n := r.resolve(node)
	if n == nil {
		return
	}
	here := visit{above, reflect.ValueOf(n).Pointer()}
	if r.been[here] {
		return
	}
	r.been[here] = true

	own, _ := n["required"].([]any)
	required = slices.Concat(required, own)
	if properties, ok := n["properties"].(map[string]any); ok {
		must := map[string]bool{}
		for _, name := range required {
			if name, ok := name.(string); ok {
				must[name] = true
			}
		}
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			if r.full() {
				return
			}
			p := r.resolve(properties[name])
			typ, null := r.jsonType(p, depth)
			nullable := null || !must[name]
			// A reference may have a description of its own beside it
			at, _ := properties[name].(map[string]any)
			c := SchemaColumn{Name: above + name, Type: typ, Comment: cmp.Or(firstText(at, "description"), firstText(p, "description")), Nullable: &nullable}
			if stated := statedType(c.Comment); stated != "" {
				c.Type, c.Comment = stated, ""
			}
			r.add(c, above, p, depth, r.saying(at)...)
		}
	}
	if fields, ok := n["fields"].([]any); ok {
		for _, f := range fields {
			field, _ := f.(map[string]any)
			name := firstText(field, "name")
			if name == "" {
				continue
			}
			if r.full() {
				return
			}
			typ, nullable := r.avroType(field["type"], depth)
			r.add(SchemaColumn{Name: above + name, Type: typ, Comment: firstText(field, "doc", "description"), Nullable: &nullable}, above, field["type"], depth, r.saying(field)...)
		}
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		if parts, ok := n[key].([]any); ok {
			r.within(above, parts, required, depth)
		}
	}
	// AsyncAPI wraps a schema of another kind than its own with the name of its format.
	if firstText(n, "schemaFormat") != "" {
		r.within(above, n["schema"], nil, depth+1)
	}
	r.within(above, n["type"], nil, depth+1)
	each := above
	if name, ok := strings.CutSuffix(above, "."); ok {
		each = name + "[]."
	}
	r.within(each, n["items"], nil, depth+1)
	r.within(each, n["values"], nil, depth+1)
}

// resolve is node, or what it refers to within the same document or by an Avro name. nil when it is no object.
func (r *fieldReader) resolve(node any) map[string]any {
	if name, ok := node.(string); ok {
		return r.named[name]
	}
	n, _ := node.(map[string]any)
	if r.plain {
		return n
	}
	for range maxSchemaDepth {
		at := r.follow(n)
		if at == nil {
			return n
		}
		n = at
	}
	return n
}

// follow is what the reference in n leads to within the same document, or nil when there is none.
func (r *fieldReader) follow(n map[string]any) map[string]any {
	ref := firstText(n, "$ref")
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok || r.plain {
		return nil
	}
	at, known := r.refs[ref]
	if !known {
		at, _ = r.root.(map[string]any)
		for part := range strings.SplitSeq(path, "/") {
			if at, _ = at[strings.NewReplacer("~1", "/", "~0", "~").Replace(part)].(map[string]any); at == nil {
				break
			}
		}
		r.refs[ref] = at
	}
	return at
}

// jsonType is a JSON Schema property's type in the words a table's column has, and whether it may be null.
func (r *fieldReader) jsonType(p map[string]any, depth int) (typ string, null bool) {
	if r.steps++; r.tooDeep(depth) || r.full() {
		return "", false
	}
	var types []string
	join := func(t string, isNull bool) {
		null = null || isNull || t == "null"
		if t != "" && t != "null" && !slices.Contains(types, t) {
			types = append(types, t)
		}
	}
	switch t := p["type"].(type) {
	case string:
		join(t, false)
	case []any:
		for _, one := range t {
			s, _ := one.(string)
			join(s, false)
		}
	default:
		for _, key := range []string{"allOf", "anyOf", "oneOf"} {
			parts, _ := p[key].([]any)
			for _, one := range parts {
				join(r.jsonType(r.resolve(one), depth+1))
			}
		}
		if len(types) == 0 && p["properties"] != nil {
			join("object", false)
		}
	}
	typ = strings.Join(types, " or ")
	switch {
	case typ == "array":
		item := r.resolve(p["items"])
		of, _ := r.jsonType(item, depth+1)
		if of = cmp.Or(statedType(firstText(item, "description")), of); of != "" {
			typ += " of " + of
		}
	case typ == "string" && firstText(p, "contentEncoding") == "base64":
		typ = "bytes"
	case typ == "string":
		// A date in JSON is written as a string, but its column is compared as a date.
		switch format := firstText(p, "format"); format {
		case "date-time":
			typ = "datetime"
		case "date", "time":
			typ = format
		}
	}
	return typ, null
}

// statedType is the type the BigQuery plugin says in a property's description when JSON has none for it, or empty for any other description.
func statedType(description string) string {
	switch description {
	case "Numeric value as string to preserve precision":
		return "numeric"
	case "Geography in WKT format":
		return "geography"
	}
	typ, _ := strings.CutPrefix(description, "BigQuery type: ")
	if typ == description {
		return ""
	}
	return strings.ToLower(typ)
}

// avroType is an Avro field's type, and whether it may be null.
func (r *fieldReader) avroType(t any, depth int) (typ string, null bool) {
	if r.steps++; r.tooDeep(depth) || r.full() {
		return "", false
	}
	switch t := t.(type) {
	case string:
		if n := r.named[t]; n != nil {
			return firstText(n, "type"), false
		}
		return t, t == "null"
	case []any:
		var types []string
		for _, one := range t {
			if s, isNull := r.avroType(one, depth+1); isNull {
				null = true
			} else if s != "" {
				types = append(types, s)
			}
		}
		return strings.Join(types, " or "), null
	case map[string]any:
		if logical := firstText(t, "logicalType"); logical != "" {
			return logical, false
		}
		inner, _ := r.avroType(t["type"], depth+1)
		of := ""
		switch inner {
		case "array":
			of, _ = r.avroType(t["items"], depth+1)
		case "map":
			of, _ = r.avroType(t["values"], depth+1)
		}
		if of != "" {
			inner += " of " + of
		}
		return inner, false
	}
	return "", false
}

// isRecords reports whether a JSON list is the Avro records a topic may carry, and not columns.
func isRecords(list []any) bool {
	return slices.ContainsFunc(list, func(one any) bool {
		record, _ := one.(map[string]any)
		_, ok := record["fields"].([]any)
		return ok && firstText(record, "type") == "record"
	})
}
