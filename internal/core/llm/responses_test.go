package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toServer sends every request to srv, whatever address it was for.
type toServer struct{ srv *httptest.Server }

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Asked-For", r.URL.String())
	r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(s.srv.URL, "http://")
	return http.DefaultTransport.RoundTrip(r)
}

// fakeResponses is OpenAI's address with a stand-in behind it.
func fakeResponses(t *testing.T, cfg OpenAIConfig, replies ...func(w http.ResponseWriter)) (ChatModel, *fakeChatServer) {
	t.Helper()
	f := &fakeChatServer{t: t, replies: replies}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "https://api.openai.com/v1/responses", r.Header.Get("X-Asked-For"))
		r.URL.Path = "/v1/chat/completions"
		f.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg.BaseURL, cfg.HTTPClient = "https://api.openai.com/v1/", &http.Client{Transport: toServer{srv}}
	if cfg.Model == "" {
		cfg.Model = "gpt-6.1-terra"
	}
	m, err := NewOpenAIModel(cfg)
	require.NoError(t, err)
	return m, f
}

const (
	thinking  = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"c2VhbGVk"}`
	preamble  = `{"type":"message","id":"msg_1","status":"completed","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Looking.","annotations":[]}]}`
	calling   = `{"type":"function_call","id":"fc_1","status":"completed","call_id":"call_1","name":"search","arguments":"{\"query\":\"orders\"}"}`
	finalWord = `{"type":"message","id":"msg_2","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"One table.","annotations":[]}]}`
	used      = `{"input_tokens":120,"input_tokens_details":{"cached_tokens":80,"cache_write_tokens":30},"output_tokens":40,"output_tokens_details":{"reasoning_tokens":25},"total_tokens":160}`
)

func response(status, rest string, items ...string) string {
	return `{"id":"resp_1","object":"response","model":"gpt-6.1-terra-2026","status":"` + status + `","output":[` + strings.Join(items, ",") + `],"usage":` + used + rest + `}`
}

func inputOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	list, ok := body["input"].([]any)
	require.True(t, ok)
	out := make([]map[string]any, len(list))
	for i, v := range list {
		out[i], ok = v.(map[string]any)
		require.True(t, ok)
	}
	return out
}

func asMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &m))
	return m
}

func TestResponsesSendsTheRequestAndWhatTheModelThought(t *testing.T) {
	m, f := fakeResponses(t, OpenAIConfig{APIKey: "sk-1", MaxOutputTokens: 900}, jsonReply(response("completed", "", thinking, preamble, calling)), jsonReply(response("completed", "", finalWord)))
	chat, err := m.Chat("scope-1", "Be brief.", []ToolDef{searchTool}, nil)
	require.NoError(t, err)

	reply, err := chat.Send(context.Background(), Turn{Text: "Where are orders?"})
	require.NoError(t, err)
	assert.Equal(t, "Looking.", reply.Text)
	assert.Equal(t, []ToolCall{{ID: "call_1", Name: "search", Input: json.RawMessage(`{"query":"orders"}`)}}, reply.Calls)
	assert.Equal(t, StopToolUse, reply.Stop)
	assert.Equal(t, TokenUsage{Input: 120, Output: 40, CacheRead: 80, CacheWrite: 30}, reply.Usage)
	assert.Equal(t, "gpt-6.1-terra-2026", reply.Model)

	assert.Equal(t, asMap(t, `{"model":"gpt-6.1-terra","store":false,"max_output_tokens":900,
		"input":[{"type":"message","role":"developer","content":"Conversation scope-1.\n\nBe brief."},{"type":"message","role":"user","content":"Where are orders?"}],
		"tools":[{"type":"function","name":"search","description":"Search the catalog","strict":false,"parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}}]}`), f.bodies[0], "nothing else is sent")
	assert.Equal(t, "Bearer sk-1", f.headers[0].Get("Authorization"))

	// Stored and opened again, as between two messages or after a restart
	history, err := chat.History()
	require.NoError(t, err)
	chat, err = m.Chat("scope-1", "Be brief.", []ToolDef{searchTool}, history)
	require.NoError(t, err)
	reply, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "call_1", Content: "failed", IsError: true}}})
	require.NoError(t, err)
	assert.Equal(t, "One table.", reply.Text)
	assert.Equal(t, StopEnd, reply.Stop)
	sent := inputOf(t, f.bodies[1])
	require.Len(t, sent, 6)
	assert.Equal(t, asMap(t, thinking), sent[2])
	assert.Equal(t, asMap(t, preamble), sent[3])
	assert.Equal(t, asMap(t, calling), sent[4])
	assert.Equal(t, asMap(t, `{"type":"function_call_output","call_id":"call_1","output":"failed"}`), sent[5])
}

