package llm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() { askAgainWait = time.Millisecond }

const (
	openAICallStart = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"search","arguments":"{\"query\":"}}]}}]}`
	openAIFailure   = `{"error":{"message":"The server had an error while processing your request. Sorry about that!","type":"server_error"},"usage":{"prompt_tokens":70,"completion_tokens":3}}`
	openAIText      = `{"choices":[{"delta":{"content":"Let me look."}}]}`
	openAIAnswer    = `{"choices":[{"delta":{"content":"Two."},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":2}}`

	claudeStart = `event: message_start
data: {"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":70,"output_tokens":3}}}

`
	claudeCallStart = claudeStart + `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"search","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":"}}

`
	claudeText = claudeStart + `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Let me look."}}

`
	claudeFailure = `event: error
data: {"type":"error","error":{"type":"api_error","message":"Internal server error"}}

`
	claudeAnswer = `event: message_start
data: {"type":"message_start","message":{"id":"msg_3","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":50,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Two."}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`
)

// raw streams text and, when drop is set, cuts the connection in place of an end.
func raw(text string, drop bool) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, text)
		if drop {
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
	}
}

func chunks(cs ...string) string { return "data: " + strings.Join(cs, "\n\ndata: ") + "\n\n" }

// stream is a chat on a server and the requests that server got.
type stream struct {
	chat     Chat
	requests func() []string
}

// streams is one server for each protocol that sends the replies kinds name, one after another.
func streams(t *testing.T, kinds ...string) map[string]stream {
	t.Helper()
	openaiReplies := map[string]func(http.ResponseWriter){
		"call, error": raw(chunks(openAICallStart, openAIFailure), false),
		"text, error": raw(chunks(openAIText, openAIFailure), false),
		"text, cut":   raw(chunks(openAIText), true),
		"no end":      raw(chunks(openAICallStart), false),
		"bad request": raw(chunks(openAICallStart, `{"error":{"message":"no","type":"BadRequestError","code":400}}`), false),
		"no model":    raw(chunks(openAICallStart, `{"error":{"message":"no","code":"model_not_found"}}`), false),
		"refused":     raw(chunks(openAICallStart, `{"error":{"message":"no","code":"content_filter"}}`), false),
		"too long":    raw(chunks(openAICallStart, `{"error":{"message":"no","code":"context_length_exceeded"}}`), false),
		"status 503":  statusReply(503, nil, `{"error":{"message":"down"}}`),
		"answer":      raw(chunks(openAIAnswer, "[DONE]"), false),
	}
	fail := func(kind string) func(http.ResponseWriter) {
		return raw(claudeCallStart+`event: error
data: {"type":"error","error":{"type":"`+kind+`","message":"no"}}

`, false)
	}
	claudeReplies := map[string]func(http.ResponseWriter){
		"call, error": raw(claudeCallStart+claudeFailure, false),
		"text, error": raw(claudeText+claudeFailure, false),
		"text, cut":   raw(claudeText, true),
		"no end":      raw(claudeCallStart, false),
		"bad request": fail("invalid_request_error"),
		"no model":    fail("not_found_error"),
		"refused":     fail("permission_error"),
		"too long":    raw(claudeCallStart+strings.Replace(claudeFailure, "Internal server error", "prompt is too long: 210000 tokens > 200000 maximum", 1), false),
		"status 503":  statusReply(503, nil, `{"type":"error","error":{"type":"api_error","message":"down"}}`),
		"answer":      raw(claudeAnswer, false),
	}
	out := map[string]stream{}
	for protocol, replies := range map[string]map[string]func(http.ResponseWriter){"openai": openaiReplies, "anthropic": claudeReplies} {
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			got = append(got, string(body))
			if len(got) > len(kinds) {
				t.Error("no reply queued")
				return
			}
			replies[kinds[len(got)-1]](w)
		}))
		t.Cleanup(srv.Close)
		// Claude's client has its own retries, set as they are in use
		m, err := NewAnthropicModel(AnthropicConfig{APIKey: "k", Model: "claude-test", BaseURL: srv.URL}, option.WithMaxRetries(modelMaxRetries))
		if protocol == "openai" {
			m, err = NewOpenAIModel(OpenAIConfig{BaseURL: srv.URL, Model: "gpt-oss:20b"})
		}
		require.NoError(t, err)
		chat, err := m.Chat("conv", "s", []ToolDef{searchTool}, nil)
		require.NoError(t, err)
		out[protocol] = stream{chat, func() []string { return got }}
	}
	return out
}

