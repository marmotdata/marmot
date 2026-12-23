package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeChatServer answers chat completions with the replies queued in order and records each request.
type fakeChatServer struct {
	t       *testing.T
	mu      sync.Mutex
	replies []func(w http.ResponseWriter)
	bodies  []map[string]any
	headers []http.Header
}

func (f *fakeChatServer) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/v1/chat/completions" {
		f.t.Errorf("unexpected path %s", r.URL.Path)
	}
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	require.NoError(f.t, json.Unmarshal(raw, &body))
	f.bodies = append(f.bodies, body)
	f.headers = append(f.headers, r.Header.Clone())
	if len(f.replies) == 0 {
		f.t.Error("no reply queued")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	next := f.replies[0]
	f.replies = f.replies[1:]
	next(w)
}

func jsonReply(body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func statusReply(code int, header map[string]string, body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func streamReply(chunks ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
}

func newFakeOpenAI(t *testing.T, cfg OpenAIConfig, replies ...func(w http.ResponseWriter)) (ChatModel, *fakeChatServer) {
	t.Helper()
	f := &fakeChatServer{t: t, replies: replies}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	cfg.BaseURL = srv.URL + "/v1/"
	if cfg.Model == "" {
		cfg.Model = "gpt-oss:20b"
	}
	m, err := NewOpenAIModel(cfg)
	require.NoError(t, err)
	return m, f
}

var searchTool = ToolDef{Name: "search", Description: "Search the catalog", Schema: map[string]any{"query": map[string]any{"type": "string"}}, Required: []string{"query"}}

func TestOpenAIConfigIsChecked(t *testing.T) {
	for name, cfg := range map[string]OpenAIConfig{
		"no model":       {BaseURL: "http://localhost:11434/v1"},
		"no base URL":    {Model: "m"},
		"not http":       {Model: "m", BaseURL: "file:///etc/passwd"},
		"unknown effort": {Model: "m", BaseURL: "http://localhost/v1", Effort: "max"},
	} {
		_, err := NewOpenAIModel(cfg)
		assert.Error(t, err, name)
	}
}

func TestOpenAISendsTheRequestAndReadsAnAnswer(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{APIKey: "sk-local", Effort: "low", MaxOutputTokens: 123},
		jsonReply(`{"model":"gpt-oss:20b","choices":[{"message":{"content":"<think>count rows</think>There are 42 orders.","reasoning":"hidden"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":60}}}`))

	reply, err := m.Start("You are Marmot.", []ToolDef{searchTool}).Send(context.Background(), Turn{Text: "How many orders?"})
	require.NoError(t, err)

	assert.Equal(t, "There are 42 orders.", reply.Text)
	assert.Equal(t, StopEnd, reply.Stop)
	assert.Equal(t, "gpt-oss:20b", reply.Model)
	assert.Equal(t, TokenUsage{Input: 100, Output: 7, CacheRead: 60}, reply.Usage)

	body := f.bodies[0]
	assert.Equal(t, "gpt-oss:20b", body["model"])
	assert.Equal(t, float64(123), body["max_tokens"])
	assert.Equal(t, "low", body["reasoning_effort"])
	assert.Nil(t, body["stream"])
	assert.Equal(t, "Bearer sk-local", f.headers[0].Get("Authorization"))

	messages := body["messages"].([]any)
	require.Len(t, messages, 2)
	system := messages[0].(map[string]any)
	assert.Equal(t, "system", system["role"])
	assert.True(t, strings.HasPrefix(system["content"].(string), "Conversation "))
	assert.True(t, strings.HasSuffix(system["content"].(string), "You are Marmot."))
	assert.Equal(t, map[string]any{"role": "user", "content": "How many orders?"}, messages[1])

	tools := body["tools"].([]any)
	require.Len(t, tools, 1)
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	assert.Equal(t, "search", fn["name"])
	assert.Equal(t, map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}, "required": []any{"query"}}, fn["parameters"])
}

