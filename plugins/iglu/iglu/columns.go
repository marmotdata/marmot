package iglu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// maxEnumValues is how many enum values a field keeps; longer lists are cut and marked truncated.
	maxEnumValues = 25
	// maxDepth is how deep nested objects are followed.
	maxDepth = 8
	// maxColumns caps the fields one schema gives, so a generated schema cannot flood the catalog.
	maxColumns = 1000
)

// column is one field of a schema's latest version. Examples and defaults are never copied, since they can hold real payloads.
type column struct {
	Name          string   `json:"column_name"`
	DataType      string   `json:"data_type"`
	Nullable      bool     `json:"is_nullable"`
	Description   string   `json:"description,omitempty"`
	Enum          []string `json:"enum,omitempty"`
	EnumTruncated bool     `json:"enum_truncated,omitempty"`
	MaxLength     *int     `json:"max_length,omitempty"`
	Format        string   `json:"format,omitempty"`
}

// node is the part of a JSON Schema the plugin reads. Everything else, examples and defaults included, is ignored.
type node struct {
	Type        json.RawMessage   `json:"type"`
	Description string            `json:"description"`
	Enum        []json.RawMessage `json:"enum"`
	MaxLength   *int              `json:"maxLength"`
	Format      string            `json:"format"`
	Properties  json.RawMessage   `json:"properties"`
	Required    []string          `json:"required"`
	Items       json.RawMessage   `json:"items"`
	AnyOf       []json.RawMessage `json:"anyOf"`
	OneOf       []json.RawMessage `json:"oneOf"`
}

// flattenColumns turns a JSON Schema's properties into fields, nested objects as dotted paths, in the order the schema declares them.
func flattenColumns(schema json.RawMessage) ([]column, error) {
	var root node
	if err := json.Unmarshal(schema, &root); err != nil {
		return nil, fmt.Errorf("reading the schema: %w", err)
	}
	cols := []column{}
	if err := appendProperties(&cols, root, "", false, 0); err != nil {
		return nil, err
	}
	return cols, nil
}

func appendProperties(cols *[]column, parent node, prefix string, parentNullable bool, depth int) error {
	if len(parent.Properties) == 0 || depth >= maxDepth {
		return nil
	}
	keys, props, err := orderedObject(parent.Properties)
	if err != nil {
		return fmt.Errorf("reading properties of %q: %w", strings.TrimSuffix(prefix, "."), err)
	}
	required := map[string]bool{}
	for _, r := range parent.Required {
		required[r] = true
	}
	for _, key := range keys {
		if len(*cols) >= maxColumns {
			return nil
		}
		var n node
		if err := json.Unmarshal(props[key], &n); err != nil {
			// A property that is not an object, such as true in draft 6, says nothing about its shape.
			n = node{}
		}
		types := n.types()
		nullable := parentNullable || !required[key] || types["null"]
		col := column{Name: prefix + key, DataType: n.dataType(types), Nullable: nullable, Description: strings.TrimSpace(n.Description), MaxLength: n.MaxLength, Format: n.Format}
		col.Enum, col.EnumTruncated = n.enumValues()
		*cols = append(*cols, col)

		switch {
		case len(n.Properties) > 0:
			if err := appendProperties(cols, n, col.Name+".", nullable, depth+1); err != nil {
				return err
			}
		case len(n.Items) > 0:
			var item node
			if json.Unmarshal(n.Items, &item) == nil && len(item.Properties) > 0 {
				if err := appendProperties(cols, item, col.Name+".", true, depth+1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// types is the set of JSON types a node allows, from type or from the members of anyOf and oneOf.
func (n node) types() map[string]bool {
	out := map[string]bool{}
	var one string
	var many []string
	switch {
	case json.Unmarshal(n.Type, &one) == nil && one != "":
		out[one] = true
	case json.Unmarshal(n.Type, &many) == nil:
		for _, t := range many {
			out[t] = true
		}
	}
	if len(out) == 0 {
		for _, raw := range append(append([]json.RawMessage{}, n.AnyOf...), n.OneOf...) {
			var member node
			if json.Unmarshal(raw, &member) == nil {
				for t := range member.types() {
					out[t] = true
				}
			}
		}
	}
	for _, v := range n.Enum {
		if string(bytes.TrimSpace(v)) == "null" {
			out["null"] = true
		}
	}
	return out
}

// dataType names a node's type: its JSON types other than null joined by |, arrays as array<item type>, and object for a node with properties but no type.
func (n node) dataType(types map[string]bool) string {
	var names []string
	for _, t := range []string{"string", "integer", "number", "boolean", "object", "array"} {
		if !types[t] {
			continue
		}
		if t == "array" {
			item := "any"
			var in node
			if json.Unmarshal(n.Items, &in) == nil {
				if it := in.dataType(in.types()); it != "" {
					item = it
				}
			}
			t = "array<" + item + ">"
		}
		names = append(names, t)
	}
	switch {
	case len(names) > 0:
		return strings.Join(names, "|")
	case len(n.Properties) > 0:
		return "object"
	case types["null"]:
		return "null"
	}
	return "any"
}

// enumValues renders a node's enum, capped at maxEnumValues, leaving out null.
func (n node) enumValues() ([]string, bool) {
	var out []string
	for _, raw := range n.Enum {
		if string(bytes.TrimSpace(raw)) == "null" {
			continue
		}
		if len(out) == maxEnumValues {
			return out, true
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			out = append(out, s)
			continue
		}
		out = append(out, string(bytes.TrimSpace(raw)))
	}
	return out, false
}

// orderedObject reads a JSON object's keys in document order with their values.
func orderedObject(raw json.RawMessage) ([]string, map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, nil, fmt.Errorf("not an object")
	}
	var keys []string
	values := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		key, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		if _, seen := values[key]; !seen {
			keys = append(keys, key)
		}
		values[key] = v
	}
	return keys, values, nil
}

// topLevelNames are the names of a schema's top-level fields, which together fill the one warehouse column Snowplow loads the schema into.
func topLevelNames(cols []column) []string {
	out := []string{}
	for _, c := range cols {
		if !strings.Contains(c.Name, ".") {
			out = append(out, c.Name)
		}
	}
	return out
}
