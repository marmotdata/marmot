package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// fakeMessagesAPI answers /v1/messages with canned replies and keeps the
// requests it was sent.
type fakeMessagesAPI struct {
	t        *testing.T
	replies  []string
	status   []int
	requests []map[string]any
	headers  []http.Header
}

func (f *fakeMessagesAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages" || r.Method != http.MethodPost {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		f.t.Errorf("request is not JSON: %v", err)
	}
	f.requests = append(f.requests, req)
	f.headers = append(f.headers, r.Header.Clone())
	i := len(f.requests) - 1
	if strings.HasPrefix(f.replies[i], "event: ") {
		w.Header().Set("Content-Type", "text/event-stream")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	if i < len(f.status) && f.status[i] != 0 {
		w.WriteHeader(f.status[i])
	}
	_, _ = io.WriteString(w, f.replies[i])
}

func message(stop, content string, in, out int) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[` + content +
		`],"stop_reason":"` + stop + `","stop_sequence":null,"usage":{"input_tokens":` + itoa(in) +
		`,"output_tokens":` + itoa(out) + `,"cache_creation_input_tokens":7,"cache_read_input_tokens":11}}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func newTestModel(t *testing.T, api *fakeMessagesAPI) ChatModel {
	t.Helper()
	// An ambient key must not be picked up: the configuration is all.
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-from-environment")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	m, err := NewAnthropicModel(AnthropicConfig{APIKey: "sk-ant-configured", Model: "claude-test", BaseURL: srv.URL, MaxOutputTokens: 1234}, option.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// testTools stands in for an agent's tool set: a tool with no input and
// one with required input.
func testTools() []ToolDef {
	return []ToolDef{
		{Name: "list_sources", Description: "List the sources."},
		{
			Name:        "run_query",
			Description: "Run a read-only query.",
			Schema: map[string]any{
				"source":    map[string]any{"type": "string"},
				"statement": map[string]any{"type": "string"},
			},
			Required: []string{"source", "statement"},
		},
	}
}

func TestAnthropicConversation(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		message("tool_use", `{"type":"text","text":"Let me look."},{"type":"tool_use","id":"toolu_1","name":"run_query","input":{"source":"warehouse","statement":"SELECT 1"}}`, 100, 20),
		message("end_turn", `{"type":"text","text":"Done."}`, 150, 5),
	}}
	model := newTestModel(t, api)
	if model.Name() != "claude-test" {
		t.Errorf("name = %q", model.Name())
	}
	conv := model.Start("the system prompt", testTools())

	reply, err := conv.Send(context.Background(), Turn{Text: "the task"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Stop != StopToolUse || reply.Text != "Let me look." || len(reply.Calls) != 1 {
		t.Fatalf("reply = %+v", reply)
	}
	c := reply.Calls[0]
	if c.ID != "toolu_1" || c.Name != "run_query" || !json.Valid(c.Input) || !strings.Contains(string(c.Input), "SELECT 1") {
		t.Errorf("call = %+v (%s)", c, c.Input)
	}
	// Cached tokens are billed input too.
	if reply.Usage != (TokenUsage{Input: 118, Output: 20, CacheRead: 11, CacheWrite: 7}) {
		t.Errorf("usage = %+v", reply.Usage)
	}

	reply, err = conv.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "toolu_1", Content: "no such table", IsError: true}}, Text: "one step left"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Stop != StopEnd || reply.Text != "Done." || len(reply.Calls) != 0 {
		t.Errorf("reply = %+v", reply)
	}

	first, second := api.requests[0], api.requests[1]
	if first["model"] != "claude-test" || first["max_tokens"] != float64(1234) {
		t.Errorf("model = %v, max_tokens = %v", first["model"], first["max_tokens"])
	}
	// The system prompt follows a scope unique to the conversation, the
	// same on every turn of it, so its cache is its own.
	sys := first["system"].([]any)
	scope := sys[0].(map[string]any)["text"].(string)
	if len(sys) != 2 || !strings.HasPrefix(scope, "Conversation ") || sys[1].(map[string]any)["text"] != "the system prompt" {
		t.Errorf("system = %v", first["system"])
	}
	if again := second["system"].([]any)[0].(map[string]any)["text"]; again != scope {
		t.Errorf("scope changed within the conversation: %q, then %q", scope, again)
	}
	other := model.Start("the system prompt", testTools())
	if other.(*anthropicConversation).scope == conv.(*anthropicConversation).scope {
		t.Error("two conversations share a scope")
	}
	if first["cache_control"] == nil {
		t.Error("the request does not ask for caching")
	}
	if _, set := first["thinking"]; set {
		t.Error("the request sets thinking, which newer models refuse")
	}
	tools := first["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %d", len(tools))
	}
	schema := tools[1].(map[string]any)["input_schema"].(map[string]any)
	if schema["type"] != "object" || len(schema["required"].([]any)) != 2 || schema["properties"].(map[string]any)["statement"] == nil {
		t.Errorf("run_query schema = %v", schema)
	}
	// SDK v2 sends the key as a bearer token (option.WithAPIKey).
	if got := api.headers[0].Get("Authorization"); got != "Bearer sk-ant-configured" {
		t.Errorf("authorization header = %q", got)
	}

	// The second request replays the conversation: the task, the model's
	// reply with its tool call, then the tool result.
	msgs := second["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %d", len(msgs))
	}
	assistant := msgs[1].(map[string]any)
	if assistant["role"] != "assistant" || len(assistant["content"].([]any)) != 2 {
		t.Errorf("assistant turn = %v", assistant)
	}
	user := msgs[2].(map[string]any)["content"].([]any)
	result := user[0].(map[string]any)
	if result["type"] != "tool_result" || result["tool_use_id"] != "toolu_1" || result["is_error"] != true {
		t.Errorf("tool result = %v", result)
	}
	if text := user[1].(map[string]any); text["type"] != "text" || text["text"] != "one step left" {
		t.Errorf("text after results = %v", text)
	}
}