func TestOpenAISendsNoKeyOrEffortWhenUnset(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(`{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}]}`))
	_, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hello"})
	require.NoError(t, err)
	assert.Empty(t, f.headers[0].Get("Authorization"))
	assert.NotContains(t, f.bodies[0], "reasoning_effort")
	assert.NotContains(t, f.bodies[0], "tools")
}

func TestOpenAIToolCallsAndResults(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{},
		jsonReply(`{"choices":[{"message":{"content":null,"tool_calls":[
			{"id":"call_1","type":"function","function":{"name":"search<|channel|>commentary","arguments":"{\"query\":\"orders\",\"limit\":null}"}},
			{"type":"function","function":{"name":"searchjson","arguments":""}},
			{"id":"call_3","type":"function","function":{"name":"search","arguments":"query=orders"}}
		]},"finish_reason":"tool_calls"}]}`),
		jsonReply(`{"choices":[{"message":{"content":"Found it."},"finish_reason":"stop"}]}`))

	conv := m.Start("s", []ToolDef{searchTool})
	reply, err := conv.Send(context.Background(), Turn{Text: "find orders"})
	require.NoError(t, err)

	assert.Equal(t, StopToolUse, reply.Stop)
	require.Len(t, reply.Calls, 3)
	assert.Equal(t, ToolCall{ID: "call_1", Name: "search", Input: json.RawMessage(`{"query":"orders"}`)}, reply.Calls[0])
	assert.True(t, strings.HasPrefix(reply.Calls[1].ID, "call_"), "a call with no id gets one")
	assert.Equal(t, "search", reply.Calls[1].Name)
	assert.JSONEq(t, `{}`, string(reply.Calls[1].Input))
	assert.JSONEq(t, `"query=orders"`, string(reply.Calls[2].Input), "arguments that are not JSON stay visible as a string")

	_, err = conv.Send(context.Background(), Turn{Results: []ToolResult{
		{CallID: "call_1", Content: "orders table"},
		{CallID: reply.Calls[1].ID, Content: "missing query", IsError: true},
		{CallID: "call_3", Content: "not an object", IsError: true},
	}})
	require.NoError(t, err)

	messages := f.bodies[1]["messages"].([]any)
	require.Len(t, messages, 6)
	assistant := messages[2].(map[string]any)
	assert.Equal(t, "assistant", assistant["role"])
	calls := assistant["tool_calls"].([]any)
	first := calls[0].(map[string]any)
	assert.Equal(t, "call_1", first["id"])
	assert.Equal(t, map[string]any{"name": "search", "arguments": `{"query":"orders"}`}, first["function"])
	assert.NotContains(t, first, "index")
	result := messages[3].(map[string]any)
	assert.Equal(t, map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "orders table"}, result)
	assert.NotContains(t, messages[4].(map[string]any), "is_error", "is_error is never sent")
}

func TestOpenAIStopReasons(t *testing.T) {
	for finish, want := range map[string]StopReason{"stop": StopEnd, "length": StopMaxTokens, "content_filter": StopRefusal, "tool_calls": StopToolUse, "weird": StopOther} {
		m, _ := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(`{"choices":[{"message":{"content":"x"},"finish_reason":"`+finish+`"}]}`))
		reply, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "q"})
		require.NoError(t, err)
		assert.Equal(t, want, reply.Stop, finish)
	}
	// A server that ends a turn asking for tools with "stop" still gets its calls answered.
	m, _ := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(`{"choices":[{"message":{"tool_calls":[{"id":"a","function":{"name":"search","arguments":"{}"}}]},"finish_reason":"stop"}]}`))
	reply, err := m.Start("s", []ToolDef{searchTool}).Send(context.Background(), Turn{Text: "q"})
	require.NoError(t, err)
	assert.Equal(t, StopToolUse, reply.Stop)
}

