package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Every tool the assistant offers has a schema the checker compiles: one it could not would let any input through.
func TestEveryOwnToolHasACheckableSchema(t *testing.T) {
	_, ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	tools := ownTools(ops)
	c := newCallChecker(tools)
	for _, def := range tools {
		if def.Schema != nil && c.schema(def.Name) == nil {
			t.Errorf("%s: schema did not compile", def.Name)
		}
	}
}

func TestACallIsCheckedAgainstItsToolsSchema(t *testing.T) {
	_, ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	c := newCallChecker(append(ownTools(ops), llm.ToolDef{
		Name:     "query_data",
		Schema:   map[string]any{"source": map[string]any{"type": "string"}, "statement": map[string]any{"type": "string"}, "format": cardFormatProperties["format"]},
		Required: []string{"source", "statement"},
	}))
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	for _, tc := range []struct {
		name  string
		call  llm.ToolCall
		wants []string
	}{
		{"fits", llm.ToolCall{Name: "navigate", Input: raw(`{"path": "/plugins", "label": "Plugins"}`)}, nil},
		{"a tool it was not offered", llm.ToolCall{Name: "getUsersMe", Input: raw(`{"x": 1}`)}, nil},
		{"wrong type", llm.ToolCall{Name: "navigate", Input: raw(`{"path": 7}`)}, []string{"/path: ", "want string"}},
		{"not JSON", llm.ToolCall{Name: "navigate", Input: raw(`{path`)}, []string{"the input is not JSON"}},
		{"not an object", llm.ToolCall{Name: "navigate", Input: raw(`"/plugins"`)}, []string{"the input: "}},
		{"a few allowed values", llm.ToolCall{Name: "query_data", Input: raw(`{"source": "ch", "statement": "SELECT 1", "format": "money"}`)}, []string{`/format: "money" is not one of the values it allows: "currency"`}},
		{"an operation by another name", llm.ToolCall{Name: toolCallAPI, Input: raw(`{"operation": "getusersme"}`)}, []string{"use the operation's exact name, getUsersMe"}},
		{"no such operation", llm.ToolCall{Name: toolCallAPI, Input: raw(`{"operation": "zzzz"}`)}, []string{`"zzzz" is not one of the values it allows`, "find_operation"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(c.problems(tc.call), "; ")
			if tc.wants == nil {
				if got != "" {
					t.Fatalf("problems = %q", got)
				}
				return
			}
			for _, want := range tc.wants {
				if !strings.Contains(got, want) {
					t.Errorf("problems = %q, want %q in it", got, want)
				}
			}
			if strings.Contains(got, "file://") || strings.Contains(got, "/home/") {
				t.Errorf("problems name a path of the server's: %q", got)
			}
		})
	}
}
