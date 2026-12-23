package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The ids are as different servers write them: Mistral's own, one with characters Anthropic refuses, and one repeated from an earlier reply.
func otherModelsPast() []Exchange {
	return []Exchange{
		{
			Turn: Turn{Text: "How many orders are late?"},
			Reply: Reply{Text: "<think>Look at both tables.</think>Let me look.", Stop: StopToolUse, Model: "other", Calls: []ToolCall{
				{ID: "functions.run_query:0", Name: "run_query", Input: json.RawMessage(`{"source":"shop","statement":"SELECT 1"}`)},
				{ID: "aB3dE5fG7", Name: "list_sources", Input: json.RawMessage(`{}`)},
			}},
		},
		{
			// In the other order, one failed
			Turn: Turn{Results: []ToolResult{{CallID: "aB3dE5fG7", Content: "shop, lake"}, {CallID: "functions.run_query:0", Content: "no such table", IsError: true}}, Text: "Three steps left."},
			Reply: Reply{Stop: StopToolUse, Calls: []ToolCall{
				{ID: "functions.run_query:0", Name: "run_query", Input: json.RawMessage(`{"source":"shop","statement":"SELECT 2"}`)},
			}},
		},
	}
}

var lastResult = Turn{Results: []ToolResult{{CallID: "functions.run_query:0", Content: "12"}}}

const (
	anthropicSeeded = `[
		{"role":"user","content":[{"type":"text","text":"How many orders are late?"}]},
		{"role":"assistant","content":[{"type":"text","text":"Let me look."},
			{"type":"tool_use","id":"call00001","name":"run_query","input":{"source":"shop","statement":"SELECT 1"}},
			{"type":"tool_use","id":"call00002","name":"list_sources","input":{}}]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"call00001","is_error":true,"content":[{"type":"text","text":"no such table"}]},
			{"type":"tool_result","tool_use_id":"call00002","is_error":false,"content":[{"type":"text","text":"shop, lake"}]},
			{"type":"text","text":"Three steps left."}]},
		{"role":"assistant","content":[{"type":"tool_use","id":"call00003","name":"run_query","input":{"source":"shop","statement":"SELECT 2"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call00003","is_error":false,"content":[{"type":"text","text":"12"}]}]}]`

	openAISeeded = `[
		{"role":"user","content":"How many orders are late?"},
		{"role":"assistant","content":"Let me look.","tool_calls":[
			{"id":"call00001","type":"function","function":{"name":"run_query","arguments":"{\"source\":\"shop\",\"statement\":\"SELECT 1\"}"}},
			{"id":"call00002","type":"function","function":{"name":"list_sources","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"call00001","content":"no such table"},
		{"role":"tool","tool_call_id":"call00002","content":"shop, lake"},
		{"role":"user","content":"Three steps left."},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call00003","type":"function","function":{"name":"run_query","arguments":"{\"source\":\"shop\",\"statement\":\"SELECT 2\"}"}}]},
		{"role":"tool","tool_call_id":"call00003","content":"12"}]`
)

// protocol is one client in front of a fake server, for what both must do alike.
type protocol struct {
	model SeededModel
	// sent is the messages of the nth request, without the system prompt.
	sent func(n int) []any
	// body is the whole nth request.
	body func(n int) map[string]any
	// requests is how many requests there were.
	requests func() int
}

// answer is a reply of the server: a status, and the text of an answer or the message of an error.
type answer struct {
	status int
	text   string
}

