package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// objectServer refuses a request that holds a call whose arguments are not a JSON object, in Ollama's words, and otherwise gives the next reply.
func objectServer(t *testing.T, replies ...string) (ChatModel, *[]openAIRequest) {
	t.Helper()
	var taken []openAIRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		for _, m := range req.Messages {
			for _, c := range m.ToolCalls {
				var object map[string]any
				if json.Unmarshal([]byte(c.Function.Arguments), &object) != nil {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":{"message":"invalid tool call arguments","type":"invalid_request_error"}}`)
					return
				}
			}
		}
		if !assert.Less(t, len(taken), len(replies), "no reply queued") {
			return
		}
		taken = append(taken, req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, replies[len(taken)-1])
	}))
	t.Cleanup(srv.Close)
	m, err := NewOpenAIModel(OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	require.NoError(t, err)
	return m, &taken
}

const doneReply = `{"choices":[{"message":{"content":"Done."},"finish_reason":"stop"}]}`

// A model can write arguments that are no JSON object, and a server such as vLLM passes them on. The harness is still told what it wrote, and the conversation can go on with a server that takes only objects.
func TestAConversationGoesOnAfterArgumentsThatAreNoObject(t *testing.T) {
	for arguments, c := range map[string]struct{ told, kept string }{
		`{"query": oops`: {told: `"{\"query\": oops"`, kept: `{"input":"{\"query\": oops"}`},
		`"orders"`:       {told: `"orders"`, kept: `{"input":"orders"}`},
		`["orders"]`:     {told: `["orders"]`, kept: `{"input":["orders"]}`},
		`null`:           {told: `null`, kept: `{}`},
		`{"query":"x"}`:  {told: `{"query":"x"}`, kept: `{"query":"x"}`},
	} {
		t.Run(arguments, func(t *testing.T) {
			quoted, err := json.Marshal(arguments)
			require.NoError(t, err)
			m, taken := objectServer(t, `{"choices":[{"message":{"tool_calls":[{"id":"1","type":"function","function":{"name":"search","arguments":`+string(quoted)+`}}]},"finish_reason":"tool_calls"}]}`, doneReply)
			chat := m.Start("s", []ToolDef{searchTool})
			reply, err := chat.Send(context.Background(), Turn{Text: "find orders"})
			require.NoError(t, err)
			require.Len(t, reply.Calls, 1)
			assert.Equal(t, c.told, string(reply.Calls[0].Input), "what the harness reads, and answers, is as the model wrote it")

			_, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "1", Content: "input is not a JSON object", IsError: true}}})
			require.NoError(t, err)
			sent := (*taken)[1].Messages
			assert.Equal(t, c.kept, sent[2].ToolCalls[0].Function.Arguments)
			assert.Equal(t, "input is not a JSON object", *sent[3].Content)
		})
	}
}

// A conversation stored before arguments were kept as an object goes on once it is opened again.
func TestAStoredConversationWithArgumentsThatAreNoObjectGoesOn(t *testing.T) {
	const stored = `{"protocol":"openai-chat","messages":[
		{"role":"user","content":"find orders"},
		{"role":"assistant","content":null,"tool_calls":[
			{"id":"1","type":"function","function":{"name":"search","arguments":"\"{\\\"query\\\": oops\""}},
			{"id":"2","type":"function","function":{"name":"search","arguments":"{\"query\":\"orders\"}"}}]},
		{"role":"tool","tool_call_id":"1","content":"input is not a JSON object","is_error":true},
		{"role":"tool","tool_call_id":"2","content":"orders"}]}`
	m, taken := objectServer(t, doneReply)
	chat, err := m.Chat("c", "s", []ToolDef{searchTool}, json.RawMessage(stored))
	require.NoError(t, err)
	_, err = chat.Send(context.Background(), Turn{Text: "and?"})
	require.NoError(t, err)
	calls := (*taken)[0].Messages[2].ToolCalls
	assert.Equal(t, `{"input":"{\"query\": oops"}`, calls[0].Function.Arguments)
	assert.Equal(t, `{"query":"orders"}`, calls[1].Function.Arguments, "a call that was well formed is not touched")
}

// A gateway that serves another model over the Messages API can pass on an input that is no object, which the API documents as one, so it is kept and opened by the same rule.
func TestAnAnthropicConversationKeepsEveryInputAsAnObject(t *testing.T) {
	const call = `{"type":"tool_use","id":"t1","name":"list_sources","input":`
	for input, kept := range map[string]string{
		`"orders"`:       `{"input":"orders"}`,
		`["orders"]`:     `{"input":["orders"]}`,
		`null`:           `{}`,
		`{"query":null}`: `{"query":null}`,
	} {
		t.Run(input, func(t *testing.T) {
			sent := func(api *fakeMessagesAPI, request int) string {
				message := api.requests[request]["messages"].([]any)[1].(map[string]any)
				return asJSON(t, message["content"].([]any)[0].(map[string]any)["input"])
			}
			api := &fakeMessagesAPI{t: t, replies: []string{message("tool_use", call+input+`}`, 1, 1), message("end_turn", `{"type":"text","text":"Done."}`, 1, 1)}}
			chat, err := newTestModel(t, api).Chat("c", "s", testTools(), nil)
			require.NoError(t, err)
			reply, err := chat.Send(context.Background(), Turn{Text: "find orders"})
			require.NoError(t, err)
			require.Len(t, reply.Calls, 1)
			assert.Equal(t, string(withoutNulls(json.RawMessage(input))), string(reply.Calls[0].Input), "what the harness reads, and answers, is as the model wrote it")
			_, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "t1", Content: "input is not a JSON object", IsError: true}}})
			require.NoError(t, err)
			assert.JSONEq(t, kept, sent(api, 1))

			api = &fakeMessagesAPI{t: t, replies: []string{message("end_turn", `{"type":"text","text":"Done."}`, 1, 1)}}
			chat, err = newTestModel(t, api).Chat("c", "s", testTools(), json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"find orders"}]},{"role":"assistant","content":[`+call+input+`}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"input is not a JSON object"}],"is_error":true}]}]`))
			require.NoError(t, err)
			_, err = chat.Send(context.Background(), Turn{Text: "and?"})
			require.NoError(t, err)
			assert.JSONEq(t, kept, sent(api, 0), "a stored conversation is brought up to the rule")
		})
	}
}
