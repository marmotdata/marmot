package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const claudeWhole = `{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"Two."}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":3}}`

// claudeServer answers with each of replies in turn, and with the last from then on.
func claudeServer(t *testing.T, replies ...func(http.ResponseWriter)) (ChatModel, *[]string) {
	t.Helper()
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
		replies[min(len(got), len(replies))-1](w)
	}))
	t.Cleanup(srv.Close)
	m, err := NewAnthropicModel(AnthropicConfig{APIKey: "sk-secret-key", Model: "claude-test", BaseURL: srv.URL}, option.WithMaxRetries(modelMaxRetries))
	require.NoError(t, err)
	return m, &got
}

func claudeError(kind string) string {
	return "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"" + kind + "\",\"message\":\"no\"}}\n\n"
}

// Agents ask without a stream, on Claude's protocol too.
func TestBreakClaudeReplyWithoutAStreamThatDidNotComeWhole(t *testing.T) {
	for name, first := range map[string]func(http.ResponseWriter){
		"an error for a reply": jsonReply(`{"type":"error","error":{"type":"api_error","message":"Internal server error"}}`),
		"half a reply":         jsonReply(claudeWhole[:120]),
		"a cut connection": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "400")
			_, _ = io.WriteString(w, claudeWhole[:120])
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, got := claudeServer(t, first, jsonReply(claudeWhole))
			r, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hello"})
			require.NoError(t, err)
			t.Logf("requests %d reply %+v", len(*got), r)
			assert.Equal(t, "Two.", r.Text)
			assert.Len(t, r.Broken, 1)
		})
	}
}

func TestBreakClaudeStreamThatEndsWithoutAStopReason(t *testing.T) {
	lax := strings.Replace(claudeAnswer, `"stop_reason":"end_turn"`, `"stop_reason":null`, 1)
	m, got := claudeServer(t, raw(lax, false))
	c, err := m.Chat("x", "s", nil, nil)
	require.NoError(t, err)
	r, err := c.SendStream(context.Background(), Turn{Text: "hello"}, nil)
	assert.Len(t, *got, 1)
	require.NoError(t, err, "the server said message_stop, so the reply is whole")
	assert.Equal(t, "Two.", r.Text)
}

func TestBreakLaxOpenAIStreams(t *testing.T) {
	for name, s := range map[string]string{
		"done, no finish":       chunks(openAIText, "[DONE]"),
		"finish, no done":       chunks(openAIAnswer),
		"usage last, no finish": chunks(openAIText, `{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`),
	} {
		t.Run(name, func(t *testing.T) {
			m, f := newFakeOpenAI(t, OpenAIConfig{}, raw(s, false), raw(s, false), raw(s, false))
			c, err := m.Chat("x", "s", nil, nil)
			require.NoError(t, err)
			_, err = c.SendStream(context.Background(), Turn{Text: "hello"}, nil)
			assert.NoError(t, err)
			assert.Len(t, f.bodies, 1)
		})
	}
}

func TestBreakErrorsThatWouldComeAgain(t *testing.T) {
	for _, body := range []string{
		`{"error":{"message":"Malformed input request","type":"validationException"}}`,
		`{"error":{"message":"Malformed input request","type":"validation_error"}}`,
		`{"error":{"message":"You don't have access to the model","type":"accessDeniedException"}}`,
		`{"error":{"message":"no such","type":"resourceNotFoundException"}}`,
		`{"error":{"message":"bad","type":"BadRequestError","param":null,"code":400}}`,
		`{"error":{"message":"bad","code":"400"}}`,
		`{"error":{"message":"flagged","code":403}}`,
		`{"error":{"message":"credits","code":402}}`,
		`{"error":{"message":"bad","status":"INVALID_ARGUMENT","code":400}}`,
	} {
		assert.True(t, lastingError([]byte(body)), body)
	}
	for _, body := range []string{
		`{"error":{"message":"x","type":"server_error"}}`, `{"error":{"message":"x","code":502}}`, `{"error":{"message":"x","type":"overloaded_error"}}`,
		`{"error":{"message":"x","type":"throttlingException"}}`, `{"error":{"message":"x","type":"modelStreamErrorException"}}`, `{"error":{"message":"x","type":"InternalServerError","code":500}}`,
		`{"error":{"message":"x","code":429,"type":"rate_limit_error"}}`, `{"error":null}`, `{"error":"boom"}`, `null`, ``,
	} {
		assert.False(t, lastingError([]byte(body)), body)
	}
}