func TestAnthropicStopReasons(t *testing.T) {
	cases := []struct {
		body string
		want StopReason
	}{
		{message("max_tokens", `{"type":"text","text":"cut"}`, 1, 1), StopMaxTokens},
		{strings.Replace(message("refusal", ``, 1, 1), `"stop_sequence":null`, `"stop_sequence":null,"stop_details":{"type":"refusal","category":"cyber","explanation":"x"}`, 1), StopRefusal},
		{message("pause_turn", ``, 1, 1), StopOther},
		{message("model_context_window_exceeded", ``, 1, 1), StopOther},
		{message("stop_sequence", `{"type":"text","text":"x"}`, 1, 1), StopEnd},
		// Another model behind a gateway may call tools and still say end_turn
		{message("end_turn", `{"type":"tool_use","id":"toolu_1","name":"search","input":{"q":"x"}}`, 1, 1), StopToolUse},
	}
	for _, tc := range cases {
		api := &fakeMessagesAPI{t: t, replies: []string{tc.body}}
		reply, err := newTestModel(t, api).Start("s", nil).Send(context.Background(), Turn{Text: "t"})
		if err != nil {
			t.Fatalf("%s: %v", tc.want, err)
		}
		if reply.Stop != tc.want {
			t.Errorf("stop = %q, want %q (%s)", reply.Stop, tc.want, tc.body)
		}
		if tc.want == StopRefusal && reply.Detail != "cyber" {
			t.Errorf("refusal detail = %q", reply.Detail)
		}
	}
}

func TestAnthropicErrorLeavesTheConversationUsable(t *testing.T) {
	api := &fakeMessagesAPI{t: t,
		status: []int{http.StatusBadRequest},
		replies: []string{
			`{"type":"error","error":{"type":"invalid_request_error","message":"bad"},"request_id":"req_1"}`,
			message("end_turn", `{"type":"text","text":"ok"}`, 1, 1),
		},
	}
	conv := newTestModel(t, api).Start("s", nil)
	if _, err := conv.Send(context.Background(), Turn{Text: "first"}); err == nil || !strings.Contains(err.Error(), "status 400") {
		t.Fatalf("err = %v", err)
	}
	if _, err := conv.Send(context.Background(), Turn{Text: "again"}); err != nil {
		t.Fatal(err)
	}
	if msgs := api.requests[1]["messages"].([]any); len(msgs) != 1 {
		t.Errorf("the failed turn stayed in the conversation: %d messages", len(msgs))
	}
}