func TestResponsesEffortIsSentOnlyWhenSet(t *testing.T) {
	m, f := fakeResponses(t, OpenAIConfig{Effort: "high"}, jsonReply(response("completed", "", finalWord)))
	_, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hi"})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"effort": "high"}, f.bodies[0]["reasoning"])
	assert.InDelta(t, openAIReplyTokens, f.bodies[0]["max_output_tokens"], 0)
}

func event(kind, rest string) string { return `{"type":"` + kind + `"` + rest + `}` }

func TestResponsesStream(t *testing.T) {
	m, f := fakeResponses(t, OpenAIConfig{}, streamReply(
		event("response.created", `,"response":`+response("in_progress", "")),
		event("response.output_item.added", `,"output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"half"}`),
		event("response.output_item.done", `,"output_index":0,"item":`+thinking),
		event("response.output_text.delta", `,"output_index":1,"delta":"Look","obfuscation":"xx"`),
		event("response.output_text.delta", `,"output_index":1,"delta":"ing."`),
		event("response.output_item.done", `,"output_index":1,"item":`+preamble),
		event("response.output_text.delta", `,"output_index":2,"delta":"One table."`),
		event("response.output_item.done", `,"output_index":2,"item":`+finalWord),
		event("response.function_call_arguments.delta", `,"output_index":3,"delta":"{\"query\":"`),
		event("response.output_item.done", `,"output_index":3,"item":`+calling),
		event("response.completed", `,"response":`+response("completed", "")),
	))
	chat, err := m.Chat("s", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	var got strings.Builder
	reply, err := chat.SendStream(context.Background(), Turn{Text: "hi"}, func(s string) { got.WriteString(s) })
	require.NoError(t, err)
	assert.Equal(t, "Looking.\n\nOne table.", reply.Text)
	assert.Equal(t, reply.Text, got.String(), "what was shown is what is kept")
	assert.Len(t, reply.Calls, 1)
	assert.Equal(t, int64(120), reply.Usage.Input)
	assert.Equal(t, true, f.bodies[0]["stream"])
	assert.Equal(t, false, f.bodies[0]["store"])
	history, err := chat.History()
	require.NoError(t, err)
	assert.Contains(t, string(history), "c2VhbGVk")
	assert.NotContains(t, string(history), "half")
}

func TestResponsesStops(t *testing.T) {
	refusal := `{"type":"message","id":"m","role":"assistant","content":[{"type":"refusal","refusal":"I can't."}]}`
	for name, tc := range map[string]struct {
		body, text, detail string
		stop               StopReason
	}{
		"end":    {response("completed", "", finalWord), "One table.", "", StopEnd},
		"cut":    {response("incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, thinking), "", "", StopMaxTokens},
		"filter": {response("incomplete", `,"incomplete_details":{"reason":"content_filter"}`), "", "content_filter", StopRefusal},
		"refuse": {response("completed", "", refusal), "I can't.", "refusal", StopRefusal},
		"other":  {response("cancelled", ""), "", "cancelled", StopOther},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := fakeResponses(t, OpenAIConfig{}, jsonReply(tc.body))
			reply, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hi"})
			require.NoError(t, err)
			assert.Equal(t, tc.text, reply.Text)
			assert.Equal(t, tc.stop, reply.Stop)
			assert.Equal(t, tc.detail, reply.Detail)
		})
	}
}

func TestResponsesReasoningWithNothingAfterItIsNotSentBack(t *testing.T) {
	m, f := fakeResponses(t, OpenAIConfig{}, jsonReply(response("incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, thinking)), jsonReply(response("completed", "", finalWord)))
	c := m.Start("s", nil)
	for range 2 {
		_, err := c.Send(context.Background(), Turn{Text: "hi"})
		require.NoError(t, err)
	}
	assert.Equal(t, asMap(t, `{"type":"message","role":"assistant","content":"(No reply)"}`), inputOf(t, f.bodies[1])[2])
}

func TestResponsesShorteningAResultDropsTheReasoningAfterIt(t *testing.T) {
	second := strings.NewReplacer("call_1", "call_2", "rs_1", "rs_2", "fc_1", "fc_2", "msg_1", "msg_3").Replace
	m, f := fakeResponses(t, OpenAIConfig{},
		jsonReply(response("completed", "", thinking, calling)),
		jsonReply(response("completed", "", second(thinking), second(preamble), second(calling))),
		jsonReply(response("completed", "", finalWord)))
	chat, err := m.Chat("s", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	_, err = chat.Send(context.Background(), Turn{Text: "hi"})
	require.NoError(t, err)
	_, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "call_1", Content: "long"}}})
	require.NoError(t, err)
	var seen []PastResult
	chat.TrimResults(func(p PastResult) (string, bool) { seen = append(seen, p); return "short", true })
	assert.Equal(t, []PastResult{{CallID: "call_1", Tool: "search", Content: "long"}}, seen)
	_, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "call_2", Content: "x"}}})
	require.NoError(t, err)
	sent := inputOf(t, f.bodies[2])
	require.Len(t, sent, 8)
	assert.Equal(t, asMap(t, thinking), sent[2], "it came before the change")
	assert.Equal(t, "short", sent[4]["output"])
	assert.Equal(t, asMap(t, `{"type":"message","role":"assistant","phase":"commentary","content":"Looking."}`), sent[5])
	assert.Equal(t, asMap(t, `{"type":"function_call","call_id":"call_2","name":"search","arguments":"{\"query\":\"orders\"}"}`), sent[6])
}

