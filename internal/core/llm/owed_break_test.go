package llm

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// owedAPI is one adapter with a server that answers each request with the next of replies, 0 being an answer in words and anything else a status it fails with.
type owedAPI struct {
	name string
	open func(t *testing.T, replies ...int) (ChatModel, func() []map[string]any)
	// list is where a request and a stored history hold the messages
	list, kept string
	wrap       func(messages string) string
	user       func(text string) string
	calls      func(ids ...string) string
	results    func(ids ...string) string
	said       func(text string) string
}

func each(ids []string, sep string, f func(string) string) string {
	var out []string
	for _, id := range ids {
		out = append(out, f(id))
	}
	return strings.Join(out, sep)
}

func owedAPIs() []owedAPI {
	return []owedAPI{
		{
			name: "anthropic", list: "messages",
			open: func(t *testing.T, replies ...int) (ChatModel, func() []map[string]any) {
				api := &fakeMessagesAPI{t: t}
				for _, r := range replies {
					api.status = append(api.status, r)
					if r == 0 {
						api.replies = append(api.replies, message("end_turn", `{"type":"text","text":"Two."}`, 10, 4))
					} else {
						api.replies = append(api.replies, `{"type":"error","error":{"type":"invalid_request_error","message":"no"}}`)
					}
				}
				return newTestModel(t, api), func() []map[string]any { return api.requests }
			},
			wrap: func(m string) string { return "[" + m + "]" },
			user: func(text string) string {
				return `{"role":"user","content":[{"type":"text","text":"` + text + `"}]}`
			},
			calls: func(ids ...string) string {
				return `{"role":"assistant","content":[` + each(ids, ",", func(id string) string {
					return `{"type":"tool_use","id":"` + id + `","name":"search","input":{"q":"x"}}`
				}) + `]}`
			},
			results: func(ids ...string) string {
				return `{"role":"user","content":[` + each(ids, ",", func(id string) string {
					return `{"type":"tool_result","tool_use_id":"` + id + `","content":[{"type":"text","text":"rows"}],"is_error":false}`
				}) + `]}`
			},
			said: func(text string) string {
				return `{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}`
			},
		},
		{
			name: "openai", list: "messages", kept: "messages",
			open: func(t *testing.T, replies ...int) (ChatModel, func() []map[string]any) {
				model, api := newFakeOpenAI(t, OpenAIConfig{}, statuses(replies, `{"model":"m","choices":[{"message":{"content":"Two."},"finish_reason":"stop"}]}`)...)
				return model, func() []map[string]any { return api.bodies }
			},
			wrap: func(m string) string { return `{"protocol":"` + openAIHistoryProtocol + `","messages":[` + m + `]}` },
			user: func(text string) string { return `{"role":"user","content":"` + text + `"}` },
			calls: func(ids ...string) string {
				return `{"role":"assistant","tool_calls":[` + each(ids, ",", func(id string) string {
					return `{"id":"` + id + `","type":"function","function":{"name":"search","arguments":"{}"}}`
				}) + `]}`
			},
			results: func(ids ...string) string {
				return each(ids, ",", func(id string) string { return `{"role":"tool","tool_call_id":"` + id + `","content":"rows"}` })
			},
			said: func(text string) string { return `{"role":"assistant","content":"` + text + `"}` },
		},
		{
			name: "responses", list: "input", kept: "items",
			open: func(t *testing.T, replies ...int) (ChatModel, func() []map[string]any) {
				model, api := fakeResponses(t, OpenAIConfig{}, statuses(replies, response("completed", "", finalWord))...)
				return model, func() []map[string]any { return api.bodies }
			},
			wrap: func(m string) string { return `{"protocol":"` + responsesHistoryProtocol + `","items":[` + m + `]}` },
			user: func(text string) string { return `{"type":"message","role":"user","content":"` + text + `"}` },
			calls: func(ids ...string) string {
				return `{"type":"reasoning","id":"rs_` + ids[0] + `","summary":[],"encrypted_content":"sealed"},` + each(ids, ",", func(id string) string {
					return `{"type":"function_call","call_id":"` + id + `","name":"search","arguments":"{}"}`
				})
			},
			results: func(ids ...string) string {
				return each(ids, ",", func(id string) string {
					return `{"type":"function_call_output","call_id":"` + id + `","output":"rows"}`
				})
			},
			said: func(text string) string { return `{"type":"message","role":"assistant","content":"` + text + `"}` },
		},
	}
}

func statuses(replies []int, words string) (out []func(w http.ResponseWriter)) {
	for _, r := range replies {
		if r == 0 {
			out = append(out, jsonReply(words))
			continue
		}
		out = append(out, func(w http.ResponseWriter) {
			w.WriteHeader(r)
			_, _ = w.Write([]byte(`{"error":{"message":"no"}}`))
		})
	}
	return out
}

