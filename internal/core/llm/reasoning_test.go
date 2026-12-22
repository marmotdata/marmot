package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// filterPieces runs pieces through a ReasoningFilter as a stream would,
// returning what was shown and whether a section was left open.
func filterPieces(pieces []string) (shown string, unclosed bool) {
	var f ReasoningFilter
	var out strings.Builder
	for _, p := range pieces {
		out.WriteString(f.Write(p))
	}
	rest, unclosed := f.Close()
	out.WriteString(rest)
	return out.String(), unclosed
}

func TestReasoningFilterLeavesOnlyTheAnswer(t *testing.T) {
	cases := []struct {
		name     string
		pieces   []string
		want     string
		unclosed bool
	}{
		{"no reasoning", []string{"Three ", "users."}, "Three users.", false},
		{"one section", []string{"<reasoning>Count them.</reasoning>\n\nThree."}, "Three.", false},
		{"think tags", []string{"<think>Count", " them.</think>", "Three."}, "Three.", false},
		{"each delta wrapped", []string{"<reasoning>The user wants</reasoning>", "<reasoning> who I</reasoning>", "<reasoning> am.</reasoning>", "Three."}, "Three.", false},
		{"opening tag split", []string{"<rea", "soning>hidden</reasoning>Three."}, "Three.", false},
		{"closing tag split", []string{"<reasoning>hidden</reas", "oning>Three."}, "Three.", false},
		{"split one character at a time", strings.Split("<think>a</think>b", ""), "b", false},
		{"text between sections", []string{"Before <think>x</think>middle <reasoning>y</reasoning>after."}, "Before middle after.", false},
		{"unclosed at the end", []string{"Three.<reasoning>and then I"}, "Three.", true},
		{"unclosed with a partial closing tag", []string{"<think>still going</thi"}, "", true},
		{"literal less-than", []string{"a < b and b <", "= c"}, "a < b and b <= c", false},
		{"less-than at the very end", []string{"x <"}, "x <", false},
		{"partial tag at the very end", []string{"x <reason"}, "x <reason", false},
		{"html in code", []string{"```html\n<table><thead><tr><th>n</th></tr></thead></table>\n```"}, "```html\n<table><thead><tr><th>n</th></tr></thead></table>\n```", false},
		{"sql in code", []string{"`SELECT 1 WHERE a<b AND c <> d`"}, "`SELECT 1 WHERE a<b AND c <> d`", false},
		{"other names are not tags", []string{"<Think>a</Think> <reasoning-log> <thinking>b</thinking>"}, "<Think>a</Think> <reasoning-log> <thinking>b</thinking>", false},
		{"stray closing tag is text", []string{"a</think>b"}, "a</think>b", false},
		{"tags inside reasoning do not close it", []string{"<reasoning>a</think>b</reasoning>c"}, "c", false},
		{"analysis tags", []string{"<analysis>The person wants", " a warehouse.</analysis>\n\nOpen **Plugins**."}, "Open **Plugins**.", false},
		{"bare analysis line at the start", []string{"<analysis\nOpen **Plugins**."}, "Open **Plugins**.", false},
		{"bare analysis split across deltas", []string{"<anal", "ysis", "\r\n", "Open it."}, "Open it.", false},
		{"bare analysis alone", []string{"  <analysis"}, "  ", false},
		{"bare analysis after text is text", []string{"See <analysis\nhere."}, "See <analysis\nhere.", false},
		{"bare analysis without a line break is text", []string{"<analysis-mode> is on"}, "<analysis-mode> is on", false},
		{"harmony analysis then final", []string{"<|start|>assistant<|channel|>analysis<|message|>Need docs.<|end|><|start|>assistant<|channel|>final<|message|>Open **Plugins**.<|return|>"}, "Open **Plugins**.", false},
		{"harmony channel without start", []string{"<|channel|>analysis<|message|>thinking<|end|>", "<|channel|>final<|message|>Done."}, "Done.", false},
		{"harmony analysis ended by the next start", []string{"<|channel|>analysis<|message|>x<|start|>assistant<|message|>Done."}, "Done.", false},
		{"harmony split one character at a time", strings.Split("<|channel|>analysis<|message|>a<|end|><|channel|>final<|message|>b<|return|>", ""), "b", false},
		{"harmony markers alone", []string{"Done.<|end|>"}, "Done.", false},
		{"harmony analysis left open", []string{"<|channel|>analysis<|message|>and then"}, "", true},
		{"pipes that are not markers", []string{"a <|b|> and <| c"}, "a <|b|> and <| c", false},
		{"a header that never ends is text", []string{"<|start|>" + strings.Repeat("x", 300)}, "<|start|>" + strings.Repeat("x", 300), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, unclosed := filterPieces(tc.pieces)
			if got != tc.want || unclosed != tc.unclosed {
				t.Errorf("shown %q (unclosed %v), want %q (unclosed %v)", got, unclosed, tc.want, tc.unclosed)
			}
		})
	}
}

