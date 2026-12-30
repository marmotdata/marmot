package assistant

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// callChecker holds a call's input to the schema its tool was offered with, so a call the model got wrong runs nothing and the model hears exactly what to change. Qwen and gpt-oss both sent values of the wrong type, and values outside an enum, which a tool would otherwise read as something else or as nothing.
type callChecker struct {
	tools    []llm.ToolDef
	compiled map[string]*jsonschema.Schema
}

func newCallChecker(tools []llm.ToolDef) *callChecker {
	return &callChecker{tools: tools, compiled: map[string]*jsonschema.Schema{}}
}

// problems is what is wrong with a call's input, one line each, or nothing when it fits. A tool it was not offered, or one with no schema, has nothing to check here: the tool itself answers those.
func (c *callChecker) problems(call llm.ToolCall) []string {
	schema := c.schema(call.Name)
	if schema == nil {
		return nil
	}
	input := call.Input
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage("{}")
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(input))
	if err != nil {
		return []string{"the input is not JSON"}
	}
	err = schema.Validate(inst)
	if err == nil {
		return nil
	}
	ve, ok := err.(*jsonschema.ValidationError) //nolint:errorlint // Validate returns this type itself, never wrapped
	if !ok {
		return []string{oneLine(err.Error())}
	}
	var out []string
	var walk func(u jsonschema.OutputUnit)
	walk = func(u jsonschema.OutputUnit) {
		if u.Error != nil && len(u.Errors) == 0 {
			at := u.InstanceLocation
			if at == "" {
				at = "the input"
			}
			line := fmt.Sprintf("%s: %s", at, oneLine(u.Error.String()))
			if e, ok := u.Error.Kind.(*kind.Enum); ok {
				line = fmt.Sprintf("%s: %s", at, notAllowed(call.Name, u.InstanceLocation, e))
			}
			if !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
		for _, e := range u.Errors {
			walk(e)
		}
	}
	walk(*ve.BasicOutput())
	if len(out) == 0 {
		out = []string{oneLine(ve.Error())}
	}
	return out
}

// schema is a tool's input schema compiled once a turn, or nil when there is nothing to check it against.
func (c *callChecker) schema(name string) *jsonschema.Schema {
	if s, ok := c.compiled[name]; ok {
		return s
	}
	c.compiled[name] = nil
	i := slices.IndexFunc(c.tools, func(d llm.ToolDef) bool { return d.Name == name })
	if i < 0 || c.tools[i].Schema == nil {
		return nil
	}
	def := c.tools[i]
	doc := map[string]any{"type": "object", "properties": def.Schema}
	if len(def.Required) > 0 {
		doc["required"] = def.Required
	}
	// Through JSON, so the compiler sees plain values whatever Go types the schema was built from
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil
	}
	parsed, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	compiler := jsonschema.NewCompiler()
	// A URL of its own, so no file path of the server's reaches an error the model reads
	url := "urn:marmot:tool:" + name
	if err := compiler.AddResource(url, parsed); err != nil {
		return nil
	}
	s, err := compiler.Compile(url)
	if err != nil {
		return nil
	}
	c.compiled[name] = s
	return s
}

// misfit is what the model hears for a call whose input did not fit its tool: nothing ran, what was wrong, and that it may make the call again.
func misfit(name string, problems []string, shapes string) spoken {
	return told("Your call to %s did not fit its input schema, so nothing ran. This is what did not fit:\n%s\nMake the call again with input that fits it.", name, inTag(strings.Join(problems, "; ")+"."+shapes))
}

// lacking is what the model hears for a call without something its tool needs.
func lacking(name string, missing []string, shapes string) spoken {
	said := told("Your call to %s left out %s, which it needs, so nothing ran. Make the call again with them.", name, missing)
	if shapes != "" {
		said = said.and(told(" This is what they take:\n%s", inTag(strings.TrimSpace(shapes))))
	}
	return said
}

// notAllowed says a value is not one its field allows, naming the values when they are few. call_api's operation allows every operation, too many to list, so it names the operation meant, or the nearest.
func notAllowed(tool, at string, e *kind.Enum) string {
	// Only a value that is a name is worth repeating
	msg := "it is not one of the values it allows"
	if got, ok := e.Got.(string); ok && fieldName.MatchString(got) {
		msg = fmt.Sprintf("%q is not one of the values it allows", got)
	}
	if tool == toolCallAPI && at == "/operation" {
		name, _ := e.Got.(string)
		if ops, list, err := Operations(); err == nil {
			if op := lookupOperation(ops, list, name); op != nil {
				return msg + fmt.Sprintf("; use the operation's exact name, %s", op.Name)
			}
		}
		if near := nearOperations(name); len(near) > 0 {
			return msg + "; the nearest are " + strings.Join(near, ", ") + ", and find_operation finds the one you need"
		}
		return msg + "; find_operation finds the one you need"
	}
	if len(e.Want) > 0 && len(e.Want) <= 12 {
		want := make([]string, len(e.Want))
		for i, w := range e.Want {
			b, _ := json.Marshal(w) //nolint:errchkjson // a value from the tool's own schema
			want[i] = string(b)
		}
		msg += ": " + strings.Join(want, ", ")
	}
	return msg
}
