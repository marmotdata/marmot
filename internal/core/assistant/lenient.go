package assistant

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Small models get a call's shape wrong in ways that leave no doubt what they meant: gpt-oss sent chart as "bar" beside a statement that was right, and was refused until it gave up and made the answer up. A lookup is therefore run without an optional field that does not fit, and told so. A field it needs is never guessed at, and nor is anything about a call that may change something.

// fitted is a call to a lookup with what it got slightly wrong put right: a value in the wrong wrapping is unwrapped, and an optional field that still does not fit is left out. note says what was left out, for the model.
func (c *callChecker) fitted(call llm.ToolCall) (fit llm.ToolCall, note string) {
	i := slices.IndexFunc(c.tools, func(d llm.ToolDef) bool { return d.Name == call.Name })
	if i < 0 || !isLookup(call.Name) {
		return call, ""
	}
	def := c.tools[i]
	var in map[string]json.RawMessage
	if json.Unmarshal(call.Input, &in) != nil || len(in) == 0 {
		return call, ""
	}
	fit = call
	changed := false
	set := func() {
		fit.Input, _ = json.Marshal(in) //nolint:errchkjson // values just read from JSON
	}
	var left []string
	for _, name := range slices.Sorted(maps.Keys(in)) {
		if _, takes := def.Schema[name]; !takes && len(def.Schema) > 0 {
			left = append(left, plainField(name)+" (it takes no such field)")
			delete(in, name)
			changed = true
			continue
		}
		if len(c.wrong(call.Name, name, in[name])) == 0 {
			continue
		}
		if v, ok := unwrapped(def.Schema[name], in[name]); ok && len(c.wrong(call.Name, name, v)) == 0 {
			in[name], changed = v, true
			continue
		}
		if slices.Contains(def.Required, name) {
			continue
		}
		left = append(left, fmt.Sprintf("%s (%s)", name, strings.Join(c.wrong(call.Name, name, in[name]), "; ")))
		delete(in, name)
		changed = true
	}
	if changed {
		set()
	}
	if len(left) > 0 {
		note = fmt.Sprintf("\n\n[%s ran without %s, which it does not need.]", call.Name, strings.Join(left, " and "))
	}
	return fit, note
}

// fieldName is what the name of a field looks like.
var fieldName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,40}$`)

// plainField names a field the model made up. The note on a call stands outside the data tag, so anything that is not a name is not repeated there.
func plainField(name string) string {
	if fieldName.MatchString(name) {
		return name
	}
	return "one of its fields"
}

// wrong is what does not fit in one field of a call.
func (c *callChecker) wrong(tool, field string, value json.RawMessage) []string {
	raw, err := json.Marshal(map[string]json.RawMessage{field: value})
	if err != nil {
		return []string{"it is not JSON"}
	}
	var out []string
	for _, p := range c.problems(llm.ToolCall{Name: tool, Input: raw}) {
		if rest, ok := strings.CutPrefix(p, "/"+field); ok {
			out = append(out, strings.TrimLeft(rest, ": "))
		}
	}
	return out
}

// unwrapped is a value in the type its field takes: a number or an object written as a string, or one value where a list is wanted.
func unwrapped(schema any, value json.RawMessage) (json.RawMessage, bool) {
	raw, _ := json.Marshal(schema) //nolint:errchkjson // a tool's own schema
	var s struct {
		Type any `json:"type"`
	}
	_ = json.Unmarshal(raw, &s) //nolint:errcheck // a schema with no type takes no unwrapping
	takes := func(t string) bool {
		list, ok := s.Type.([]any)
		return s.Type == t || ok && slices.Contains(list, any(t))
	}
	var text string
	isText := json.Unmarshal(value, &text) == nil
	text = strings.TrimSpace(text)
	switch {
	case isText && (takes("integer") || takes("number")):
		if _, err := strconv.ParseFloat(text, 64); err == nil {
			return json.RawMessage(text), json.Valid([]byte(text))
		}
	case isText && takes("boolean") && (text == "true" || text == "false"):
		return json.RawMessage(text), true
	case isText && (takes("object") && strings.HasPrefix(text, "{") || takes("array") && strings.HasPrefix(text, "[")):
		return json.RawMessage(text), json.Valid([]byte(text))
	case takes("array") && !bytes.HasPrefix(bytes.TrimSpace(value), []byte("[")):
		return json.RawMessage("[" + string(value) + "]"), true
	}
	return nil, false
}

// lookups are the tools that only read, besides call_api, whose operation says.
var lookups = strings.Fields("search fetch get_lineage search_knowledge read_knowledge get_my_attention list_queryable_sources query_data find_operation describe_operation search_docs read_docs_page")

func isLookup(name string) bool { return slices.Contains(lookups, name) }

// shapes says what the fields a call got wrong or left out take, as their schema has it.
func (c *callChecker) shapes(call llm.ToolCall) string {
	i := slices.IndexFunc(c.tools, func(d llm.ToolDef) bool { return d.Name == call.Name })
	if i < 0 || call.Name == toolCallAPI {
		return ""
	}
	var in map[string]json.RawMessage
	_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // input that is not an object lacks every field
	var out []string
	for _, name := range slices.Sorted(maps.Keys(c.tools[i].Schema)) {
		v, given := in[name]
		if given && len(c.wrong(call.Name, name, v)) == 0 || !given && !slices.Contains(c.tools[i].Required, name) {
			continue
		}
		raw, _ := json.Marshal(c.tools[i].Schema[name]) //nolint:errchkjson // a tool's own schema
		out = append(out, fmt.Sprintf("%q takes %s", name, truncate(string(raw), 300)))
	}
	if len(out) == 0 {
		return ""
	}
	return " " + strings.Join(out, "; ") + "."
}

var (
	// jsonFence is a block of JSON that ends a reply.
	jsonFence = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*\\})\\s*```\\s*$")
	// callName is the tool a call written as text names before its input.
	callName = regexp.MustCompile(`to=functions\.([a-z_]+)|^\W*([a-z_]+)`)
)

