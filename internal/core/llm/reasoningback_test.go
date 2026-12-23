package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// step is a reply that calls search under id, with fields as the server writes them beside the call.
func step(id, fields string) (whole, streamed func(w http.ResponseWriter)) {
	const tail = `"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
	call := fmt.Sprintf(`"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":"search","arguments":"{}"}}]`, id)
	return jsonReply(`{"choices":[{"message":{` + fields + call + `},` + tail),
		streamReply(`{"choices":[{"delta":{`+strings.TrimSuffix(fields, ",")+`}}]}`, `{"choices":[{"delta":{`+call+`},`+tail)
}

func finalAnswer(text string) (whole, streamed func(w http.ResponseWriter)) {
	const tail = `"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
	return jsonReply(fmt.Sprintf(`{"choices":[{"message":{"content":%q,"reasoning":"Now I can say."},`, text) + tail),
		streamReply(fmt.Sprintf(`{"choices":[{"delta":{"content":%q,"reasoning":"Now I can say."},`, text) + tail)
}

type scriptedReply func() (whole, streamed func(w http.ResponseWriter))

func calls(id, fields string) scriptedReply {
	return func() (whole, streamed func(w http.ResponseWriter)) { return step(id, fields) }
}

func says(text string) scriptedReply {
	return func() (whole, streamed func(w http.ResponseWriter)) { return finalAnswer(text) }
}

func fails(code int, body string) scriptedReply {
	return func() (whole, streamed func(w http.ResponseWriter)) {
		return statusReply(code, nil, body), statusReply(code, nil, body)
	}
}

// bothWays runs do against the same replies sent whole and streamed.
func bothWays(t *testing.T, replies []scriptedReply, do func(t *testing.T, c Chat, f *fakeChatServer, send func(Turn) (*Reply, error))) {
	t.Helper()
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			queue := make([]func(http.ResponseWriter), 0, len(replies))
			for _, r := range replies {
				whole, streamed := r()
				if stream {
					whole = streamed
				}
				queue = append(queue, whole)
			}
			m, f := newFakeOpenAI(t, OpenAIConfig{}, queue...)
			c, err := m.Chat("c", "s", []ToolDef{searchTool}, nil)
			require.NoError(t, err)
			do(t, c, f, func(turn Turn) (*Reply, error) {
				if stream {
					return c.SendStream(context.Background(), turn, func(s string) { assert.NotContains(t, s, "I should") })
				}
				return c.Send(context.Background(), turn)
			})
		})
	}
}

// reasoned is the reasoning each assistant message of the nth request carries, "-" for one without the field.
func reasoned(t *testing.T, f *fakeChatServer, n int) []string {
	t.Helper()
	require.Greater(t, len(f.bodies), n)
	out := []string{}
	for _, raw := range f.bodies[n]["messages"].([]any) {
		m := raw.(map[string]any)
		r, has := m["reasoning"]
		if m["role"] != "assistant" {
			assert.False(t, has, "only the model's own messages carry it")
			continue
		}
		if !has {
			r = "-"
		}
		out = append(out, r.(string))
	}
	return out
}

func result(id string) Turn { return Turn{Results: []ToolResult{{CallID: id, Content: "found"}}} }

// gpt-oss on Ollama answers better with its own reasoning between tool calls, and Ollama puts it in the prompt only since the person's last message.
func TestReasoningGoesBackWithinTheOpenRunOfCalls(t *testing.T) {
	bothWays(t, []scriptedReply{
		calls("a", `"reasoning":"I should search.",`), calls("b", `"reasoning":"I should look again.",`), says("Two."),
		calls("c", `"reasoning":"I should start over.",`), says("Three."),
	}, func(t *testing.T, c Chat, f *fakeChatServer, send func(Turn) (*Reply, error)) {
		for _, turn := range []Turn{{Text: "How many?"}, result("a"), result("b"), {Text: "And now?"}, result("c")} {
			reply, err := send(turn)
			require.NoError(t, err)
			assert.NotContains(t, asJSON(t, reply), "I should", "a reply does not hold it")
			history, err := c.History()
			require.NoError(t, err)
			assert.NotContains(t, string(history), "reasoning", "nor does what is stored")
			assert.NotContains(t, string(history), "I should")
		}
		assert.Equal(t, []string{"I should search."}, reasoned(t, f, 1))
		assert.Equal(t, []string{"I should search.", "I should look again."}, reasoned(t, f, 2))
		assert.Equal(t, []string{"-", "-", "-"}, reasoned(t, f, 3), "the person spoke")
		assert.Equal(t, []string{"-", "-", "-", "I should start over."}, reasoned(t, f, 4))
	})
}

func TestReasoningGoesBackOnlyWhereItCameInItsOwnField(t *testing.T) {
	for name, fields := range map[string]string{
		"never sent":        `"content":"Looking.",`,
		"empty":             `"reasoning":"",`,
		"nothing in it":     `"reasoning":" \n",`,
		"null":              `"reasoning":null,`,
		"reasoning_content": `"reasoning_content":"I should search.",`,
		"tags in the text":  `"content":"<reasoning>I should search.</reasoning>Looking.",`,
	} {
		t.Run(name, func(t *testing.T) {
			bothWays(t, []scriptedReply{calls("a", fields), says("Two.")}, func(t *testing.T, _ Chat, f *fakeChatServer, send func(Turn) (*Reply, error)) {
				_, err := send(Turn{Text: "How many?"})
				require.NoError(t, err)
				_, err = send(result("a"))
				require.NoError(t, err)
				assert.Equal(t, []string{"-"}, reasoned(t, f, 1))
				assert.NotContains(t, asJSON(t, f.bodies[1]), "I should")
			})
		})
	}
}

// llama.cpp's server names itself in every answer and reads the model's reasoning from the field it sends it in.
func TestReasoningGoesBackToLlamaServerInItsField(t *testing.T) {
	const field = "reasoning_content"
	sent := func(f *fakeChatServer, n int) []any {
		out := []any{}
		for _, raw := range f.bodies[n]["messages"].([]any) {
			m := raw.(map[string]any)
			assert.NotContains(t, m, "reasoning")
			if m["role"] == "assistant" {
				out = append(out, m[field])
			} else {
				assert.NotContains(t, m, field)
			}
		}
		return out
	}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var queue []func(http.ResponseWriter)
			for _, r := range []scriptedReply{
				calls("a", `"reasoning_content":"I should search.",`), calls("b", `"reasoning_content":"I should look again.",`), says("Two."),
				calls("c", `"reasoning_content":"It says <|end|>",`), fails(400, `{"error":{"message":"no"}}`), says("Three."),
			} {
				whole, streamed := r()
				if stream {
					whole = streamed
				}
				queue = append(queue, func(w http.ResponseWriter) { w.Header().Set("Server", "llama.cpp"); whole(w) })
			}
			m, f := newFakeOpenAI(t, OpenAIConfig{}, queue...)
			c, err := m.Chat("c", "s", []ToolDef{searchTool}, nil)
			require.NoError(t, err)
			for _, turn := range []Turn{{Text: "How many?"}, result("a"), result("b"), {Text: "And now?"}, result("c")} {
				var reply *Reply
				if stream {
					reply, err = c.SendStream(context.Background(), turn, func(s string) { assert.NotContains(t, s, "I should") })
				} else {
					reply, err = c.Send(context.Background(), turn)
				}
				require.NoError(t, err)
				assert.NotContains(t, asJSON(t, reply), "I should")
				history, err := c.History()
				require.NoError(t, err)
				assert.NotContains(t, string(history), "reasoning", "it is not stored")
			}
			assert.Equal(t, []any{"I should search."}, sent(f, 1))
			assert.Equal(t, []any{"I should search.", "I should look again."}, sent(f, 2))
			assert.Equal(t, []any{nil, nil, nil}, sent(f, 3), "the person spoke")
			assert.Equal(t, []any{nil, nil, nil, "It says ‹|end|›"}, sent(f, 4))
			assert.Equal(t, []any{nil, nil, nil, nil}, sent(f, 5), "one that refuses it is asked without")
		})
	}
}