func TestAnthropicModelRequiresAModel(t *testing.T) {
	if _, err := NewAnthropicModel(AnthropicConfig{APIKey: "k"}); err == nil {
		t.Fatal("no error")
	}
}

// With a token file, each request carries the token the file holds at that
// moment, so a token the kubelet rotates is used without a restart, and no
// API key is sent.
func TestAnthropicTokenFileIsReadPerRequest(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-from-environment")
	api := &fakeMessagesAPI{t: t, replies: []string{
		message("end_turn", `{"type":"text","text":"one"}`, 1, 1),
		message("end_turn", `{"type":"text","text":"two"}`, 1, 1),
	}}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("first-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewAnthropicModel(AnthropicConfig{AuthTokenFile: tokenFile, Model: "claude-test", BaseURL: srv.URL}, option.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	conv := m.Start("system", nil)
	if _, err := conv.Send(context.Background(), Turn{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte("rotated-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := conv.Send(context.Background(), Turn{Text: "again"}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"Bearer first-token", "Bearer rotated-token"} {
		if got := api.headers[i].Get("Authorization"); got != want {
			t.Errorf("request %d: Authorization %q, want %q", i, got, want)
		}
		if k := api.headers[i].Get("X-Api-Key"); k != "" {
			t.Errorf("request %d sent an API key: %q", i, k)
		}
	}

	// A missing token means no request at all.
	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	if _, err := conv.Send(context.Background(), Turn{Text: "third"}); err == nil {
		t.Error("a request was sent without a token")
	}
	if len(api.requests) != 2 {
		t.Errorf("requests sent: %d", len(api.requests))
	}

	if _, err := NewAnthropicModel(AnthropicConfig{APIKey: "k", AuthTokenFile: tokenFile, Model: "m"}); err == nil {
		t.Error("both an API key and a token file were accepted")
	}
}

// streamed is a reply as the Messages API streams it: some thinking, text
// in two pieces, then a tool call.
const streamed = `event: message_start
data: {"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"output_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":60}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"The person wants a table."}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-abc"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Looking "}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"it up."}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: content_block_start
data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_9","name":"list_sources","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":2}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":30}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicChatStreamsAndResumes(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		streamed,
		message("end_turn", `{"type":"text","text":"There are two."}`, 10, 4),
	}}
	model := newTestModel(t, api)
	chat, err := model.Chat("conv-1", "the system prompt", testTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var pieces []string
	reply, err := chat.SendStream(context.Background(), Turn{Text: "which sources are there?"}, func(s string) { pieces = append(pieces, s) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pieces, "|") != "Looking |it up." {
		t.Errorf("pieces = %q", pieces)
	}
	if reply.Text != "Looking it up." || reply.Stop != StopToolUse || len(reply.Calls) != 1 || reply.Calls[0].Name != "list_sources" {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Usage.CacheRead != 60 || reply.Usage.Input != 100 || reply.Usage.Output != 30 {
		t.Errorf("usage = %+v", reply.Usage)
	}
	if api.requests[0]["stream"] != true {
		t.Error("the request did not ask to stream")
	}
	if sys := api.requests[0]["system"].([]any)[0].(map[string]any)["text"]; sys != "Conversation conv-1." {
		t.Errorf("scope = %v", sys)
	}

	history, err := chat.History()
	if err != nil {
		t.Fatal(err)
	}
	// The history is stored and opened again later, perhaps on another
	// replica: the thinking must come back exactly as the model sent it.
	again, err := model.Chat("conv-1", "the system prompt", testTools(), history)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "toolu_9", Content: "warehouse, lake"}}}); err != nil {
		t.Fatal(err)
	}
	msgs := api.requests[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %d", len(msgs))
	}
	first := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if first["type"] != "thinking" || first["signature"] != "sig-abc" || first["thinking"] != "The person wants a table." {
		t.Errorf("thinking replayed as %v", first)
	}
	if sys := api.requests[1]["system"].([]any)[0].(map[string]any)["text"]; sys != "Conversation conv-1." {
		t.Errorf("scope after resuming = %v", sys)
	}
}

// What a gateway sends for gpt-oss: an empty text block, its reasoning as thinking with no signature, then a tool call.
const unsignedStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_3","type":"message","role":"assistant","model":"openai.gpt-oss-120b-1:0","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":""}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"","signature":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"Need the sources first."}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: content_block_start
data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tooluse_1","name":"list_sources","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":2}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":40,"output_tokens":12}}

event: message_stop
data: {"type":"message_stop"}

`

// gpt-oss, through the gateway, wrote its reasoning as text in every later step once its unsigned thinking was sent back to it; the evals' replay showed it 7 times in 8, and never without.
func TestUnsignedThinkingAndEmptyTextAreNotSentBack(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		unsignedStream,
		message("end_turn", `{"type":"text","text":"Two sources."}`, 10, 4),
		message("end_turn", `{"type":"thinking","thinking":"nothing to say","signature":""}`, 10, 4),
		message("end_turn", `{"type":"text","text":"Done."}`, 10, 4),
	}}
	chat, err := newTestModel(t, api).Chat("conv-2", "the system prompt", testTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat.SendStream(context.Background(), Turn{Text: "which sources?"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "tooluse_1", Content: "warehouse, lake"}}}); err != nil {
		t.Fatal(err)
	}
	sent := api.requests[1]["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(sent) != 1 || sent[0].(map[string]any)["type"] != "tool_use" {
		t.Errorf("the reply was sent back as %v, want its tool call alone", sent)
	}
	// A reply that was only unsigned thinking still leaves a turn to answer
	if _, err := chat.Send(context.Background(), Turn{Text: "and?"}); err != nil {
		t.Fatal(err)
	}
	if _, err := chat.Send(context.Background(), Turn{Text: "answer"}); err != nil {
		t.Fatal(err)
	}
	msgs := api.requests[3]["messages"].([]any)
	empty := msgs[len(msgs)-2].(map[string]any)["content"].([]any)
	if len(empty) != 1 || empty[0].(map[string]any)["type"] != "text" {
		t.Errorf("an empty reply was sent back as %v", empty)
	}
	if text, _ := empty[0].(map[string]any)["text"].(string); strings.TrimSpace(text) == "" {
		t.Error("an empty reply was sent back as an empty text block, which the API refuses")
	}
}