func TestBreakAnEmptyErrorBesideAGoodReply(t *testing.T) {
	for _, e := range []string{`{}`, `""`, `{"message":"","type":"","code":null}`, `false`} {
		m, f := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(`{"error":`+e+`,"choices":[{"message":{"content":"Two."},"finish_reason":"stop"}]}`), jsonReply(`{}`), jsonReply(`{}`))
		r, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hello"})
		if assert.NoError(t, err, e) {
			assert.Equal(t, "Two.", r.Text)
		}
		assert.Len(t, f.bodies, 1, e)
	}
}

// The server's words can repeat the key or what the server was sent, so the log has neither them nor the key.
func TestBreakNoKeyInTheLog(t *testing.T) {
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	bad := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"key sk-secret-key failed\"}}\n\n"
	m, _ := claudeServer(t, raw(claudeText+bad, false))
	c, _ := m.Chat("x", "s", nil, nil)
	_, err := c.SendStream(context.Background(), Turn{Text: "hello"}, nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "sk-secret-key")
	o, _ := newFakeOpenAI(t, OpenAIConfig{APIKey: "sk-secret-key"}, raw(chunks(`{"error":{"message":"key sk-secret-key failed"}}`), false), raw(chunks(`{"error":"key sk-secret-key failed"}`), false), raw(chunks(`{"error":{"message":"key sk-secret-key failed"}}`), false))
	oc, _ := o.Chat("x", "s", nil, nil)
	_, err = oc.SendStream(context.Background(), Turn{Text: "hello"}, nil)
	require.Error(t, err)
	// Not JSON in the error event
	m2, _ := claudeServer(t, raw(claudeText+"event: error\ndata: upstream refused sk-secret-key\n\n", false))
	c2, _ := m2.Chat("x", "s", nil, nil)
	_, err = c2.SendStream(context.Background(), Turn{Text: "hello"}, nil)
	require.Error(t, err)
	t.Log(buf.String())
	assert.NotContains(t, buf.String(), "sk-secret-key")
	assert.NotContains(t, buf.String(), "failed\"")
	assert.NotContains(t, buf.String(), "refused")
	assert.Equal(t, 3, strings.Count(buf.String(), "broke_off"))
	assert.Equal(t, 3, strings.Count(buf.String(), "last_error"))
	assert.Contains(t, buf.String(), `"last_error":"error from the server","status":200`)
}

// A seeded conversation answers the last reply's calls once, however often it is asked.
func TestBreakSeededConversations(t *testing.T) {
	past := []Exchange{{Turn: Turn{Text: "q"}, Reply: Reply{Calls: []ToolCall{{ID: "z", Name: "search", Input: json.RawMessage(`{"query":"a"}`)}}}}}
	turn := Turn{Results: []ToolResult{{CallID: "z", Content: "found"}}}
	m, got := claudeServer(t, raw(claudeCallStart+claudeFailure, false), raw(claudeCallStart, false), raw(claudeAnswer, false))
	c, err := m.(SeededModel).Seed("x", "s", []ToolDef{searchTool}, past)
	require.NoError(t, err)
	_, err = c.SendStream(context.Background(), turn, nil)
	require.NoError(t, err)
	require.Len(t, *got, 3)
	for _, b := range *got {
		assert.Equal(t, 1, strings.Count(b, `"tool_result"`), b)
	}
	o, f := newFakeOpenAI(t, OpenAIConfig{}, raw(chunks(openAICallStart, openAIFailure), false), raw(chunks(openAICallStart), false), raw(chunks(openAIAnswer), false))
	c, err = o.(SeededModel).Seed("x", "s", []ToolDef{searchTool}, past)
	require.NoError(t, err)
	_, err = c.SendStream(context.Background(), turn, nil)
	require.NoError(t, err)
	assert.Len(t, f.bodies, 3)
	h, _ := c.History()
	assert.Equal(t, 1, strings.Count(string(h), "found"))
}

func TestBreakTheThinkingRetryAfterABrokenReply(t *testing.T) {
	refusal := statusReply(400, nil, `{"type":"error","error":{"type":"invalid_request_error","message":"The block is bound to a different conversation"}}`)
	m, got := claudeServer(t, raw(claudeCallStart+claudeFailure, false), refusal, raw(claudeAnswer, false))
	c, _ := m.Chat("x", "s", nil, nil)
	r, err := c.SendStream(context.Background(), Turn{Text: "hello"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "Two.", r.Text)
	assert.Len(t, *got, 3)
}

func TestBreakClaudeLastingKinds(t *testing.T) {
	for _, k := range []string{"invalid_request_error", "authentication_error", "billing_error", "permission_error", "not_found_error", "request_too_large"} {
		m, got := claudeServer(t, raw(claudeCallStart+claudeError(k), false))
		c, _ := m.Chat("x", "s", nil, nil)
		_, err := c.SendStream(context.Background(), Turn{Text: "hello"}, nil)
		require.Error(t, err)
		assert.Len(t, *got, 1, k)
	}
}