// writtenCall is the lookup a reply wrote out as text instead of making, when it is clearly one valid call: named, or whose fields only one tool takes. last is the tool called before it, which settles it when several take them. written reports that the reply is such a call at all, valid or not.
func (c *callChecker) writtenCall(text, last string) (call llm.ToolCall, valid, written bool) {
	body, before := strings.TrimSpace(text), ""
	if m := jsonFence.FindStringSubmatchIndex(text); m != nil {
		before, body = "", text[m[2]:m[3]]
	} else if i := strings.IndexByte(body, '{'); i > 0 {
		before, body = body[:i], body[i:]
	}
	if i := strings.LastIndexByte(body, '}'); i >= 0 {
		body = body[:i+1]
	}
	var in map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &in) != nil || len(in) == 0 {
		return llm.ToolCall{}, false, false
	}
	name := ""
	for _, m := range callName.FindAllStringSubmatch(before, -1) {
		if n := m[1] + m[2]; slices.ContainsFunc(c.tools, func(d llm.ToolDef) bool { return d.Name == n }) {
			name = n
		}
	}
	for _, key := range []string{"name", "tool", "function"} {
		var named string
		if json.Unmarshal(in[key], &named) != nil || named == "" {
			continue
		}
		for _, args := range []string{"arguments", "input", "parameters"} {
			raw := in[args]
			var quoted string
			if json.Unmarshal(raw, &quoted) == nil {
				raw = json.RawMessage(quoted)
			}
			var inner map[string]json.RawMessage
			if json.Unmarshal(raw, &inner) == nil {
				name, in = strings.TrimPrefix(named, "functions."), inner
			}
		}
	}
	takes := func(def llm.ToolDef) bool {
		for key := range in {
			if _, ok := def.Schema[key]; !ok {
				return false
			}
		}
		return true
	}
	var fits []string
	for _, def := range c.tools {
		if name != "" && def.Name == name || name == "" && len(def.Schema) > 0 && takes(def) {
			fits = append(fits, def.Name)
		}
	}
	if len(fits) == 0 {
		return llm.ToolCall{}, false, false
	}
	if len(fits) > 1 && slices.Contains(fits, last) {
		fits = []string{last}
	}
	// {"id":"mrn://asset/..."} alone is a thing to read, whichever other tools take an id
	if id := string(in["id"]); len(fits) > 1 && len(in) == 1 && strings.HasPrefix(id, `"mrn:`) && slices.Contains(fits, "fetch") {
		fits = []string{"fetch"}
	}
	if len(fits) > 1 || !isLookup(fits[0]) {
		return llm.ToolCall{}, false, true
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return llm.ToolCall{}, false, true
	}
	call, _ = c.fitted(llm.ToolCall{ID: "written", Name: fits[0], Input: raw})
	return call, len(missingInput(c.tools, call)) == 0 && len(c.problems(call)) == 0, true
}

// ranWritten is what the model hears of a call it wrote out as text, which Marmot ran for it.
func ranWritten(call llm.ToolCall, result string) string {
	return fmt.Sprintf("You wrote a call to %s as text instead of making it, and the person has not seen it. It ran all the same, and this is its result:\n%s\nGo on from it: make the next call with the tool itself, or answer the person.", call.Name, result)
}

// wroteACall is what the person reads when a model keeps writing its lookups out instead of an answer.
const wroteACall = "The model wrote out a lookup instead of an answer. Ask again, or in other words."

// maxWrittenCalls bounds the calls written as text that one turn runs.
const maxWrittenCalls = 3