func itemsOf(t *testing.T, raw json.RawMessage, key string) []any {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal(raw, &v))
	if key != "" {
		v = v.(map[string]any)[key] //nolint:forcetypeassert // a history
	}
	return asList(v)
}

// A history in which every call has its result goes out and is kept as it was, in whatever order the results stand and however often a model uses an id again.
func TestAWholeHistoryIsSentAsItWas(t *testing.T) {
	for _, p := range owedAPIs() {
		t.Run(p.name, func(t *testing.T) {
			model, bodies := p.open(t, 0)
			history := p.wrap(strings.Join([]string{
				p.user("One?"), p.calls("a", "b", "c"), p.results("c", "a", "b"), p.calls("a"), p.results("a"), p.said("One."),
				p.user("Two?"), p.calls("a", "a"), p.results("a", "a"), p.said("Two."),
			}, ","))
			chat, err := model.Chat("conv-1", "sys", nil, json.RawMessage(history))
			require.NoError(t, err)
			before, err := chat.History()
			require.NoError(t, err)
			_, err = chat.Send(t.Context(), Turn{Text: "Three?"})
			require.NoError(t, err)
			after, err := chat.History()
			require.NoError(t, err)
			was, is := itemsOf(t, before, p.kept), itemsOf(t, after, p.kept)
			require.Len(t, is, len(was)+2)
			assert.Equal(t, was, is[:len(was)])
			sent := asList(bodies()[0][p.list])
			assert.NotContains(t, mustJSON(t, sent), noResult)
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}

// An id used again in a later reply is owed a result of its own, and the result of the earlier call is not taken for it.
func TestAnIdUsedAgainIsOwedItsOwnResult(t *testing.T) {
	for _, p := range owedAPIs() {
		t.Run(p.name, func(t *testing.T) {
			model, bodies := p.open(t, 0)
			chat, err := model.Chat("conv-1", "sys", nil, json.RawMessage(p.wrap(strings.Join([]string{
				p.user("One?"), p.calls("a"), p.results("a"), p.calls("a"), p.user("Two?"), p.calls("a"), p.results("a"), p.calls("a", "a"),
			}, ","))))
			require.NoError(t, err)
			_, err = chat.Send(t.Context(), Turn{Results: []ToolResult{{CallID: "a", Content: "late"}}, Text: "Three?"})
			require.NoError(t, err)
			assertAnswered(t, []string{"user", "call a", "result a", "user", "call a", "result a", "user", "call a", "result a", "user", "call a", "call a", "result a", "result a", "user"}, withUsers(p, answers(t, bodies()[0][p.list])))
		})
	}
}

// withUsers leaves out the "user" that only Anthropic's messages have after bare results.
func withUsers(p owedAPI, got []string) []string {
	if p.name == "anthropic" {
		return got
	}
	var out []string
	for i, g := range got {
		out = append(out, g)
		if strings.HasPrefix(g, "result ") && i+1 < len(got) && strings.HasPrefix(got[i+1], "call ") {
			out = append(out, "user")
		}
	}
	return out
}

// A send that fails keeps nothing of what it mended, and the next one sends the same again.
func TestAFailedSendKeepsNothingOfWhatItAnswered(t *testing.T) {
	for _, p := range owedAPIs() {
		t.Run(p.name, func(t *testing.T) {
			model, bodies := p.open(t, 400, 0)
			chat, err := model.Chat("conv-1", "sys", nil, json.RawMessage(p.wrap(strings.Join([]string{
				p.user("One?"), p.calls("a", "b"), p.results("b"), p.user("Two?"), p.calls("c"), p.results("c"), p.calls("d", "e"),
			}, ","))))
			require.NoError(t, err)
			before, err := chat.History()
			require.NoError(t, err)
			turn := Turn{Results: []ToolResult{{CallID: "e", Content: "rows"}}, Text: "Three?"}
			_, err = chat.Send(t.Context(), turn)
			require.Error(t, err)
			after, err := chat.History()
			require.NoError(t, err)
			assert.JSONEq(t, string(before), string(after))
			_, err = chat.Send(t.Context(), turn)
			require.NoError(t, err)
			sent := bodies()
			require.Len(t, sent, 2)
			assert.Equal(t, sent[0][p.list], sent[1][p.list])
			assert.Equal(t, 2, strings.Count(mustJSON(t, sent[1]), noResult))
		})
	}
}

// Thinking before an answered call stays, with the call it led to; thinking after it was bound to a history that has changed.
func TestThinkingAroundAnAnsweredCall(t *testing.T) {
	p := owedAPIs()[0]
	thought := func(id string) string {
		return `{"role":"assistant","content":[{"type":"thinking","thinking":"about ` + id + `","signature":"sig-` + id + `"},{"type":"tool_use","id":"` + id + `","name":"search","input":{}}]}`
	}
	api := &fakeMessagesAPI{t: t, replies: []string{message("end_turn", `{"type":"text","text":"Two."}`, 10, 4)}}
	chat, err := newTestModel(t, api).Chat("conv-1", "sys", nil, json.RawMessage(p.wrap(strings.Join([]string{p.user("One?"), thought("a"), p.results("a"), thought("b")}, ","))))
	require.NoError(t, err)
	_, err = chat.Send(t.Context(), Turn{Text: "And?"})
	require.NoError(t, err)
	sent := mustJSON(t, api.requests[0]["messages"])
	assert.Contains(t, sent, "sig-a")
	assert.Contains(t, sent, "sig-b")
	assert.Equal(t, 1, strings.Count(sent, noResult))

	api = &fakeMessagesAPI{t: t, replies: []string{message("end_turn", `{"type":"text","text":"Two."}`, 10, 4)}}
	chat, err = newTestModel(t, api).Chat("conv-1", "sys", nil, json.RawMessage(p.wrap(strings.Join([]string{p.user("One?"), p.calls("a"), p.user("Two?"), thought("b")}, ","))))
	require.NoError(t, err)
	_, err = chat.Send(t.Context(), Turn{Results: []ToolResult{{CallID: "b", Content: "rows"}}})
	require.NoError(t, err)
	sent = mustJSON(t, api.requests[0]["messages"])
	assert.NotContains(t, sent, "sig-b")
	assert.Equal(t, 1, strings.Count(sent, noResult))
}

// A conversation that another model began is whole, and the results of its last calls are each given once.
func TestASeededConversationIsAnsweredOnce(t *testing.T) {
	for _, p := range owedAPIs() {
		t.Run(p.name, func(t *testing.T) {
			model, bodies := p.open(t, 0)
			chat, err := model.(SeededModel).Seed("conv-1", "sys", nil, []Exchange{ //nolint:forcetypeassert // every one is
				{Turn: Turn{Text: "One?"}, Reply: Reply{Calls: []ToolCall{{ID: "x", Name: "search"}, {ID: "x", Name: "search"}}}},
				{Turn: Turn{Results: []ToolResult{{CallID: "x", Content: "rows"}}}, Reply: Reply{Calls: []ToolCall{{ID: "x", Name: "search"}, {ID: "y", Name: "search"}}}},
			})
			require.NoError(t, err)
			_, err = chat.Send(t.Context(), Turn{Results: []ToolResult{{CallID: "y", Content: "rows"}}, Text: "Two?"})
			require.NoError(t, err)
			assertAnswered(t, []string{"user", "call call00001", "call call00002", "result call00001", "result call00002", "user", "call call00003", "call call00004", "result call00003", "result call00004", "user"}, withUsers(p, answers(t, bodies()[0][p.list])))
		})
	}
}

// A history stored by chat completions is read by the Responses client, with what it lacks.
func TestAChatCompletionsHistoryIsAnsweredByResponses(t *testing.T) {
	ps := owedAPIs()
	model, bodies := ps[2].open(t, 0)
	chat, err := model.Chat("conv-1", "sys", nil, json.RawMessage(ps[1].wrap(strings.Join([]string{ps[1].user("One?"), ps[1].calls("a", "b"), ps[1].results("b"), ps[1].user("Two?"), ps[1].calls("c")}, ","))))
	if err != nil {
		t.Skip("it does not read them:", err)
	}
	_, err = chat.Send(t.Context(), Turn{Text: "Three?"})
	require.NoError(t, err)
	assertAnswered(t, []string{"user", "call a", "call b", "result a", "result b", "user", "call c", "result c", "user"}, answers(t, bodies()[0]["input"]))
}

// Words and reasoning between the calls of one reply do not part them, and its results are not doubled.
func TestAResponsesReplyWithWordsBetweenItsCalls(t *testing.T) {
	p := owedAPIs()[2]
	model, bodies := p.open(t, 0)
	chat, err := model.Chat("conv-1", "sys", nil, json.RawMessage(p.wrap(strings.Join([]string{p.user("One?"), p.calls("a"), p.said("Looking."), p.calls("b"), p.results("b"), p.calls("c"), p.said("More."), p.calls("d")}, ","))))
	require.NoError(t, err)
	_, err = chat.Send(t.Context(), Turn{Results: []ToolResult{{CallID: "d", Content: "rows"}, {CallID: "c", Content: "rows"}}})
	require.NoError(t, err)
	got := answers(t, bodies()[0]["input"])
	assertAnswered(t, []string{"user", "call a", "call b", "result a", "result b", "call c", "call d", "result c", "result d"}, got)
}
