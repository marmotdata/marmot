package asset

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// Bounds on what is read out of one nested schema document, past what a person would model: it is whatever a source holds, and a type that refers to itself has no end.
const (
	maxSchemaDepth  = 6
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
}

// Columns are the columns an asset's schema describes, however its plugin stores them: a JSON list of columns, a JSON Schema, an Avro record, or one value for each column with its type. A list of columns goes before a document kept beside it, which describes the same fields once more. A value that is none of these is a column named by its key with the value as its type.
func Columns(schema map[string]string) []SchemaColumn {
	var listed, described, bare []SchemaColumn
	seen := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(schema)) {
		raw := strings.TrimSpace(schema[key])
		if strings.HasPrefix(raw, "[") {
			// MongoDB keeps a collection's indexes, which have names as well, beside its columns.
			if key == "indexes" {
				continue
			}
			if columns := listedColumns(raw); len(columns) > 0 {
				listed = append(listed, columns...)
				continue
			}
		}
		var doc map[string]any
		if strings.HasPrefix(raw, "{") && json.Unmarshal([]byte(raw), &doc) == nil {
			r := fieldReader{root: doc}
			r.within("", doc, 0)
			if len(r.out) > 0 {
				for _, c := range r.out {
					// The answers of an API describe the same field one after another.
					if id := c.Name + "\x00" + c.Type; !seen[id] {
						seen[id] = true
						described = append(described, c)
					}
				}
				continue
			}
			if typ, _ := doc["type"].(string); typ != "" {
				bare = append(bare, SchemaColumn{Name: key, Type: typ, Comment: firstText(doc, "description")})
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
		if required, ok := m["required"].(bool); ok && c.Nullable == nil {
			nullable := !required
			c.Nullable = &nullable
		}
		out = append(out, c)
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
	root  map[string]any
	out   []SchemaColumn
	steps int
}

func (r *fieldReader) add(c SchemaColumn, inside any, depth int) {
	if len(r.out) < maxSchemaFields {
		r.out = append(r.out, c)
		r.within(c.Name+".", inside, depth+1)
	}
}

// within adds the fields node holds, each named after above: those of a record or an object, or of what an array or a union is made of.
func (r *fieldReader) within(above string, node any, depth int) {
	if r.steps++; depth > maxSchemaDepth || r.steps > maxSchemaSteps {
		return
	}
	if union, ok := node.([]any); ok {
		for _, one := range union {
			r.within(above, one, depth+1)
		}
		return
	}
	n := r.resolve(node)
	if n == nil {
		return
	}
	if properties, ok := n["properties"].(map[string]any); ok {
		required, _ := n["required"].([]any)
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			p := r.resolve(properties[name])
			typ, null := r.jsonType(p, depth)
			nullable := null || !slices.Contains(required, any(name))
			c := SchemaColumn{Name: above + name, Type: typ, Comment: firstText(p, "description"), Nullable: &nullable}
			if stated := statedType(c.Comment); stated != "" {
				c.Type, c.Comment = stated, ""
			}
			r.add(c, p, depth)
		}
	}
	if fields, ok := n["fields"].([]any); ok {
		for _, f := range fields {
			field, _ := f.(map[string]any)
			name := firstText(field, "name")
			if name == "" {
				continue
			}
			typ, nullable := avroType(field["type"], depth)
			r.add(SchemaColumn{Name: above + name, Type: typ, Comment: firstText(field, "doc", "description"), Nullable: &nullable}, field["type"], depth)
		}
	}
	if parts, ok := n["allOf"].([]any); ok {
		r.within(above, parts, depth)
	}
	r.within(above, n["type"], depth+1)
	each := above
	if name, ok := strings.CutSuffix(above, "."); ok {
		each = name + "[]."
	}
	r.within(each, n["items"], depth+1)
	r.within(each, n["values"], depth+1)
}

// resolve is node, or what it refers to within the same document. nil when it is no object.
func (r *fieldReader) resolve(node any) map[string]any {
	n, _ := node.(map[string]any)
	for range maxSchemaDepth {
		path, ok := strings.CutPrefix(firstText(n, "$ref"), "#/")
		if !ok {
			return n
		}
		at := r.root
		for part := range strings.SplitSeq(path, "/") {
			at, _ = at[strings.NewReplacer("~1", "/", "~0", "~").Replace(part)].(map[string]any)
		}
		if at == nil {
			return n
		}
		n = at
	}
	return n
}

// jsonType is a JSON Schema property's type in the words a table's column has, and whether it may be null.
func (r *fieldReader) jsonType(p map[string]any, depth int) (typ string, null bool) {
	switch t := p["type"].(type) {
	case string:
		typ = t
	case []any:
		var types []string
		for _, one := range t {
			if s, _ := one.(string); s == "null" {
				null = true
			} else if s != "" {
				types = append(types, s)
			}
		}
		typ = strings.Join(types, " or ")
	default:
		if p["properties"] != nil || p["allOf"] != nil {
			typ = "object"
		}
	}
	switch {
	case typ == "array" && depth < maxSchemaDepth:
		item := r.resolve(p["items"])
		of, _ := r.jsonType(item, depth+1)
		if stated := statedType(firstText(item, "description")); stated != "" {
			of = stated
		}
		if of != "" {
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
func avroType(t any, depth int) (typ string, null bool) {
	if depth > maxSchemaDepth {
		return "", false
	}
	switch t := t.(type) {
	case string:
		return t, t == "null"
	case []any:
		var types []string
		for _, one := range t {
			if s, isNull := avroType(one, depth+1); isNull {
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
		inner, _ := avroType(t["type"], depth+1)
		of := ""
		switch inner {
		case "array":
			of, _ = avroType(t["items"], depth+1)
		case "map":
			of, _ = avroType(t["values"], depth+1)
		}
		if of != "" {
			inner += " of " + of
		}
		return inner, false
	}
	return "", false
}