// A history kept with an empty text block can go on: the API refuses such a block wherever it is.
func TestAKeptEmptyReplyIsNotSentBackEmpty(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{message("end_turn", `{"type":"text","text":"Done."}`, 10, 4)}}
	kept := `[{"role":"user","content":[{"type":"text","text":"hello"}]},{"role":"assistant","content":[{"type":"text","text":""}]}]`
	chat, err := newTestModel(t, api).Chat("conv-4", "the system prompt", testTools(), json.RawMessage(kept))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat.Send(context.Background(), Turn{Text: "again"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range api.requests[0]["messages"].([]any) {
		for _, b := range m.(map[string]any)["content"].([]any) {
			if text, ok := b.(map[string]any)["text"].(string); ok && strings.TrimSpace(text) == "" {
				t.Errorf("sent an empty text block: %v", m)
			}
		}
	}
}

// gpt-oss named a tool search<|channel|>commentary in one run in ten through the gateway, and was told there was no such tool.
func TestHarmonyMarkupIsTakenOffAToolName(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		message("tool_use", `{"type":"tool_use","id":"tooluse_2","name":"list_sources<|channel|>commentary","input":{}}`, 10, 4),
		message("end_turn", `{"type":"text","text":"Two."}`, 10, 4),
	}}
	chat, err := newTestModel(t, api).Chat("conv-3", "the system prompt", testTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := chat.Send(context.Background(), Turn{Text: "which sources?"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Calls) != 1 || reply.Calls[0].Name != "list_sources" {
		t.Fatalf("calls = %+v", reply.Calls)
	}
	if _, err := chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "tooluse_2", Content: "warehouse, lake"}}}); err != nil {
		t.Fatal(err)
	}
	sent := api.requests[1]["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if sent["name"] != "list_sources" {
		t.Errorf("the call was sent back as %v", sent)
	}
}