func TestResponsesReasoningOpenAICannotReadIsLeftOut(t *testing.T) {
	refused := statusReply(http.StatusBadRequest, nil, `{"error":{"message":"could not be verified","type":"invalid_request_error","code":"invalid_encrypted_content"}}`)
	m, f := fakeResponses(t, OpenAIConfig{}, jsonReply(response("completed", "", thinking, finalWord)), refused, jsonReply(response("completed", "", finalWord)))
	c := m.Start("s", nil)
	for range 2 {
		_, err := c.Send(context.Background(), Turn{Text: "hi"})
		require.NoError(t, err)
	}
	require.Len(t, f.bodies, 3)
	raw, err := json.Marshal(f.bodies[2])
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "encrypted_content")
	assert.NotContains(t, string(raw), "msg_2")
}

func TestResponsesContinuesAHistoryOfChatCompletions(t *testing.T) {
	old := `{"protocol":"openai-chat","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"search","arguments":"{}"}}]},{"role":"tool","content":"found","tool_call_id":"c1","is_error":true},{"role":"assistant","content":"Done."}]}`
	m, f := fakeResponses(t, OpenAIConfig{}, jsonReply(response("completed", "", finalWord)))
	chat, err := m.Chat("s", "s", nil, json.RawMessage(old))
	require.NoError(t, err)
	_, err = chat.Send(context.Background(), Turn{Text: "more"})
	require.NoError(t, err)
	want := asMap(t, `{"input":[{"type":"message","role":"developer","content":"Conversation s.\n\ns"},{"type":"message","role":"user","content":"hi"},{"type":"function_call","call_id":"c1","name":"search","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"found"},{"type":"message","role":"assistant","content":"Done."},{"type":"message","role":"user","content":"more"}]}`)
	assert.Equal(t, want["input"], f.bodies[0]["input"])

	history, err := chat.History()
	require.NoError(t, err)
	elsewhere, _ := newFakeOpenAI(t, OpenAIConfig{})
	_, err = elsewhere.Chat("s", "s", nil, history)
	require.ErrorIs(t, err, ErrForeignHistory, "nothing of it goes to another server")
	_, err = m.Chat("s", "s", nil, json.RawMessage(`[{"role":"user"}]`))
	require.ErrorIs(t, err, ErrForeignHistory)
}

func TestResponsesGoesOnFromWhatAnotherModelBegan(t *testing.T) {
	past := []Exchange{{Turn: Turn{Text: "hi"}, Reply: Reply{Text: "Looking.", Calls: []ToolCall{{ID: "toolu_x", Name: "search", Input: json.RawMessage(`{"query":"a"}`)}}}}}
	m, f := fakeResponses(t, OpenAIConfig{}, jsonReply(response("completed", "", finalWord)))
	chat, err := m.(SeededModel).Seed("s", "s", []ToolDef{searchTool}, past)
	require.NoError(t, err)
	_, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "toolu_x", Content: "found"}}})
	require.NoError(t, err)
	sent := inputOf(t, f.bodies[0])
	require.Len(t, sent, 5)
	assert.Equal(t, "call00001", sent[3]["call_id"])
	assert.Equal(t, "call00001", sent[4]["call_id"])
}