func bothProtocols(t *testing.T, answers ...answer) map[string]protocol {
	t.Helper()
	api := &fakeMessagesAPI{t: t}
	var replies []func(http.ResponseWriter)
	for _, a := range answers {
		text, _ := json.Marshal(a.text)
		api.status = append(api.status, a.status)
		if a.status != http.StatusOK {
			api.replies = append(api.replies, `{"type":"error","error":{"type":"invalid_request_error","message":`+string(text)+`}}`)
			replies = append(replies, statusReply(a.status, nil, `{"error":{"message":`+string(text)+`}}`))
			continue
		}
		api.replies = append(api.replies, message("end_turn", `{"type":"text","text":`+string(text)+`}`, 10, 4))
		replies = append(replies, jsonReply(`{"choices":[{"message":{"content":`+string(text)+`},"finish_reason":"stop"}]}`))
	}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	claude, err := NewAnthropicModel(AnthropicConfig{APIKey: "sk-ant-configured", Model: "claude-test", BaseURL: srv.URL}, option.WithMaxRetries(0))
	require.NoError(t, err)
	openai, f := newFakeOpenAI(t, OpenAIConfig{}, replies...)
	return map[string]protocol{
		"anthropic": {
			model:    claude.(SeededModel),
			sent:     func(n int) []any { return api.requests[n]["messages"].([]any) },
			body:     func(n int) map[string]any { return api.requests[n] },
			requests: func() int { return len(api.requests) },
		},
		"openai": {
			model:    openai.(SeededModel),
			sent:     func(n int) []any { return f.bodies[n]["messages"].([]any)[1:] },
			body:     func(n int) map[string]any { return f.bodies[n] },
			requests: func() int { return len(f.bodies) },
		},
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}

// The whole request, for each protocol: ids rewritten and matched, parallel calls answered in their order straight after the reply that made them, text after the results, and no reasoning.
func TestSeedSendsWhatAnotherModelDid(t *testing.T) {
	want := map[string]string{"anthropic": anthropicSeeded, "openai": openAISeeded}
	for name, p := range bothProtocols(t, answer{200, "Twelve."}, answer{200, "Yes."}) {
		t.Run(name, func(t *testing.T) {
			chat, err := p.model.Seed("conv", "the system prompt", testTools(), otherModelsPast())
			require.NoError(t, err)
			reply, err := chat.Send(context.Background(), lastResult)
			require.NoError(t, err)
			assert.Equal(t, "Twelve.", reply.Text)
			assert.JSONEq(t, want[name], asJSON(t, p.sent(0)))

			// From here it is a conversation like any other, also once stored
			history, err := chat.History()
			require.NoError(t, err)
			again, err := p.model.Chat("conv", "the system prompt", testTools(), history)
			require.NoError(t, err)
			_, err = again.Send(context.Background(), Turn{Text: "Sure?"})
			require.NoError(t, err)
			require.Len(t, p.sent(1), len(p.sent(0))+2)
			assert.JSONEq(t, asJSON(t, p.sent(0)), asJSON(t, p.sent(1)[:len(p.sent(0))]))
		})
	}
}

// Every id is one that every server takes: Mistral's models want nine letters and digits exactly.
func TestSeedIDs(t *testing.T) {
	for _, n := range []int{1, 42, 99999} {
		assert.Regexp(t, regexp.MustCompile(`^[a-zA-Z0-9]{9}$`), seedID(n))
	}
}

func TestSeedAnswersEveryCall(t *testing.T) {
	calls := []ToolCall{{ID: "same", Name: "list_sources"}, {ID: "same", Name: "run_query"}, {ID: "x", Name: "list_sources"}}
	past := []Exchange{
		{Turn: Turn{Text: "go"}, Reply: Reply{Calls: calls}},
		{Turn: Turn{Results: []ToolResult{{CallID: "same", Content: "first"}, {CallID: "same", Content: "second"}}}, Reply: Reply{Calls: calls}},
	}
	for name, p := range bothProtocols(t, answer{200, "Done."}) {
		t.Run(name, func(t *testing.T) {
			chat, err := p.model.Seed("conv", "s", testTools(), past)
			require.NoError(t, err)
			// The calls of the last reply were never run
			_, err = chat.Send(context.Background(), Turn{Text: "carry on"})
			require.NoError(t, err)

			type result struct {
				id, content string
			}
			var got []result
			chat.TrimResults(func(r PastResult) (string, bool) {
				got = append(got, result{r.CallID, r.Content})
				assert.NotEmpty(t, r.Tool, "the result's call is in the history")
				return "", false
			})
			assert.ElementsMatch(t, []result{
				{"call00001", "first"}, {"call00002", "second"}, {"call00003", noResult},
				{"call00004", noResult}, {"call00005", noResult}, {"call00006", noResult},
			}, got)
		})
	}
}

func TestSeedRefusesWhatIsNoConversation(t *testing.T) {
	stray := Turn{Results: []ToolResult{{CallID: "nobody", Content: "x"}}}
	for name, p := range bothProtocols(t) {
		t.Run(name, func(t *testing.T) {
			_, err := p.model.Seed("conv", "s", nil, []Exchange{{Turn: stray, Reply: Reply{Text: "ok"}}})
			require.ErrorContains(t, err, `exchange 1: a result names the call "nobody"`)
			_, err = p.model.Seed("conv", "s", nil, []Exchange{{Turn: Turn{Text: " "}, Reply: Reply{Text: "ok"}}})
			require.ErrorContains(t, err, "exchange 1: empty turn")
			_, err = p.model.Seed(" ", "s", nil, nil)
			require.ErrorContains(t, err, "a scope")

			chat, err := p.model.Seed("conv", "s", testTools(), otherModelsPast())
			require.NoError(t, err)
			_, err = chat.Send(context.Background(), stray)
			require.ErrorContains(t, err, "nobody")
			assert.Zero(t, p.requests(), "nothing is sent")
		})
	}
}

// What another model may have written that a server refuses: nothing at all, reasoning alone, input that is no object, a tool name with other characters in it, a result with nothing in it.
func TestSeedMakesOddRepliesSendable(t *testing.T) {
	past := []Exchange{
		{Turn: Turn{Text: "one"}, Reply: Reply{}},
		{Turn: Turn{Text: "two"}, Reply: Reply{Text: "<reasoning>I should stop.</reasoning>\n"}},
		{Turn: Turn{Text: "three"}, Reply: Reply{Calls: []ToolCall{
			{ID: "1", Name: "run query.now", Input: json.RawMessage(`"{\"source\": oops"`)},
			{ID: "2", Name: "", Input: json.RawMessage(`null`)},
			{ID: "3", Name: strings.Repeat("a", 70), Input: json.RawMessage(`{"source": oops`)},
			{ID: "4", Name: "list_sources<|channel|>commentary", Input: json.RawMessage(`[1]`)},
		}}},
	}
	want := map[string]string{
		"anthropic": `[
			{"role":"user","content":[{"type":"text","text":"one"}]},{"role":"assistant","content":[{"type":"text","text":"(No reply)"}]},
			{"role":"user","content":[{"type":"text","text":"two"}]},{"role":"assistant","content":[{"type":"text","text":"(No reply)"}]},
			{"role":"user","content":[{"type":"text","text":"three"}]},
			{"role":"assistant","content":[
				{"type":"tool_use","id":"call00001","name":"run_query_now","input":{"input":"{\"source\": oops"}},
				{"type":"tool_use","id":"call00002","name":"unnamed","input":{}},
				{"type":"tool_use","id":"call00003","name":"` + strings.Repeat("a", 64) + `","input":{"input":"{\"source\": oops"}},
				{"type":"tool_use","id":"call00004","name":"list_sources","input":{"input":[1]}}]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"call00001","is_error":false},
				{"type":"tool_result","tool_use_id":"call00002","is_error":false,"content":[{"type":"text","text":"b"}]},
				{"type":"tool_result","tool_use_id":"call00003","is_error":false,"content":[{"type":"text","text":"c"}]},
				{"type":"tool_result","tool_use_id":"call00004","is_error":false,"content":[{"type":"text","text":"d"}]}]}]`,
		"openai": `[
			{"role":"user","content":"one"},{"role":"assistant","content":"(No reply)"},
			{"role":"user","content":"two"},{"role":"assistant","content":"(No reply)"},
			{"role":"user","content":"three"},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"call00001","type":"function","function":{"name":"run_query_now","arguments":"{\"input\":\"{\\\"source\\\": oops\"}"}},
				{"id":"call00002","type":"function","function":{"name":"unnamed","arguments":"{}"}},
				{"id":"call00003","type":"function","function":{"name":"` + strings.Repeat("a", 64) + `","arguments":"{\"input\":\"{\\\"source\\\": oops\"}"}},
				{"id":"call00004","type":"function","function":{"name":"list_sources","arguments":"{\"input\":[1]}"}}]},
			{"role":"tool","tool_call_id":"call00001","content":""},{"role":"tool","tool_call_id":"call00002","content":"b"},
			{"role":"tool","tool_call_id":"call00003","content":"c"},{"role":"tool","tool_call_id":"call00004","content":"d"}]`,
	}
	for name, p := range bothProtocols(t, answer{200, "Done."}) {
		t.Run(name, func(t *testing.T) {
			chat, err := p.model.Seed("conv", "s", testTools(), past)
			require.NoError(t, err)
			_, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "1"}, {CallID: "2", Content: "b"}, {CallID: "3", Content: "c"}, {CallID: "4", Content: "d"}}})
			require.NoError(t, err)
			assert.JSONEq(t, want[name], asJSON(t, p.sent(0)))
		})
	}
}

