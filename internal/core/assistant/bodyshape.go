package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// maxShapeRunes bounds the shape an error writes out for the model; past it the rest of the body is elided.
const maxShapeRunes = 600

// checkBody checks a call's body against its operation's schema before it becomes a card: the body is an object, every required field is there, no top-level field is unknown when the schema lists its fields, and each value has its field's type and one of its listed values. A body the API would refuse, or worse take and ignore, never reaches the person to approve. The error names the expected shape and gives a minimal example built from the schema.
func checkBody(raw []byte, schema json.RawMessage) error {
	var s map[string]any
	if json.Unmarshal(schema, &s) != nil || len(s) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body any
	if err := dec.Decode(&body); err != nil {
		return errors.New("the body is not valid JSON")
	}
	if problem := checkValue(body, s, "", true); problem != "" {
		return fmt.Errorf("%s. %s", problem, expectedShape(s))
	}
	return nil
}

// expectedShape is the sentence an error ends with: the body's shape and a minimal example of it.
func expectedShape(schema map[string]any) string {
	ex := plainJSON(exampleValue(schema, "body", 0))
	shape := []rune(shapeOf(schema, 0))
	if len(shape) > maxShapeRunes {
		shape = append(shape[:maxShapeRunes], []rune("…")...)
	}
	return fmt.Sprintf("The body must be %s, for example %s", string(shape), ex)
}

// checkValue is what is wrong with value against schema, or nothing. top is the body itself, the only level whose unknown fields are refused: deeper objects may carry keys their schema does not list.
func checkValue(value any, schema map[string]any, path string, top bool) string {
	if value == nil || schema == nil {
		return ""
	}
	name := path
	if name == "" {
		name = "the body"
	}
	switch typ, _ := schema["type"].(string); typ {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s must be an object", name)
		}
		props, _ := schema["properties"].(map[string]any)
		for _, r := range stringList(schema["required"]) {
			if v, ok := obj[r]; !ok || v == nil {
				return fmt.Sprintf("%s is required", join(path, r))
			}
		}
		extra, open := schema["additionalProperties"]
		closed := !open || extra == false
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if p, ok := props[k].(map[string]any); ok {
				if problem := checkValue(obj[k], p, join(path, k), false); problem != "" {
					return problem
				}
				continue
			}
			if top && closed && len(props) > 0 {
				return fmt.Sprintf("the body has no field %q", k)
			}
			if p, ok := extra.(map[string]any); ok {
				if problem := checkValue(obj[k], p, join(path, k), false); problem != "" {
					return problem
				}
			}
		}
	case "array":
		list, ok := value.([]any)
		if !ok {
			return fmt.Sprintf("%s must be an array", name)
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for i, item := range list {
				if problem := checkValue(item, items, fmt.Sprintf("%s[%d]", name, i), false); problem != "" {
					return problem
				}
			}
		}
	case "string":
		str, ok := value.(string)
		if !ok {
			return fmt.Sprintf("%s must be a string", name)
		}
		if enum := stringList(schema["enum"]); len(enum) > 0 && !slices.Contains(enum, str) {
			return fmt.Sprintf("%s must be one of %s, not %q", name, strings.Join(enum, ", "), str)
		}
	case "integer":
		n, ok := value.(json.Number)
		if _, err := n.Int64(); !ok || err != nil {
			return fmt.Sprintf("%s must be a whole number", name)
		}
	case "number":
		if _, ok := value.(json.Number); !ok {
			return fmt.Sprintf("%s must be a number", name)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Sprintf("%s must be true or false", name)
		}
	}
	return ""
}