func TestResponsesErrors(t *testing.T) {
	was := askAgainWait
	askAgainWait = time.Millisecond
	t.Cleanup(func() { askAgainWait = was })
	ok := jsonReply(response("completed", "", finalWord))
	streamed := streamReply(event("response.output_item.done", `,"output_index":0,"item":`+finalWord), event("response.completed", `,"response":`+response("completed", "")))
	send := func(stream bool, replies ...func(http.ResponseWriter)) (*Reply, int, error) {
		m, f := fakeResponses(t, OpenAIConfig{APIKey: "sk-secret"}, replies...)
		chat, err := m.Chat("s", "s", nil, nil)
		require.NoError(t, err)
		var reply *Reply
		if stream {
			reply, err = chat.SendStream(context.Background(), Turn{Text: "hi"}, func(string) {})
		} else {
			reply, err = chat.Send(context.Background(), Turn{Text: "hi"})
		}
		return reply, len(f.bodies), err
	}

	_, n, err := send(false, statusReply(400, nil, `{"error":{"message":"bad key sk-secret","code":"x"}}`))
	require.EqualError(t, err, "responses api: status 400: bad key [redacted]")
	assert.Equal(t, 1, n)

	_, _, err = send(false, statusReply(400, nil, `{"error":{"message":"Too long.","code":"context_length_exceeded"}}`))
	require.ErrorIs(t, err, ErrContextOverflow)

	_, n, err = send(true, streamReply(event("error", `,"code":"context_length_exceeded","message":"Too long."`)))
	require.ErrorIs(t, err, ErrContextOverflow)
	assert.Equal(t, 1, n, "it would come again")

	_, n, err = send(true, streamReply(event("response.failed", `,"response":`+response("failed", `,"error":{"code":"invalid_prompt","message":"No."}`))))
	require.EqualError(t, err, "responses api: the reply broke off: No.")
	assert.Equal(t, 1, n)
	assert.Equal(t, int64(40), Broken(err)[0].Output, "it was paid for")

	for name, first := range map[string]func(http.ResponseWriter){
		"no end":  streamReply(event("response.output_text.delta", `,"output_index":0,"delta":""`)),
		"failed":  streamReply(event("response.failed", `,"response":`+response("failed", `,"error":{"code":"server_error","message":"Oops."}`))),
		"nested":  streamReply(event("error", `,"error":{"type":"server_error","message":"Oops."}`)),
		"no JSON": streamReply(`{"type":`),
	} {
		reply, n, err := send(true, first, streamed)
		require.NoError(t, err, name)
		assert.Equal(t, 2, n, name)
		assert.Equal(t, "One table.", reply.Text, name)
		assert.Len(t, reply.Broken, 1, name)
	}
	_, n, err = send(false, jsonReply(response("failed", `,"error":{"code":"server_error","message":"Oops."}`)), ok)
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	for _, body := range []string{`<html>`, `{}`, `{"choices":[]}`} {
		_, _, err = send(false, jsonReply(body))
		require.True(t, errors.Is(err, ErrNotAModelAPI), body)
	}
	_, _, err = send(false, statusReply(429, map[string]string{"Retry-After": "600"}, `{"error":{"message":"slow down"}}`))
	require.ErrorIs(t, err, ErrRateLimited)
}

func TestOnlyOpenAIsOwnAddressSpeaksResponses(t *testing.T) {
	for base, own := range map[string]bool{"https://api.openai.com/v1": true, "https://eu.api.openai.com/v1": true, "https://openrouter.ai/api/v1": false, "http://localhost:11434/v1": false, "https://x.openai.azure.com/openai/v1": false} {
		m, err := NewOpenAIModel(OpenAIConfig{BaseURL: base, Model: "gpt-6.1-terra"})
		require.NoError(t, err)
		_, is := m.(*responsesModel)
		assert.Equal(t, own, is, base)
	}
}

func TestResponsesKeepsTheTextOfAMessageCutOff(t *testing.T) {
	cut := `{"type":"message","id":"msg_9","status":"incomplete","role":"assistant","content":[{"type":"output_text","text":"Half an ans","annotations":[]}]}`
	cutCall := `{"type":"function_call","id":"fc_9","status":"incomplete","call_id":"call_9","name":"search","arguments":"{\"q"}`
	m, _ := fakeResponses(t, OpenAIConfig{}, streamReply(
		event("response.output_item.done", `,"output_index":0,"item":`+thinking),
		event("response.output_text.delta", `,"output_index":1,"delta":"Half an ans"`),
		event("response.incomplete", `,"response":`+response("incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, thinking, cut, cutCall))))
	reply, err := m.Start("s", nil).(Chat).SendStream(context.Background(), Turn{Text: "x"}, func(string) {})
	require.NoError(t, err)
	assert.Equal(t, StopMaxTokens, reply.Stop)
	assert.Equal(t, "Half an ans", reply.Text)
	assert.Empty(t, reply.Calls, "a call that was cut off is not run")
}

func TestResponsesACallWhoseReasoningIsMissingLosesItsID(t *testing.T) {
	m, f := fakeResponses(t, OpenAIConfig{}, jsonReply(response("completed", "", `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":null}`, calling)), jsonReply(response("completed", "", finalWord)))
	c := m.Start("s", []ToolDef{searchTool})
	_, err := c.Send(context.Background(), Turn{Text: "x"})
	require.NoError(t, err)
	_, err = c.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "call_1", Content: "two"}}})
	require.NoError(t, err)
	sent := inputOf(t, f.bodies[1])
	require.Len(t, sent, 4)
	assert.Equal(t, "call_1", sent[2]["call_id"])
	assert.NotContains(t, sent[2], "id")
}
