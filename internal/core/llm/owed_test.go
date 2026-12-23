package llm

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answers is each call and result in what was sent, in order, as "call x" and "result x".
func answers(t *testing.T, sent any) (out []string) {
	t.Helper()
	switch v := sent.(type) {
	case []any:
		for _, x := range v {
			out = append(out, answers(t, x)...)
		}
	case map[string]any:
		switch {
		case v["type"] == "tool_use":
			return []string{"call " + v["id"].(string)}
		case v["type"] == "tool_result":
			return []string{"result " + v["tool_use_id"].(string)}
		case v["type"] == "function_call":
			return []string{"call " + v["call_id"].(string)}
		case v["type"] == "function_call_output":
			return []string{"result " + v["call_id"].(string)}
		case v["role"] == "tool":
			return []string{"result " + v["tool_call_id"].(string)}
		}
		if v["role"] == "user" {
			if parts, ok := v["content"].([]any); ok {
				out = answers(t, parts)
			}
			return append(out, "user")
		}
		for _, k := range []string{"content", "tool_calls"} {
			for _, x := range asList(v[k]) {
				if call, ok := x.(map[string]any); ok && call["function"] != nil {
					out = append(out, "call "+call["id"].(string))
					continue
				}
				out = append(out, answers(t, x)...)
			}
		}
	}
	return out
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// A history kept with calls that nothing answers is sent with a result for each, at its end and in its middle, and keeps them.
func TestAKeptCallWithoutAResultIsAnswered(t *testing.T) {
	want := []string{"user", "call a", "result a", "user", "call b", "call c", "result b", "result c", "user", "call d", "result d", "user"}
	check := func(t *testing.T, model ChatModel, history string, sent func() any) {
		t.Helper()
		chat, err := model.Chat("conv-1", "the system prompt", nil, json.RawMessage(history))
		require.NoError(t, err)
		_, err = chat.Send(t.Context(), Turn{Text: "And now?"})
		require.NoError(t, err)
		assertAnswered(t, want, answers(t, sent()))
		kept, err := chat.History()
		require.NoError(t, err)
		assert.Contains(t, string(kept), noResult)
	}
	t.Run("anthropic", func(t *testing.T) {
		api := &fakeMessagesAPI{t: t, replies: []string{message("end_turn", `{"type":"text","text":"Two."}`, 10, 4)}}
		check(t, newTestModel(t, api), `[
			{"role":"user","content":[{"type":"text","text":"One?"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"search","input":{}}]},
			{"role":"user","content":[{"type":"text","text":"Two?"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"b","name":"search","input":{}},{"type":"tool_use","id":"c","name":"search","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":[{"type":"text","text":"rows"}]},{"type":"text","text":"Three?"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"d","name":"search","input":{}}]}]`,
			func() any { return api.requests[0]["messages"] })
	})
	t.Run("openai", func(t *testing.T) {
		model, api := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(`{"model":"m","choices":[{"message":{"content":"Two."},"finish_reason":"stop"}]}`))
		call := func(id string) string {
			return `{"id":"` + id + `","type":"function","function":{"name":"search","arguments":"{}"}}`
		}
		check(t, model, `{"protocol":"`+openAIHistoryProtocol+`","messages":[
			{"role":"user","content":"One?"},{"role":"assistant","tool_calls":[`+call("a")+`]},
			{"role":"user","content":"Two?"},{"role":"assistant","tool_calls":[`+call("b")+`,`+call("c")+`]},{"role":"tool","tool_call_id":"b","content":"rows"},
			{"role":"user","content":"Three?"},{"role":"assistant","tool_calls":[`+call("d")+`]}]}`,
			func() any { return api.bodies[0]["messages"] })
	})
	t.Run("responses", func(t *testing.T) {
		model, api := fakeResponses(t, OpenAIConfig{}, jsonReply(response("completed", "", finalWord)))
		call := func(id string) string {
			return `{"type":"function_call","call_id":"` + id + `","name":"search","arguments":"{}"}`
		}
		user := func(text string) string { return `{"type":"message","role":"user","content":"` + text + `"}` }
		check(t, model, `{"protocol":"`+responsesHistoryProtocol+`","items":[`+user("One?")+`,`+call("a")+`,`+user("Two?")+`,`+call("b")+`,`+call("c")+`,{"type":"function_call_output","call_id":"b","output":"rows"},`+user("Three?")+`,`+call("d")+`]}`,
			func() any { return api.bodies[0]["input"] })
	})
}

// assertAnswered holds what was sent to the calls and results wanted, where the results of one reply may stand in any order.
func assertAnswered(t *testing.T, want, got []string) {
	t.Helper()
	sorted := func(in []string) []string {
		out := slices.Clone(in)
		for i := 0; i < len(out); {
			j := i
			for j < len(out) && strings.HasPrefix(out[j], "result ") {
				j++
			}
			slices.Sort(out[i:j])
			i = max(j, i+1)
		}
		return out
	}
	assert.Equal(t, sorted(want), sorted(got))
}