// A server that will not take the history says so once, in a way a caller can tell from every other failure, and the conversation is left as it was.
func TestARefusedSeedIsReportedPlainly(t *testing.T) {
	const why = "messages.1: tool_use ids were found without tool_result blocks immediately after"
	for name, p := range bothProtocols(t, answer{400, why}, answer{400, "prompt is too long: 210000 tokens > 200000 maximum"}, answer{401, "bad key"}, answer{200, "Twelve."}, answer{400, why}) {
		t.Run(name, func(t *testing.T) {
			chat, err := p.model.Seed("conv", "s", testTools(), otherModelsPast())
			require.NoError(t, err)

			_, err = chat.Send(context.Background(), lastResult)
			require.ErrorIs(t, err, ErrSeedRefused)
			require.ErrorContains(t, err, why)
			var status *StatusError
			require.ErrorAs(t, err, &status)
			assert.Equal(t, 1, p.requests(), "it is not sent again")

			_, err = chat.Send(context.Background(), lastResult)
			require.ErrorIs(t, err, ErrContextOverflow)
			require.NotErrorIs(t, err, ErrSeedRefused)

			_, err = chat.Send(context.Background(), lastResult)
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrSeedRefused)

			_, err = chat.Send(context.Background(), lastResult)
			require.NoError(t, err)
			assert.JSONEq(t, asJSON(t, p.sent(0)), asJSON(t, p.sent(3)))

			// The server has taken the history, so a later refusal is about something else
			_, err = chat.Send(context.Background(), Turn{Text: "and?"})
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrSeedRefused)
		})
	}
}

func TestARefusedSeedIsReportedWhenStreaming(t *testing.T) {
	for name, p := range bothProtocols(t, answer{422, "bad history"}) {
		t.Run(name, func(t *testing.T) {
			chat, err := p.model.Seed("conv", "s", testTools(), otherModelsPast())
			require.NoError(t, err)
			_, err = chat.SendStream(context.Background(), lastResult, nil)
			assert.True(t, errors.Is(err, ErrSeedRefused), "%v", err)
		})
	}
}

func TestSeedWithNoPastIsANewConversation(t *testing.T) {
	for name, p := range bothProtocols(t, answer{400, "bad"}) {
		t.Run(name, func(t *testing.T) {
			chat, err := p.model.Seed("conv", "s", nil, nil)
			require.NoError(t, err)
			_, err = chat.Send(context.Background(), Turn{Text: "hello"})
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrSeedRefused)
			assert.Len(t, p.sent(0), 1)
		})
	}
}