func TestOpenAIStreamsTextAndAssemblesToolCalls(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{},
		streamReply(
			`{"model":"qwen3","choices":[{"delta":{"reasoning_content":"let me think"}}]}`,
			`{"choices":[{"delta":{"content":"<think>sec"}}]}`,
			`{"choices":[{"delta":{"content":"ret</think>Look"}}]}`,
			`{"choices":[{"delta":{"content":"ing up orders."}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"sea","arguments":"{\"qu"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"rch","arguments":"ery\":\"orders\"}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"search","arguments":"{\"query\":\"x\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":12}}`,
		))

	var streamed strings.Builder
	chat, err := m.Chat("scope-1", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	reply, err := chat.SendStream(context.Background(), Turn{Text: "orders?"}, func(s string) { streamed.WriteString(s) })
	require.NoError(t, err)

	assert.Equal(t, "Looking up orders.", streamed.String())
	assert.Equal(t, "Looking up orders.", reply.Text)
	assert.Equal(t, "qwen3", reply.Model)
	assert.Equal(t, StopToolUse, reply.Stop)
	assert.Equal(t, TokenUsage{Input: 50, Output: 12}, reply.Usage)
	require.Len(t, reply.Calls, 2)
	assert.Equal(t, ToolCall{ID: "c1", Name: "search", Input: json.RawMessage(`{"query":"orders"}`)}, reply.Calls[0])
	assert.Equal(t, "c2", reply.Calls[1].ID)

	assert.Equal(t, true, f.bodies[0]["stream"])
	assert.Equal(t, map[string]any{"include_usage": true}, f.bodies[0]["stream_options"])

	history, err := chat.History()
	require.NoError(t, err)
	assert.NotContains(t, string(history), "let me think", "reasoning is never kept")
	assert.NotContains(t, string(history), "secret")
}