// gpt-oss called searchjson and list_queryable_sources.json, running its output format into the tool's name, and was told there was no such tool.
func TestAJSONSuffixIsTakenOffAToolNameOnlyWhenTheRestIsATool(t *testing.T) {
	offered := []string{"search", "list_queryable_sources", "searchjson_export"}
	for name, want := range map[string]string{
		"searchjson":                       "search",
		"list_queryable_sources.json":      "list_queryable_sources",
		"search.json<|channel|>commentary": "search",
		"search":                           "search",
		"searchjson_export":                "searchjson_export",
		"fetchjson":                        "fetchjson",
		"json":                             "json",
		"search_json":                      "search_json",
	} {
		if got := toolName(name, offered); got != want {
			t.Errorf("toolName(%q) = %q, want %q", name, got, want)
		}
	}

	api := &fakeMessagesAPI{t: t, replies: []string{
		message("tool_use", `{"type":"tool_use","id":"tooluse_3","name":"list_sources.json","input":{}}`, 10, 4),
		message("end_turn", `{"type":"text","text":"Two."}`, 10, 4),
	}}
	chat, err := newTestModel(t, api).Chat("conv-4", "the system prompt", testTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := chat.Send(context.Background(), Turn{Text: "which sources?"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Calls) != 1 || reply.Calls[0].Name != "list_sources" {
		t.Fatalf("calls = %+v", reply.Calls)
	}
	if _, err := chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "tooluse_3", Content: "warehouse, lake"}}}); err != nil {
		t.Fatal(err)
	}
	sent := api.requests[1]["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if sent["name"] != "list_sources" {
		t.Errorf("the call was sent back as %v", sent)
	}
}