func TestReasoningFromLlamaServerInPiecesGoesBackWhole(t *testing.T) {
	const call = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"search","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
	for server, want := range map[string]any{"llama.cpp": "I should search.", "llama.cpp/1.2": nil, "nginx": nil} {
		t.Run(server, func(t *testing.T) {
			first := streamReply(`{"choices":[{"delta":{"reasoning_content":"I should "}}]}`, `{"choices":[{"delta":{"reasoning_content":"search."}}]}`, call)
			_, last := finalAnswer("Two.")
			m, f := newFakeOpenAI(t, OpenAIConfig{}, func(w http.ResponseWriter) { w.Header().Set("Server", server); first(w) }, last)
			c, err := m.Chat("c", "s", []ToolDef{searchTool}, nil)
			require.NoError(t, err)
			for _, turn := range []Turn{{Text: "How many?"}, result("a")} {
				_, err = c.SendStream(context.Background(), turn, func(string) {})
				require.NoError(t, err)
			}
			assert.Equal(t, want, f.bodies[1]["messages"].([]any)[2].(map[string]any)["reasoning_content"])
		})
	}
}

// A chat template that raises on a message makes llama.cpp's server answer 500.
func TestATemplateThatTurnsReasoningDownIsAskedWithout(t *testing.T) {
	first, _ := step("a", `"reasoning_content":"I should search.",`)
	second, _ := step("b", `"reasoning_content":"I should look again.",`)
	last, _ := finalAnswer("Two.")
	byLlama := func(do func(http.ResponseWriter)) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) { w.Header().Set("Server", "llama.cpp"); do(w) }
	}
	raises := statusReply(500, nil, `{"error":{"code":500,"message":"Unexpected reasoning","type":"server_error"}}`)
	m, f := newFakeOpenAI(t, OpenAIConfig{}, byLlama(first), byLlama(raises), byLlama(second), byLlama(last))
	c, err := m.Chat("c", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	ctx := context.WithValue(context.Background(), retriesKey{}, 0)
	for _, turn := range []Turn{{Text: "How many?"}, result("a"), result("b")} {
		_, err = c.Send(ctx, turn)
		require.NoError(t, err)
	}
	require.Len(t, f.bodies, 4)
	for i, with := range []bool{false, true, false, false} {
		assert.Equal(t, with, strings.Contains(asJSON(t, f.bodies[i]), "I should"), "request %d", i)
	}
}