func TestOpenAIHistoryRoundTripsAndRefusesTheOtherProtocol(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{},
		jsonReply(`{"choices":[{"message":{"content":"first answer"},"finish_reason":"stop"}]}`),
		jsonReply(`{"choices":[{"message":{"content":"second answer"},"finish_reason":"stop"}]}`))
	chat, err := m.Chat("scope", "s", nil, nil)
	require.NoError(t, err)
	_, err = chat.Send(context.Background(), Turn{Text: "one"})
	require.NoError(t, err)
	history, err := chat.History()
	require.NoError(t, err)

	again, err := m.Chat("scope", "s", nil, history)
	require.NoError(t, err)
	_, err = again.Send(context.Background(), Turn{Text: "two"})
	require.NoError(t, err)
	messages := f.bodies[1]["messages"].([]any)
	require.Len(t, messages, 4)
	assert.Equal(t, "first answer", messages[2].(map[string]any)["content"])

	_, err = m.Chat("scope", "s", nil, json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"hi"}]}]`))
	assert.ErrorIs(t, err, ErrForeignHistory)
	_, err = m.Chat("scope", "s", nil, json.RawMessage(`{"protocol":"other","messages":[]}`))
	assert.ErrorIs(t, err, ErrForeignHistory)

	claude, err := NewAnthropicModel(AnthropicConfig{Model: "claude", APIKey: "k"})
	require.NoError(t, err)
	_, err = claude.Chat("scope", "s", nil, history)
	assert.ErrorIs(t, err, ErrForeignHistory)
}

func TestOpenAITrimResults(t *testing.T) {
	m, _ := newFakeOpenAI(t, OpenAIConfig{},
		jsonReply(`{"choices":[{"message":{"tool_calls":[{"id":"a","function":{"name":"search","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`),
		jsonReply(`{"choices":[{"message":{"tool_calls":[{"id":"b","function":{"name":"search","arguments":"{}"}},{"id":"c","function":{"name":"search","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`),
		jsonReply(`{"choices":[{"message":{"content":"done"},"finish_reason":"stop"}]}`))
	chat, err := m.Chat("scope", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	ctx := context.Background()
	_, err = chat.Send(ctx, Turn{Text: "q"})
	require.NoError(t, err)
	_, err = chat.Send(ctx, Turn{Results: []ToolResult{{CallID: "a", Content: "old result"}}})
	require.NoError(t, err)
	_, err = chat.Send(ctx, Turn{Results: []ToolResult{{CallID: "b", Content: "new b"}, {CallID: "c", Content: "new c", IsError: true}}})
	require.NoError(t, err)

	seen := map[string]PastResult{}
	chat.TrimResults(func(r PastResult) (string, bool) {
		seen[r.CallID] = r
		return "trimmed", r.Age > 0
	})
	assert.Equal(t, PastResult{CallID: "a", Tool: "search", Content: "old result", Age: 1}, seen["a"])
	assert.Equal(t, PastResult{CallID: "c", Tool: "search", Content: "new c", IsError: true, Age: 0}, seen["c"])
	assert.Equal(t, 0, seen["b"].Age)

	history, err := chat.History()
	require.NoError(t, err)
	assert.Contains(t, string(history), "trimmed")
	assert.NotContains(t, string(history), "old result")
	assert.Contains(t, string(history), "new b")
}

func TestOpenAIRetriesServerErrorsOnly(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{},
		statusReply(http.StatusBadGateway, nil, "bad gateway"),
		jsonReply(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	reply, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "q"})
	require.NoError(t, err)
	assert.Equal(t, "ok", reply.Text)
	assert.Len(t, f.bodies, 2)

	m, f = newFakeOpenAI(t, OpenAIConfig{}, statusReply(http.StatusNotFound, nil, `{"error":{"message":"model \"gpt-oss:99b\" not found, try pulling it first"}}`))
	_, err = m.Start("s", nil).Send(context.Background(), Turn{Text: "q"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status 404")
	assert.Contains(t, err.Error(), `model "gpt-oss:99b" not found`)
	assert.Len(t, f.bodies, 1, "a 4xx is not retried")
}

func TestOpenAIBusyServerFailsFastWithItsWait(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{}, statusReply(http.StatusTooManyRequests, map[string]string{"Retry-After": "3600"}, `{"error":"slow down"}`))
	_, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "q"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrRateLimited))
	wait, ok := RetryAfter(err)
	assert.True(t, ok)
	assert.Equal(t, float64(3600), wait.Seconds())
	assert.Len(t, f.bodies, 1, "a wait past the budget is not slept through")
}

func TestOpenAIEmptyTurnIsRefused(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{})
	_, err := m.Start("s", nil).Send(context.Background(), Turn{})
	assert.Error(t, err)
	assert.Empty(t, f.bodies)
}

func TestErrorDetailIsShortAndPlain(t *testing.T) {
	long := strings.Repeat("x", 1000)
	assert.Equal(t, maxErrorDetail+1, len([]rune(errorDetail(strings.NewReader(`{"error":{"message":"`+long+`"}}`), ""))))
	assert.Equal(t, "hidden text", errorDetail(strings.NewReader("hidden\u200b text"), ""))
	assert.Equal(t, "no message", errorDetail(strings.NewReader(""), ""))
	assert.Equal(t, "502 Bad & Gateway", errorDetail(strings.NewReader("<!DOCTYPE HTML>\n<html><head><style>p{}</style><title>502 Bad &amp;\n Gateway</title></head><body><h1>x</h1></body></html>"), ""))
	assert.Equal(t, "no message", errorDetail(strings.NewReader("<html><body><h1>Oops</h1></body></html>"), ""))
	assert.Equal(t, "Proxy error", errorDetail(strings.NewReader(`{"error":{"message":"<html><title>Proxy error</title></html>"}}`), ""))
	assert.Equal(t, "<think> is not a role", errorDetail(strings.NewReader("<think> is not a role"), ""))
}