// gpt-oss sent {"search": null} for an optional string, which the tool's schema refuses.
func TestANullInAToolCallIsNotGiven(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		message("tool_use", `{"type":"tool_use","id":"t1","name":"list_sources","input":{"search":null,"body":{"description":null}}},{"type":"tool_use","id":"t2","name":"list_sources","input":{}}`, 10, 4),
	}}
	chat, err := newTestModel(t, api).Chat("conv-4", "the system prompt", testTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := chat.Send(context.Background(), Turn{Text: "which sources?"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Calls) != 2 || string(reply.Calls[0].Input) != `{"body":{"description":null}}` || string(reply.Calls[1].Input) != `{}` {
		t.Errorf("calls = %s %s", reply.Calls[0].Input, reply.Calls[1].Input)
	}
}

func TestAnthropicChatNeedsAScope(t *testing.T) {
	model := newTestModel(t, &fakeMessagesAPI{t: t})
	if _, err := model.Chat(" ", "s", nil, nil); err == nil {
		t.Error("a chat without a scope was opened")
	}
	if _, err := model.Chat("c", "s", nil, json.RawMessage(`{"not":"a list"}`)); err == nil {
		t.Error("history that is not a list of messages was accepted")
	}
}

func TestAnthropicEffort(t *testing.T) {
	if _, err := NewAnthropicModel(AnthropicConfig{Model: "m", APIKey: "k", Effort: "huge"}); err == nil {
		t.Fatal("an unknown effort was accepted")
	}
	api := &fakeMessagesAPI{t: t, replies: []string{message("end_turn", `{"type":"text","text":"ok"}`, 1, 1)}}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	m, err := NewAnthropicModel(AnthropicConfig{APIKey: "k", Model: "m", BaseURL: srv.URL, Effort: "medium"}, option.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if oc, _ := api.requests[0]["output_config"].(map[string]any); oc["effort"] != "medium" {
		t.Errorf("output_config = %v", api.requests[0]["output_config"])
	}
}
func TestTheReplyNamesTheModelThatAnswered(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{message("end_turn", `{"type":"text","text":"ok"}`, 1, 1)}}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	m, err := NewAnthropicModel(AnthropicConfig{APIKey: "k", Model: "asked-for", BaseURL: srv.URL}, option.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hi"})
	if err != nil || r.Model != "claude-test" {
		t.Fatalf("model = %q, %v", r.Model, err)
	}
}

func TestAnthropicUsageWithoutCacheFields(t *testing.T) {
	// Models other than Claude behind a gateway may report no prompt cache at all
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"openai.gpt-oss-120b","content":[{"type":"text","text":"hi"}],` +
		`"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":3}}`
	api := &fakeMessagesAPI{t: t, replies: []string{body}}
	reply, err := newTestModel(t, api).Start("s", nil).Send(context.Background(), Turn{Text: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Usage != (TokenUsage{Input: 5, Output: 3}) || reply.Text != "hi" || reply.Stop != StopEnd {
		t.Errorf("reply = %+v", reply)
	}
}

func TestTrimResultsShortensPastResultsAndKeepsEveryCallAnswered(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{
		message("tool_use", `{"type":"tool_use","id":"toolu_1","name":"run_query","input":{"source":"warehouse","statement":"SELECT 1"}}`, 10, 2),
		message("tool_use", `{"type":"tool_use","id":"toolu_2","name":"list_sources","input":{}}`, 10, 2),
		message("end_turn", `{"type":"text","text":"Done."}`, 10, 2),
		message("end_turn", `{"type":"text","text":"Again."}`, 10, 2),
	}}
	model := newTestModel(t, api)
	chat, err := model.Chat("conv-1", "the system prompt", testTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := chat.Send(ctx, Turn{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	if _, err := chat.Send(ctx, Turn{Results: []ToolResult{{CallID: "toolu_1", Content: "first result, long"}}}); err != nil {
		t.Fatal(err)
	}
	var seen []PastResult
	chat.TrimResults(func(r PastResult) (string, bool) {
		seen = append(seen, r)
		return "first, short", true
	})
	if len(seen) != 1 || seen[0] != (PastResult{CallID: "toolu_1", Tool: "run_query", Content: "first result, long", Age: 0}) {
		t.Fatalf("trim saw %+v", seen)
	}
	if _, err := chat.Send(ctx, Turn{Results: []ToolResult{{CallID: "toolu_2", Content: "second result", IsError: true}}}); err != nil {
		t.Fatal(err)
	}
	result := func(req map[string]any, msg int) map[string]any {
		return req["messages"].([]any)[msg].(map[string]any)["content"].([]any)[0].(map[string]any)
	}
	sent := result(api.requests[2], 2)
	if sent["tool_use_id"] != "toolu_1" || sent["content"].([]any)[0].(map[string]any)["text"] != "first, short" {
		t.Errorf("the trimmed result is sent in place of the old one: %v", sent)
	}
	if use := result(api.requests[2], 1); use["type"] != "tool_use" || use["id"] != "toolu_1" {
		t.Errorf("its call stays: %v", use)
	}

	// After a round trip through storage, ages count from the latest results
	history, err := chat.History()
	if err != nil {
		t.Fatal(err)
	}
	again, err := model.Chat("conv-1", "the system prompt", testTools(), history)
	if err != nil {
		t.Fatal(err)
	}
	ages := map[string]PastResult{}
	again.TrimResults(func(r PastResult) (string, bool) {
		ages[r.CallID] = r
		return "gone", r.CallID == "toolu_2"
	})
	if ages["toolu_1"].Age != 1 || ages["toolu_2"].Age != 0 || !ages["toolu_2"].IsError || ages["toolu_2"].Tool != "list_sources" {
		t.Errorf("past results = %+v", ages)
	}
	if _, err := again.Send(ctx, Turn{Text: "more"}); err != nil {
		t.Fatal(err)
	}
	last := result(api.requests[3], 4)
	if last["tool_use_id"] != "toolu_2" || last["is_error"] != true || last["content"].([]any)[0].(map[string]any)["text"] != "gone" {
		t.Errorf("a result trimmed after a round trip is sent trimmed: %v", last)
	}
	if kept := result(api.requests[3], 2); kept["content"].([]any)[0].(map[string]any)["text"] != "first, short" {
		t.Errorf("a result left alone is unchanged: %v", kept)
	}
}
