package datacontract

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// document is one file decoded into plain JSON values, with the line each value starts on so an error can point at it.
type document struct {
	file  string
	value any
	lines map[string]int
}

// parseDocument decodes a YAML or JSON file, which YAML reads too, into JSON values: objects, arrays, strings, json.Number, booleans and nil. Timestamps and other tagged scalars stay the strings they were written as, because the schemas describe them as strings. Only the first document of a multi-document file is read.
func parseDocument(name string, data []byte) (*document, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("%s: %s", name, strings.TrimPrefix(err.Error(), "yaml: "))
	}
	d := &document{file: name, lines: map[string]int{}}
	if root.Kind == 0 {
		return d, nil
	}
	v, err := d.convert(&root, "", 0)
	if err != nil {
		return nil, err
	}
	d.value = v
	return d, nil
}

// maxDepth bounds how deep a document may nest, so a hostile file cannot exhaust the stack.
const maxDepth = 64

func (d *document) convert(n *yaml.Node, pointer string, depth int) (any, error) {
	if depth > maxDepth {
		return nil, d.errorf(pointer, "nests deeper than %d levels", maxDepth)
	}
	if _, ok := d.lines[pointer]; !ok {
		d.lines[pointer] = n.Line
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return d.convert(n.Content[0], pointer, depth+1)
	case yaml.AliasNode:
		return d.convert(n.Alias, pointer, depth+1)
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			if _, dup := out[key]; dup {
				return nil, fmt.Errorf("%s line %d: key %q appears twice", d.file, n.Content[i].Line, key)
			}
			child := pointer + "/" + escapePointer(key)
			d.lines[child] = n.Content[i].Line
			v, err := d.convert(n.Content[i+1], child, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
		return out, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for i, item := range n.Content {
			v, err := d.convert(item, fmt.Sprintf("%s/%d", pointer, i), depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!null":
			return nil, nil
		case "!!bool":
			var b bool
			if err := n.Decode(&b); err != nil {
				return nil, d.errorf(pointer, "%v", err)
			}
			return b, nil
		case "!!int", "!!float":
			var i int64
			if n.ShortTag() == "!!int" && n.Decode(&i) == nil {
				return json.Number(strconv.FormatInt(i, 10)), nil
			}
			var f float64
			if err := n.Decode(&f); err != nil {
				return nil, d.errorf(pointer, "%v", err)
			}
			if math.IsInf(f, 0) || math.IsNaN(f) {
				return nil, d.errorf(pointer, "%s is not a number JSON can hold", n.Value)
			}
			return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
		default:
			return n.Value, nil
		}
	}
	return nil, d.errorf(pointer, "cannot read this value")
}

// line is the line of the value at a JSON pointer, or of the nearest value above it.
func (d *document) line(pointer string) int {
	for {
		if l, ok := d.lines[pointer]; ok {
			return l
		}
		i := strings.LastIndex(pointer, "/")
		if i < 0 {
			return 0
		}
		pointer = pointer[:i]
	}
}

func (d *document) errorf(pointer, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if l := d.line(pointer); l > 0 {
		return fmt.Errorf("%s line %d: %s", d.file, l, msg)
	}
	return fmt.Errorf("%s: %s", d.file, msg)
}

// decode copies the document into a typed value through JSON.
func (d *document) decode(out any) error {
	b, err := json.Marshal(d.value)
	if err != nil {
		return fmt.Errorf("%s: %w", d.file, err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s: %w", d.file, err)
	}
	return nil
}

func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// kindOf reads the top-level kind and apiVersion of a decoded document; both are empty for a document that is not an object.
func (d *document) kindOf() (kind, apiVersion string) {
	m, ok := d.value.(map[string]any)
	if !ok {
		return "", ""
	}
	kind, _ = m["kind"].(string)
	apiVersion, _ = m["apiVersion"].(string)
	return kind, apiVersion
}