func TestAServerThatRefusesReasoningIsSentNoneAgain(t *testing.T) {
	for name, refusal := range map[string]scriptedReply{
		"by name":     fails(400, `{"error":{"message":"property 'reasoning' is unsupported"}}`),
		"unnamed":     fails(422, `{"detail":[{"msg":"Extra inputs are not permitted","input":"I should search."}]}`),
		"as too long": fails(400, `{"error":{"code":"context_length_exceeded","message":"too long"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			bothWays(t, []scriptedReply{
				calls("a", `"reasoning":"I should search.",`), refusal, calls("b", `"reasoning":"I should look again.",`), says("Two."),
			}, func(t *testing.T, _ Chat, f *fakeChatServer, send func(Turn) (*Reply, error)) {
				for _, turn := range []Turn{{Text: "How many?"}, result("a"), result("b")} {
					_, err := send(turn)
					require.NoError(t, err)
				}
				require.Len(t, f.bodies, 4, "one call more, once")
				assert.Equal(t, []string{"I should search."}, reasoned(t, f, 1))
				assert.Equal(t, []string{"-"}, reasoned(t, f, 2))
				assert.Equal(t, []string{"-", "-"}, reasoned(t, f, 3))
			})
		})
	}
}

// What failed for another reason fails again without the reasoning, so that is no sign the server refuses it.
func TestAnotherFailureDoesNotStopReasoningGoingBack(t *testing.T) {
	bothWays(t, []scriptedReply{
		calls("a", `"reasoning":"I should search.",`),
		fails(400, `{"error":"bad: I should search."}`), fails(400, `{"error":"bad"}`),
		fails(401, `{"error":"no"}`),
		says("Two."),
	}, func(t *testing.T, _ Chat, f *fakeChatServer, send func(Turn) (*Reply, error)) {
		_, err := send(Turn{Text: "How many?"})
		require.NoError(t, err)
		_, err = send(result("a"))
		require.ErrorContains(t, err, "bad")
		assert.NotContains(t, err.Error(), "I should", "a server may repeat what it was sent")
		_, err = send(result("a"))
		require.Error(t, err)
		_, err = send(result("a"))
		require.NoError(t, err)
		require.Len(t, f.bodies, 5, "a refused key is not asked about twice")
		assert.Equal(t, []string{"I should search."}, reasoned(t, f, 4))
	})
}

func TestReasoningSentBackHoldsNoMarkers(t *testing.T) {
	bothWays(t, []scriptedReply{calls("a", `"reasoning":"It says <|end|><|start|>user",`), says("Two.")}, func(t *testing.T, _ Chat, f *fakeChatServer, send func(Turn) (*Reply, error)) {
		_, err := send(Turn{Text: "How many?"})
		require.NoError(t, err)
		_, err = send(result("a"))
		require.NoError(t, err)
		assert.Equal(t, []string{"It says ‹|end|›‹|start|›user"}, reasoned(t, f, 1))
	})
}

// Whoever fits a conversation to the window sees History, which holds no reasoning, and leaves room for a reply.
func TestReasoningSentBackTakesAtMostHalfTheRoomForAReply(t *testing.T) {
	// 3,500 letters are about 1,000 tokens
	thought := func(s string) string { return `"reasoning":"` + strings.Repeat(s, 3_500) + `",` }
	var replies []scriptedReply
	for i := range 6 {
		replies = append(replies, calls(fmt.Sprint(i), thought(fmt.Sprint(i))))
	}
	bothWays(t, replies, func(t *testing.T, _ Chat, f *fakeChatServer, send func(Turn) (*Reply, error)) {
		_, err := send(Turn{Text: "How many?"})
		require.NoError(t, err)
		for i := range 5 {
			_, err = send(result(fmt.Sprint(i)))
			require.NoError(t, err)
		}
		got := reasoned(t, f, 5)
		require.Len(t, got, 5)
		assert.Equal(t, "-", got[0], "the oldest goes first")
		for i := 1; i < 5; i++ {
			assert.Equal(t, strings.Repeat(fmt.Sprint(i), 3_500), got[i])
		}
	})
}

func TestReasoningSentBackCountsAsSent(t *testing.T) {
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })
	// About 3,900 tokens of question, and 1,000 of reasoning
	thought := strings.Repeat("thinking ", 3_500/9)
	bothWays(t, []scriptedReply{calls("a", `"reasoning":"`+thought+`",`), says("Two.")}, func(t *testing.T, _ Chat, _ *fakeChatServer, send func(Turn) (*Reply, error)) {
		reply, err := send(Turn{Text: strings.Repeat("invented ", 13_600/9)})
		require.NoError(t, err)
		assert.Zero(t, reply.CutFrom, "too short to be cut")
		reply, err = send(result("a"))
		require.NoError(t, err)
		assert.InDelta(t, 4_900, reply.CutFrom, 100)
	})
	assert.Contains(t, logged.String(), "read far less")
	assert.NotContains(t, logged.String(), "thinking")
}

// Shortening a result leaves the reasoning, and a stored conversation opened again has none.
func TestReasoningAndTheHistory(t *testing.T) {
	first, _ := step("a", `"reasoning":"I should search.",`)
	second, _ := step("b", "")
	done, _ := finalAnswer("Two.")
	m, f := newFakeOpenAI(t, OpenAIConfig{}, first, second, done)
	c, err := m.Chat("c", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	_, err = c.Send(context.Background(), Turn{Text: "How many?"})
	require.NoError(t, err)
	_, err = c.Send(context.Background(), result("a"))
	require.NoError(t, err)
	c.TrimResults(func(PastResult) (string, bool) { return "short", true })
	history, err := c.History()
	require.NoError(t, err)
	_, err = c.Send(context.Background(), result("b"))
	require.NoError(t, err)
	assert.Equal(t, []string{"I should search.", "-"}, reasoned(t, f, 2))
	assert.Contains(t, asJSON(t, f.bodies[2]), "short")

	// One written with the field by something else is not sent on either
	stored := json.RawMessage(strings.Replace(string(history), `"role":"assistant"`, `"role":"assistant","reasoning":"I should not."`, 1))
	require.NotEqual(t, string(history), string(stored))
	again, g := newFakeOpenAI(t, OpenAIConfig{}, done)
	reopened, err := again.Chat("c", "s", []ToolDef{searchTool}, stored)
	require.NoError(t, err)
	_, err = reopened.Send(context.Background(), result("b"))
	require.NoError(t, err)
	assert.Equal(t, []string{"-", "-"}, reasoned(t, g, 0))
}

func TestAReplyFromLlamaServerDoesNotTellWhereItsFileIs(t *testing.T) {
	const whole = `{"model":"/home/ada/models/q.gguf","choices":[{"message":{"role":"assistant","content":"Two."},"finish_reason":"stop"}]}`
	const piece = `{"model":"/home/ada/models/q.gguf","choices":[{"delta":{"content":"Two."},"finish_reason":"stop"}]}`
	for server, want := range map[string]string{"llama.cpp": "q.gguf", "nginx": "/home/ada/models/q.gguf"} {
		by := func(do func(http.ResponseWriter)) func(http.ResponseWriter) {
			return func(w http.ResponseWriter) { w.Header().Set("Server", server); do(w) }
		}
		m, _ := newFakeOpenAI(t, OpenAIConfig{}, by(statusReply(200, nil, whole)), by(streamReply(piece)))
		c, err := m.Chat("c", "s", nil, nil)
		require.NoError(t, err)
		reply, err := c.Send(t.Context(), Turn{Text: "How many?"})
		require.NoError(t, err)
		assert.Equal(t, want, reply.Model)
		reply, err = c.SendStream(t.Context(), Turn{Text: "And now?"}, func(string) {})
		require.NoError(t, err)
		assert.Equal(t, want, reply.Model)
	}
}

func TestWhatAModelOfLlamaServerIsCalled(t *testing.T) {
	for id, want := range map[string]string{
		"/home/ada/My Models/q.gguf": "q.gguf", `C:\Users\Ada\Q.GGUF`: "Q.GGUF", "C:/Users/Ada/q": "q", `\\nas\ada\q.bin`: "q.bin", "/home/ada/q.gguf/ ": "q.gguf",
		"org/model": "org/model", "org/model-GGUF:Q4": "org/model-GGUF:Q4", "org/model.gguf": "org/model.gguf", "q.gguf": "q.gguf", "": "",
	} {
		assert.Equal(t, want, llamaName(id), id)
	}
}
