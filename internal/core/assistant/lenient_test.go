package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func lookupTools(t *testing.T) *callChecker {
	t.Helper()
	_, ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	str := map[string]any{"type": "string"}
	list := map[string]any{"type": "array", "items": str}
	return newCallChecker(append(ownTools(ops),
		llm.ToolDef{Name: "query_data", Required: []string{"source", "statement"}, Schema: map[string]any{
			"source": str, "statement": str, "max_rows": map[string]any{"type": "integer"},
			"chart": map[string]any{"type": "object", "properties": map[string]any{"kind": str}, "required": []string{"kind"}},
		}},
		llm.ToolDef{Name: "search", Required: []string{"query"}, Schema: map[string]any{"query": str, "kinds": list, "types": list}},
		llm.ToolDef{Name: "fetch", Schema: map[string]any{"id": str, "ids": list}},
	))
}

// Seen in use: gpt-oss sent chart as "bar", then as {}, beside a statement that was right, was refused both times and made its answer up.
func TestAnOptionalFieldThatDoesNotFitIsLeftOut(t *testing.T) {
	c := lookupTools(t)
	for _, tc := range []struct{ name, tool, in, want, note string }{
		{"left out", "query_data", `{"source":"s","statement":"SELECT 1","chart":"bar"}`, `{"source":"s","statement":"SELECT 1"}`, "ran without chart"},
		{"left out in part", "query_data", `{"source":"s","statement":"SELECT 1","chart":{}}`, `{"source":"s","statement":"SELECT 1"}`, "ran without chart"},
		{"no such field", "search", `{"query":"orders","owners":["me"]}`, `{"query":"orders"}`, "ran without owners"},
		{"unwrapped", "query_data", `{"source":"s","statement":"SELECT 1","max_rows":"20","chart":"{\"kind\":\"bar\"}"}`, `{"source":"s","statement":"SELECT 1","max_rows":20,"chart":{"kind":"bar"}}`, ""},
		{"one for a list", "search", `{"query":"orders","kinds":"asset"}`, `{"query":"orders","kinds":["asset"]}`, ""},
		{"needed", "query_data", `{"source":"s","statement":7}`, `{"source":"s","statement":7}`, ""},
		{"what changes things", toolCallAPI, `{"operation":"postAssetsTagsID","body":"pii"}`, `{"operation":"postAssetsTagsID","body":"pii"}`, ""},
	} {
		got, note := c.fitted(llm.ToolCall{Name: tc.tool, Input: json.RawMessage(tc.in)})
		var have, want any
		if json.Unmarshal(got.Input, &have) != nil || json.Unmarshal([]byte(tc.want), &want) != nil {
			t.Fatal("not JSON")
		}
		h, _ := json.Marshal(have)
		w, _ := json.Marshal(want)
		if string(h) != string(w) || (tc.note == "") != (note == "") || !strings.Contains(note, tc.note) {
			t.Errorf("%s: input = %s, note %q", tc.name, h, note)
		}
	}
}

func TestARefusalShowsTheRightShape(t *testing.T) {
	c := lookupTools(t)
	if got := c.shapes(llm.ToolCall{Name: "query_data", Input: json.RawMessage(`{"source":"s","statement":7}`)}); got != ` "statement" takes {"type":"string"}.` {
		t.Errorf("shapes = %q", got)
	}
}

func TestWrittenCall(t *testing.T) {
	c := lookupTools(t)
	for _, tc := range []struct {
		text, last     string
		name           string
		valid, written bool
	}{
		{`{"source":"shop","statement":"SELECT count(*) FROM orders","chart":"bar"}`, "", "query_data", true, true},
		{`{"name":"search","arguments":{"query":"orders"}}`, "", "search", true, true},
		{`{"name":"functions.search","arguments":"{\"query\":\"orders\"}"}`, "", "search", true, true},
		{`<|channel|>commentary to=functions.search <|constrain|>json<|message|>{"query":"orders"}`, "", "search", true, true},
		{"I will look for it.\n```json\n{\"query\":\"fact\",\"types\":[\"Table\"],\"kinds\":[\"asset\"]}\n```", "search", "search", true, true},
		// Which tool is meant is not clear, unless the last one called is among them
		{`{"query":"orders"}`, "", "", false, true},
		{`{"query":"orders"}`, "search", "search", true, true},
		// A field it needs is missing, or it would change something
		{`{"source":"shop","max_rows":5}`, "", "query_data", false, true},
		{`{"operation":"postAssetsTagsID","path_params":{"id":"a"}}`, "", "", false, true},
		// JSON a person asked for
		{"Add this to your client:\n```json\n{\"mcpServers\":{\"marmot\":{\"url\":\"http://x/mcp\"}}}\n```", "search", "", false, false},
		{"There are 12 orders.", "search", "", false, false},
	} {
		call, valid, written := c.writtenCall(tc.text, tc.last)
		if call.Name != tc.name || valid != tc.valid || written != tc.written {
			t.Errorf("%q: %q valid %v written %v", tc.text, call.Name, valid, written)
		}
	}
}

// A query written out as text runs, and the person reads only the answer that comes of it.
func TestAQueryWrittenAsTextRuns(t *testing.T) {
	h := dataHarness(t,
		calls(call("s1", "search", filteredSearchIn{Query: "orders"})),
		answer(`{"source":"ch","statement":"SELECT running_percent FROM instances"}`),
		answer("**75%** were running."),
	)
	_, streamed, replies := ask(t, h, "", "What percentage of instances were running?")
	if len(replies) != 1 || replies[0] != "**75%** were running." || strings.Contains(streamed, "statement") {
		t.Errorf("replies %q, streamed %q", replies, streamed)
	}
}

// A model that writes nothing but its lookups out ends with a plain sentence, never with JSON.
func TestJSONIsNeverTheAnswer(t *testing.T) {
	bad := answer(`{"section":"Schema","zzz":"..??"}`)
	h := dataHarness(t, calls(call("s1", "search", filteredSearchIn{Query: "orders"})), bad, bad, bad)
	e, streamed, replies := ask(t, h, "", "How many instances are running in total?")
	if len(replies) != 0 || strings.Contains(streamed, "Schema") {
		t.Errorf("replies %q, streamed %q", replies, streamed)
	}
	if got := messagesOf(t, e, "error"); len(got) != 1 || got[0]["text"] != wroteACall {
		t.Errorf("errors = %v", got)
	}
}
