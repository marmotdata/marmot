package modelconn

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Claude says what a reply wrote only at its end, and one or so at its start. What was written before the connection broke is paid for all the same.
func TestBreakWhatABrokenClaudeReplyWroteIsInTheLedger(t *testing.T) {
	long, err := json.Marshal(strings.Repeat("word ", 7000))
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `event: message_start
data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":70,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+string(long)+`}}

event: error
data: {"type":"error","error":{"type":"api_error","message":"Internal server error"}}

`)
	}))
	t.Cleanup(srv.Close)
	f := newFleet(t, "")
	l := f.withLedger(t)
	c := priced(member("run", LocationLocal), 1, 1)
	require.NoError(t, f.svc.AddProvided(Provided{Connection: c, Build: func(Purpose) (llm.ChatModel, error) {
		return llm.NewAnthropicModel(llm.AnthropicConfig{APIKey: "k", Model: "claude-test", BaseURL: srv.URL})
	}}))
	s := f.agentRun(t, nil, nil)
	_, err = s.Send(t.Context(), piece("hello", sensitivity.Person), func(string) {})
	require.Error(t, err)
	got := spending(t, l)
	require.Len(t, got, 1)
	t.Logf("in %d out %d status %s", got[0].InputTokens, got[0].OutputTokens, got[0].CostStatus)
	assert.Greater(t, got[0].OutputTokens, int64(5000), "35 kB of text was written, about 10,000 tokens")
}

// breaking is a run on a server that breaks off every reply but the one numbered whole, and says what each used. They cost a dollar each.
func breaking(t *testing.T, whole int, budget *float64) (Session, *modelusage.Ledger, *int) {
	t.Helper()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.Header().Set("Content-Type", "text/event-stream")
		usage := `"usage":{"prompt_tokens":100,"completion_tokens":1000}`
		if asked == whole {
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],`+usage+"}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `data: {"error":{"message":"Sorry about that!"},`+usage+"}\n\n")
	}))
	t.Cleanup(srv.Close)
	f := newFleet(t, "")
	l := f.withLedger(t)
	c := priced(member("run", LocationLocal), 0, 1000)
	c.MaxOutputTokens = 1000
	require.NoError(t, f.svc.AddProvided(Provided{Connection: c, Build: func(Purpose) (llm.ChatModel, error) {
		return llm.NewOpenAIModel(llm.OpenAIConfig{Model: "m", BaseURL: srv.URL})
	}}))
	return f.agentRun(t, budget, nil), l, &asked
}

func TestEveryReplyThatBrokeOffIsInTheLedger(t *testing.T) {
	s, l, asked := breaking(t, 3, nil)
	_, err := s.Send(t.Context(), piece("one", sensitivity.Person), func(string) {})
	require.NoError(t, err)
	got := spending(t, l)
	require.Len(t, got, 1)
	assert.Equal(t, []any{3, int64(3), int64(300), int64(3000)}, []any{*asked, got[0].Calls, got[0].InputTokens, got[0].OutputTokens})
	assert.Equal(t, 1100, s.(*session).counted, "the conversation is no longer for it")

	s, l, _ = breaking(t, 0, nil)
	_, err = s.Send(t.Context(), piece("one", sensitivity.Person), func(string) {})
	require.Error(t, err)
	assert.Equal(t, int64(3000), spending(t, l)[0].OutputTokens, "the last one too")
}

// A budget is a promise: each reply is reserved for, and none is asked for that it does not cover.
func TestABudgetHoldsWhenRepliesBreakOff(t *testing.T) {
	budget := 2.5
	s, l, asked := breaking(t, 3, &budget)
	_, err := s.Send(t.Context(), piece("one", sensitivity.Person), func(string) {})
	require.ErrorIs(t, err, ErrBudgetReached)
	assert.Equal(t, 2, *asked)
	got := spending(t, l)
	assert.InDelta(t, 2.0, *got[0].CostUSD, 1e-9)
	assert.Equal(t, int64(2), got[0].Calls)
}