// However a text is cut into deltas, what is shown is the same.
func TestReasoningFilterIsTheSameForEverySplit(t *testing.T) {
	texts := []string{
		"<reasoning>The user is asking</reasoning><reasoning> who I</reasoning><reasoning> am.</reasoning>\n\n**3** weekly active users.",
		"a <think>b < c</think> d < e <th>",
		"<analysis\r\nOpen <b> **Plugins** <analysis\n",
		"<|start|>assistant<|channel|>analysis<|message|>a < b<|end|><|start|>assistant<|channel|>final<|message|>c <| d<|return|>",
	}
	for _, text := range texts {
		want, _ := filterPieces([]string{text})
		for i := range len(text) + 1 {
			for j := i; j <= len(text); j++ {
				if got, _ := filterPieces([]string{text[:i], text[i:j], text[j:]}); got != want {
					t.Fatalf("split at %d and %d shown %q, want %q", i, j, got, want)
				}
			}
		}
	}
}

// The filter holds back no more than it must: answer text is shown as soon
// as it arrives, and a "<" only until the next character rules out a tag.
func TestReasoningFilterHoldsBackOnlyAPossibleTag(t *testing.T) {
	var f ReasoningFilter
	if got := f.Write("Three users"); got != "Three users" {
		t.Errorf("plain text held back: %q", got)
	}
	if got := f.Write(", a <"); got != ", a " {
		t.Errorf("before a possible tag: %q", got)
	}
	if got := f.Write(" b"); got != "< b" {
		t.Errorf("after the tag was ruled out: %q", got)
	}
	if got := f.Write("<thi"); got != "" {
		t.Errorf("a possible tag was shown: %q", got)
	}
	if got := f.Write("s"); got != "<this" {
		t.Errorf("after the tag was ruled out: %q", got)
	}
}

func TestStripReasoning(t *testing.T) {
	got, unclosed := StripReasoning("<reasoning>a</reasoning>\n\nThe answer.\n<think>b</think>\n")
	if got != "The answer." || unclosed {
		t.Errorf("got %q (unclosed %v)", got, unclosed)
	}
	// Without reasoning the text is returned exactly as written.
	if got, _ := StripReasoning("  a < b\n"); got != "  a < b\n" {
		t.Errorf("got %q", got)
	}
	if got, unclosed := StripReasoning("Done.<think>but"); got != "Done." || !unclosed {
		t.Errorf("got %q (unclosed %v)", got, unclosed)
	}
}

// sseStream writes a streamed Messages API reply whose text arrives in the
// given deltas, followed by a tool call when tool is not empty.
func sseStream(t *testing.T, deltas []string, tool, toolInput, stop string) string {
	t.Helper()
	var b strings.Builder
	event := func(name string, data map[string]any) {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString("event: " + name + "\ndata: " + string(raw) + "\n\n")
	}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_mm", "type": "message", "role": "assistant", "model": "minimax.minimax-m2.5", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 50, "output_tokens": 1},
	}})
	event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	for _, d := range deltas {
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": d}})
	}
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	if tool != "" {
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{
			"type": "tool_use", "id": "toolu_" + tool, "name": tool, "input": map[string]any{},
		}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": toolInput}})
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 1})
	}
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 20}})
	event("message_stop", map[string]any{"type": "message_stop"})
	return b.String()
}

