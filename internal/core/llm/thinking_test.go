package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// boundAPI signs each reply's thinking over all that came before it and refuses thinking sent back after something else, in the Messages API's words, as Claude Sonnet 5.6 does. Its replies are the content blocks after the thinking.
type boundAPI struct {
	t       *testing.T
	replies []string
	// taken are the requests answered, and refused how many were not.
	taken   []map[string]any
	refused int
	// refuse, when set, is the message every request is refused with
	refuse string
}

func isThinking(block any) bool {
	kind := block.(map[string]any)["type"]
	return kind == "thinking" || kind == "redacted_thinking"
}

// bound is the signature of thinking that comes after messages and after the thinking signed last.
func (a *boundAPI) bound(req map[string]any, messages []any, last string) string {
	var before []any
	for _, m := range messages {
		for _, b := range m.(map[string]any)["content"].([]any) {
			if !isThinking(b) {
				before = append(before, b)
			}
		}
	}
	h := fnv.New64a()
	_, _ = io.WriteString(h, asJSON(a.t, []any{req["system"], req["tools"], before, last}))
	return fmt.Sprintf("sig-%x", h.Sum64())
}

func (a *boundAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	assert.NoError(a.t, json.NewDecoder(r.Body).Decode(&req))
	delete(req, "cache_control")
	messages := req["messages"].([]any)
	// The first block sent may follow any other, since the oldest may be left out; what it followed is in its text here
	last, refusal := "", a.refuse
	for i, m := range messages {
		for _, b := range m.(map[string]any)["content"].([]any) {
			if !isThinking(b) || refusal != "" {
				continue
			}
			block := b.(map[string]any)
			signature, after := block["signature"].(string), block["thinking"].(string)
			if (last != "" && after != last) || signature != a.bound(req, messages[:i], after) {
				refusal = fmt.Sprintf("messages.%d.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation. Remove the block, or set `thinking.block_binding.prefix_mismatch_behavior` to \"drop_block\".", i)
			}
			last = signature
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if refusal != "" {
		a.refused++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, asJSON(a.t, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": refusal}}))
		return
	}
	if !assert.Less(a.t, len(a.taken), len(a.replies), "no reply queued") {
		return
	}
	content := a.replies[len(a.taken)]
	a.taken = append(a.taken, req)
	stop := "end_turn"
	if strings.Contains(content, "tool_use") {
		stop = "tool_use"
	}
	signature := a.bound(req, messages, last)
	if req["stream"] == true {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.ReplaceAll(strings.ReplaceAll(streamed, "sig-abc", signature), "The person wants a table.", last))
		return
	}
	_, _ = io.WriteString(w, message(stop, fmt.Sprintf(`{"type":"thinking","thinking":%q,"signature":%q},%s`, last, signature, content), 10, 2))
}

func (a *boundAPI) model() ChatModel {
	srv := httptest.NewServer(a)
	a.t.Cleanup(srv.Close)
	m, err := NewAnthropicModel(AnthropicConfig{APIKey: "sk-ant-configured", Model: "claude-test", BaseURL: srv.URL}, option.WithMaxRetries(0))
	require.NoError(a.t, err)
	return m
}

// shape is the kinds of block in each message of a request, thinking marked with *.
func shape(req map[string]any) string {
	var out []string
	for _, m := range req["messages"].([]any) {
		s := ""
		for _, b := range m.(map[string]any)["content"].([]any) {
			if isThinking(b) {
				s += "*"
				continue
			}
			s += string(b.(map[string]any)["type"].(string)[0:3])
			if b.(map[string]any)["type"] == "tool_result" {
				s += "_result"
			}
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func lookUp(id string) string {
	return `{"type":"tool_use","id":"` + id + `","name":"list_sources","input":{}}`
}

const said = `{"type":"text","text":"Done."}`

func results(id string) Turn {
	return Turn{Results: []ToolResult{{CallID: id, Content: "a long result of " + id}}}
}

func openChat(t *testing.T, a *boundAPI, system string, history json.RawMessage) Chat {
	t.Helper()
	c, err := a.model().Chat("conv", system, testTools(), history)
	require.NoError(t, err)
	return c
}

func send(t *testing.T, c Conversation, turns ...Turn) {
	t.Helper()
	for _, turn := range turns {
		_, err := c.Send(context.Background(), turn)
		require.NoError(t, err)
	}
}

func historyOf(t *testing.T, c Chat) json.RawMessage {
	t.Helper()
	h, err := c.History()
	require.NoError(t, err)
	return h
}

func shorten(c Chat, id string) {
	c.TrimResults(func(r PastResult) (string, bool) { return "short", r.CallID == id })
}

// While nothing sent changes, Claude gets all its thinking back.
func TestThinkingIsSentBackWhileNothingChanged(t *testing.T) {
	a := &boundAPI{t: t, replies: []string{lookUp("1"), said, said}}
	c := openChat(t, a, "prompt", nil)
	send(t, c, Turn{Text: "go"}, results("1"), Turn{Text: "and?"})
	assert.Equal(t, "tex *too too_result *tex tex", shape(a.taken[2]))
	assert.Zero(t, a.refused)
}

// Shortening a result makes the thinking after it invalid, so that is left out; what came before the result still stands.
func TestThinkingAfterAShortenedResultIsLeftOut(t *testing.T) {
	t.Run("in a finished turn", func(t *testing.T) {
		a := &boundAPI{t: t, replies: []string{lookUp("1"), lookUp("2"), said, said, said}}
		c := openChat(t, a, "prompt", nil)
		send(t, c, Turn{Text: "go"}, results("1"), results("2"))
		shorten(c, "1")
		send(t, c, Turn{Text: "and?"}, Turn{Text: "more"})
		assert.Equal(t, "tex *too too_result too too_result tex tex", shape(a.taken[3]))
		assert.Equal(t, "tex *too too_result too too_result tex tex *tex tex", shape(a.taken[4]), "thinking since then is kept")
		assert.Zero(t, a.refused)
	})
	t.Run("while a run of calls is open", func(t *testing.T) {
		a := &boundAPI{t: t, replies: []string{lookUp("1"), lookUp("2"), lookUp("3"), said}}
		c := openChat(t, a, "prompt", nil)
		send(t, c, Turn{Text: "go"}, results("1"), results("2"))
		shorten(c, "2")
		send(t, c, results("3"))
		assert.Equal(t, "tex *too too_result *too too_result too too_result", shape(a.taken[3]))
		assert.Zero(t, a.refused)
	})
	t.Run("not when the result was left as it is", func(t *testing.T) {
		a := &boundAPI{t: t, replies: []string{lookUp("1"), said, said}}
		c := openChat(t, a, "prompt", nil)
		send(t, c, Turn{Text: "go"}, results("1"))
		c.TrimResults(func(r PastResult) (string, bool) { return r.Content, true })
		send(t, c, Turn{Text: "and?"})
		assert.Equal(t, "tex *too too_result *tex tex", shape(a.taken[2]))
	})
}

// A stored conversation goes on under today's prompt and tools, whatever they were when it was stored.
func TestAStoredConversationGoesOnAfterThePromptChanged(t *testing.T) {
	t.Run("its last turn finished", func(t *testing.T) {
		a := &boundAPI{t: t, replies: []string{lookUp("1"), said, said}}
		c := openChat(t, a, "prompt", nil)
		send(t, c, Turn{Text: "go"}, results("1"))
		send(t, openChat(t, a, "a new prompt", historyOf(t, c)), Turn{Text: "and?"})
		assert.Equal(t, "tex too too_result tex tex", shape(a.taken[2]))
		assert.Zero(t, a.refused, "nothing has to be refused first")
	})
	t.Run("shortened before this was known", func(t *testing.T) {
		a := &boundAPI{t: t, replies: []string{lookUp("1"), said, said}}
		c := openChat(t, a, "prompt", nil)
		send(t, c, Turn{Text: "go"}, results("1"))
		old := strings.Replace(string(historyOf(t, c)), "a long result of 1", "short", 1)
		send(t, openChat(t, a, "prompt", json.RawMessage(old)), Turn{Text: "and?"})
		assert.Zero(t, a.refused)
	})
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("waiting on a call, streamed %t", stream), func(t *testing.T) {
			a := &boundAPI{t: t, replies: []string{said, lookUp("1"), lookUp("toolu_9"), said}}
			c := openChat(t, a, "prompt", nil)
			send(t, c, Turn{Text: "hello"}, Turn{Text: "go"})
			c = openChat(t, a, "a new prompt", historyOf(t, c))
			if stream {
				var shown strings.Builder
				_, err := c.SendStream(context.Background(), results("1"), func(s string) { shown.WriteString(s) })
				require.NoError(t, err)
				assert.Equal(t, "Looking it up.", shown.String())
			} else {
				send(t, c, results("1"))
			}
			assert.Equal(t, 1, a.refused, "its thinking has to go back until the server says otherwise")
			assert.Equal(t, "tex tex tex too too_result", shape(a.taken[2]))
			send(t, c, results("toolu_9"))
			assert.Equal(t, 1, a.refused, "what was left out stays out")
		})
	}
	t.Run("waiting on a call, nothing changed", func(t *testing.T) {
		a := &boundAPI{t: t, replies: []string{said, lookUp("1"), lookUp("2"), said}}
		c := openChat(t, a, "prompt", nil)
		send(t, c, Turn{Text: "hello"}, Turn{Text: "go"}, results("1"))
		send(t, openChat(t, a, "prompt", historyOf(t, c)), results("2"))
		assert.Equal(t, "tex tex tex *too too_result *too too_result", shape(a.taken[3]), "the open run keeps its thinking")
		assert.Zero(t, a.refused)
	})
}

func TestARefusalForOtherReasonsIsNotTriedAgain(t *testing.T) {
	a := &boundAPI{t: t, replies: []string{lookUp("1")}}
	c := openChat(t, a, "prompt", nil)
	send(t, c, Turn{Text: "go"})
	for refusal, tries := range map[string]int{
		"max_tokens: too large": 1,
		"messages.1.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation.": 2,
	} {
		a.refuse, a.refused = refusal, 0
		_, err := c.Send(context.Background(), results("1"))
		require.ErrorContains(t, err, refusal)
		assert.Equal(t, tries, a.refused)
	}
	assert.Contains(t, string(historyOf(t, c)), "sig-", "a turn that failed changes nothing")
}

// Redacted thinking is thinking, and a reply that held nothing else still leaves a turn to answer.
func TestRedactedThinkingIsLeftOutToo(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{message("end_turn", said, 1, 1)}}
	c, err := newTestModel(t, api).Chat("c", "s", nil, json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"go"}]},{"role":"assistant","content":[{"type":"redacted_thinking","data":"xyz"}]}]`))
	require.NoError(t, err)
	send(t, c, Turn{Text: "and?"})
	assert.JSONEq(t, `[{"type":"text","text":"(No reply)"}]`, asJSON(t, api.requests[0]["messages"].([]any)[1].(map[string]any)["content"]))
}

// The API looks back only 20 blocks for something it cached, fewer than a long run of calls makes, so the prompt and the tools have an entry of their own. It follows the scope, which keeps it this conversation's.
func TestThePromptIsCachedApartFromTheMessages(t *testing.T) {
	api := &fakeMessagesAPI{t: t, replies: []string{message("end_turn", said, 1, 1)}}
	send(t, newTestModel(t, api).Start("the system prompt", testTools()), Turn{Text: "go"})
	system := api.requests[0]["system"].([]any)
	require.Len(t, system, 2)
	assert.NotContains(t, system[0], "cache_control")
	assert.Contains(t, system[1], "cache_control")
	assert.Contains(t, api.requests[0], "cache_control")
}