// shapeOf writes a schema out briefly, such as {preferences: {language: string, theme: light|dark|auto}}.
func shapeOf(schema map[string]any, depth int) string {
	if enum := stringList(schema["enum"]); len(enum) > 0 {
		return strings.Join(enum, "|")
	}
	switch typ, _ := schema["type"].(string); typ {
	case "object":
		props, _ := schema["properties"].(map[string]any)
		if len(props) == 0 {
			if extra, ok := schema["additionalProperties"].(map[string]any); ok {
				return "{<key>: " + shapeOf(extra, depth+1) + "}"
			}
			return "{...}"
		}
		if depth >= 3 {
			return "{...}"
		}
		required := stringList(schema["required"])
		names := make([]string, 0, len(props))
		for k := range props {
			names = append(names, k)
		}
		// Required fields first, so a shape cut short still names them.
		sort.Slice(names, func(i, j int) bool {
			ri, rj := slices.Contains(required, names[i]), slices.Contains(required, names[j])
			if ri != rj {
				return ri
			}
			return names[i] < names[j]
		})
		parts := make([]string, 0, len(names))
		for _, k := range names {
			p, _ := props[k].(map[string]any)
			label := k
			if !slices.Contains(required, k) {
				label += "?"
			}
			parts = append(parts, label+": "+shapeOf(p, depth+1))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case "array":
		if items, ok := schema["items"].(map[string]any); ok {
			return "[" + shapeOf(items, depth+1) + "]"
		}
		return "[...]"
	case "":
		return "any"
	default:
		return typ
	}
}

// exampleValue is a minimal value that satisfies schema: an object has its required fields, or when it has none, its first two at the top of the body and the one field most likely meant below it, so the example always shows where values go.
func exampleValue(schema map[string]any, name string, depth int) any {
	if schema == nil {
		return "<" + name + ">"
	}
	typ, _ := schema["type"].(string)
	if ex, ok := schema["example"]; ok && typ != "object" && typ != "array" {
		return ex
	}
	if enum := stringList(schema["enum"]); len(enum) > 0 {
		return enum[0]
	}
	switch typ {
	case "object":
		out := map[string]any{}
		if depth >= maxSchemaDepth {
			return out
		}
		props, _ := schema["properties"].(map[string]any)
		names := stringList(schema["required"])
		switch {
		case len(names) > 0:
		case depth == 0:
			// A body with no required fields shows its first two, as find_operation always has, and leaves objects in them empty.
			names = sortedKeys(props)
			if len(names) > 2 {
				names = names[:2]
			}
			for _, k := range names {
				p, _ := props[k].(map[string]any)
				if t, _ := p["type"].(string); t == "object" {
					out[k] = map[string]any{}
				} else {
					out[k] = exampleValue(p, k, depth+1)
				}
			}
			return out
		default:
			if pick := likelyField(props); pick != "" {
				names = []string{pick}
			}
		}
		for _, k := range names {
			p, _ := props[k].(map[string]any)
			out[k] = exampleValue(p, k, depth+1)
		}
		if len(props) == 0 {
			if extra, ok := schema["additionalProperties"].(map[string]any); ok {
				out["<key>"] = exampleValue(extra, "value", depth+1)
			}
		}
		return out
	case "array":
		items, _ := schema["items"].(map[string]any)
		return []any{exampleValue(items, name, depth+1)}
	case "boolean":
		return true
	case "integer", "number":
		return 1
	default:
		return "<" + name + ">"
	}
}

// likelyField picks the field an example of an object with no required fields shows: one whose values are listed or given an example, else the first by name.
func likelyField(props map[string]any) string {
	names := sortedKeys(props)
	for _, k := range names {
		p, _ := props[k].(map[string]any)
		if _, ok := p["enum"]; ok {
			return k
		}
	}
	for _, k := range names {
		p, _ := props[k].(map[string]any)
		if _, ok := p["example"]; ok {
			return k
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

// exampleBody is a minimal body for an operation, or nil when it takes none.
func exampleBody(op *Operation) any {
	if len(op.Body) == 0 {
		return nil
	}
	var s map[string]any
	if json.Unmarshal(op.Body, &s) != nil {
		return map[string]any{}
	}
	return exampleValue(s, "body", 0)
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// plainJSON is v as compact JSON with <, > and & left as they are, which is how the model reads and writes it.
func plainJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) //nolint:errcheck // plain values always encode
	return strings.TrimSpace(b.String())
}

func join(path, field string) string {
	if path == "" {
		return field
	}
	return path + "." + field
}

func stringList(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