// MiniMax on Bedrock writes its chain of thought as text, wrapping nearly
// every delta in its own <reasoning> tags, then calls tools and answers.
// Only the answer is shown, and the tool calls are untouched.
func TestAnthropicChatHidesMiniMaxReasoning(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		sseStream(t, []string{
			"<reasoning>The user is asking me to</reasoning>",
			"<reasoning> find out who I</reasoning><reasoning> am and what access I have.",
			"</reasoning><reasoning> I should call getUsersMe.</reasoning>",
		}, "getUsersMe", `{}`, "tool_use"),
		sseStream(t, []string{
			"<reasoning>Now count the weekly",
			"</reas", "oning><reasoning> active users in ClickHouse.</reasoning>",
		}, "run_query", `{"source":"clickhouse","statement":"SELECT count() FROM users"}`, "tool_use"),
		sseStream(t, []string{
			"<reasoning>The query returned 3.</reasoning>",
			"<reasoning> I can answer.</reasoning>\n\n",
			"**3** weekly",
			" active users.",
		}, "", "", "end_turn"),
	}}
	model := newTestModel(t, api)
	chat, err := model.Chat("conv-mm", "the system prompt", testTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var shown strings.Builder
	onText := func(s string) { shown.WriteString(s) }

	reply, err := chat.SendStream(context.Background(), Turn{Text: "how many weekly active users?"}, onText)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "" || reply.Stop != StopToolUse || len(reply.Calls) != 1 || reply.Calls[0].Name != "getUsersMe" {
		t.Fatalf("first reply = %+v", reply)
	}
	reply, err = chat.SendStream(context.Background(), Turn{Results: []ToolResult{{CallID: reply.Calls[0].ID, Content: `{"username":"admin"}`}}}, onText)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "" || len(reply.Calls) != 1 || reply.Calls[0].ID != "toolu_run_query" || !strings.Contains(string(reply.Calls[0].Input), "SELECT count() FROM users") {
		t.Fatalf("second reply = %+v (%s)", reply, reply.Calls[0].Input)
	}
	reply, err = chat.SendStream(context.Background(), Turn{Results: []ToolResult{{CallID: reply.Calls[0].ID, Content: "3"}}}, onText)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "**3** weekly active users." || reply.Stop != StopEnd {
		t.Errorf("answer = %q (%s)", reply.Text, reply.Stop)
	}
	if shown.String() != "**3** weekly active users." {
		t.Errorf("shown = %q", shown.String())
	}

	// The model gets its reasoning back as it wrote it.
	msgs := api.requests[2]["messages"].([]any)
	first := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if text, _ := first["text"].(string); !strings.HasPrefix(text, "<reasoning>The user is asking me to</reasoning>") {
		t.Errorf("history replayed the reasoning as %v", first)
	}
}

func TestAnthropicSendHidesReasoning(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		message("tool_use", `{"type":"text","text":"<think>I need the sources.</think>"},{"type":"tool_use","id":"toolu_1","name":"list_sources","input":{}}`, 10, 5),
		message("end_turn", `{"type":"text","text":"<reasoning>Two of them.</reasoning><reasoning> Say so.</reasoning>"},{"type":"text","text":"There are two: a < b."}`, 10, 5),
		message("end_turn", `{"type":"text","text":"Done.<reasoning>Though maybe I"}`, 10, 5),
	}}
	conv := newTestModel(t, api).Start("the system prompt", testTools())
	reply, err := conv.Send(context.Background(), Turn{Text: "which sources?"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "" || len(reply.Calls) != 1 || reply.Calls[0].Name != "list_sources" {
		t.Fatalf("reply = %+v", reply)
	}
	reply, err = conv.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "toolu_1", Content: "a, b"}}})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "There are two: a < b." {
		t.Errorf("answer = %q", reply.Text)
	}
	reply, err = conv.Send(context.Background(), Turn{Text: "thanks"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "Done." {
		t.Errorf("answer with an unclosed section = %q", reply.Text)
	}
}