func TestAReplyThatBreaksOffIsAskedForAgain(t *testing.T) {
	for _, first := range []string{"call, error", "text, error", "text, cut", "no end"} {
		for protocol, s := range streams(t, first, "call, error", "answer") {
			t.Run(protocol+" "+first, func(t *testing.T) {
				seen, taken := "", 0
				ctx := WithTakeBack(context.Background(), func() { taken++; seen = "" })
				reply, err := s.chat.SendStream(ctx, Turn{Text: "hello"}, func(s string) { seen += s })
				require.NoError(t, err)
				assert.Equal(t, "Two.", reply.Text)
				assert.Equal(t, "Two.", seen)
				assert.Empty(t, reply.Calls, "no call of a broken-off reply is passed on")
				want := 0
				if strings.HasPrefix(first, "text") {
					want = 1
				}
				assert.Equal(t, want, taken, "text is taken back only when some was given")

				sent := s.requests()
				require.Len(t, sent, 3)
				assert.Equal(t, sent[0], sent[1], "first the same request")
				assert.Contains(t, sent[2], "did not arrive", "then one with other words")

				require.Len(t, reply.Broken, 2)
				assert.Equal(t, TokenUsage{Input: 70, Output: 3}, reply.Broken[1])
				assert.Equal(t, TokenUsage{Input: 50, Output: 2}, reply.Usage, "the size of the conversation is not that of three")

				history, err := s.chat.History()
				require.NoError(t, err)
				assert.NotContains(t, string(history), "search", "nor kept")
				assert.Equal(t, 1, strings.Count(string(history), "hello"))
			})
		}
	}
}

func TestAReplyIsAskedForThreeTimesAtMost(t *testing.T) {
	for protocol, s := range streams(t, "call, error", "call, error", "call, error") {
		t.Run(protocol, func(t *testing.T) {
			_, err := s.chat.SendStream(context.Background(), Turn{Text: "hello"}, func(string) {})
			require.Error(t, err)
			assert.True(t, BrokeOff(err))
			assert.Equal(t, TokenUsage{Input: 210, Output: 9}, TokenUsage{}.Plus(Broken(err)...))
			assert.Len(t, s.requests(), 3)
		})
	}
}

// Without a way to take back what was given, sending again would repeat it.
func TestTextThatCannotBeTakenBackEndsTheReply(t *testing.T) {
	for protocol, s := range streams(t, "text, error") {
		t.Run(protocol, func(t *testing.T) {
			seen := ""
			_, err := s.chat.SendStream(context.Background(), Turn{Text: "hello"}, func(s string) { seen += s })
			require.Error(t, err)
			assert.Equal(t, "Let me look.", seen)
			assert.Len(t, s.requests(), 1)
		})
	}
}

func TestAMistakeThatWouldComeAgainIsNotTriedAgain(t *testing.T) {
	for _, kind := range []string{"bad request", "no model", "refused", "too long"} {
		for protocol, s := range streams(t, kind) {
			t.Run(protocol+" "+kind, func(t *testing.T) {
				_, err := s.chat.SendStream(context.Background(), Turn{Text: "hello"}, nil)
				require.Error(t, err)
				assert.Len(t, s.requests(), 1)
				if kind == "too long" {
					require.ErrorIs(t, err, ErrContextOverflow)
				}
			})
		}
	}
}

// Each request that gets no reply is sent again by the client too. Were that count begun anew each time, one turn could be nine requests.
func TestAskingAgainAndTheClientsRetriesDoNotMultiply(t *testing.T) {
	for protocol, s := range streams(t, "status 503", "status 503", "call, error", "status 503", "call, error", "status 503") {
		t.Run(protocol, func(t *testing.T) {
			_, err := s.chat.SendStream(context.Background(), Turn{Text: "hello"}, nil)
			var status *StatusError
			require.ErrorAs(t, err, &status)
			assert.Equal(t, 503, status.StatusCode)
			assert.False(t, BrokeOff(err), "the last one never began")
			assert.Len(t, Broken(err), 2, "what the others used is not lost")
			assert.Len(t, s.requests(), 6)
		})
	}
}

func TestStoppingEndsTheWaitToAskAgain(t *testing.T) {
	askAgainWait = time.Hour
	t.Cleanup(func() { askAgainWait = time.Millisecond })
	for protocol, s := range streams(t, "text, error") {
		t.Run(protocol, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			taken := false
			_, err := s.chat.SendStream(WithTakeBack(ctx, func() { taken = true }), Turn{Text: "hello"}, func(string) { cancel() })
			require.Error(t, err)
			assert.False(t, taken, "what the person had read stays")
			assert.Len(t, s.requests(), 1)
		})
	}
}

// Agents ask without a stream.
func TestAReplyThatDidNotComeWholeIsAskedForAgain(t *testing.T) {
	const good = `{"choices":[{"message":{"content":"Two."},"finish_reason":"stop"}]}`
	for name, broken := range map[string]func(http.ResponseWriter){
		"an error for a reply": jsonReply(`{"error":{"message":"Sorry about that!","type":"server_error"}}`),
		"half a reply":         jsonReply(good[:30]),
		"a cut connection": func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", fmt.Sprint(len(good)))
			_, _ = io.WriteString(w, good[:30])
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, f := newFakeOpenAI(t, OpenAIConfig{}, broken, jsonReply(good))
			reply, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hello"})
			require.NoError(t, err)
			assert.Equal(t, "Two.", reply.Text)
			assert.Len(t, reply.Broken, 1)
			assert.Equal(t, f.bodies[0], f.bodies[1], "the same request")
		})
	}
}
