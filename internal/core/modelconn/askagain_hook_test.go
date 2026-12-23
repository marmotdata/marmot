package modelconn

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const (
	hookBroken = `data: {"error":{"message":"Sorry about that!"},"usage":{"prompt_tokens":100,"completion_tokens":1000}}` + "\n\n"
	hookUnsaid = `data: {"choices":[{"delta":{"content":"0123456789012345678901234567890123456789"}}]}` + "\n\n" + `data: {"error":{"message":"Sorry about that!"}}` + "\n\n"
	hookWhole  = `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":1000}}` + "\n\ndata: [DONE]\n\n"
)

// hooked is a run whose model is a real client on a server that calls each of replies in turn, with a scripted spare to fall back on.
func hooked(t *testing.T, budget *float64, replies ...func(w http.ResponseWriter)) (Session, *modelusage.Ledger, *int, *fleet) {
	t.Helper()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked++
		replies[min(asked, len(replies))-1](w)
	}))
	t.Cleanup(srv.Close)
	f := newFleet(t, "", priced(member("spare", LocationLocal), 0, 0))
	f.models["spare"].Answer = llmtest.Script(uses(7, 3))
	l := f.withLedger(t)
	c := priced(member("run", LocationLocal), 0, 1000)
	c.MaxOutputTokens = 1000
	require.NoError(t, f.svc.AddProvided(Provided{Connection: c, Build: func(Purpose) (llm.ChatModel, error) {
		return llm.NewOpenAIModel(llm.OpenAIConfig{Model: "m", BaseURL: srv.URL})
	}}))
	return f.agentRun(t, budget, func(o *Opening) { o.Fallback = "spare" }), l, &asked, f
}

func says(s string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, s)
	}
}

func TestHookARefusedBudgetIsNoReasonToFallBack(t *testing.T) {
	budget := 1.5
	s, l, asked, f := hooked(t, &budget, says(hookBroken))
	_, err := s.Send(t.Context(), piece("one", sensitivity.Person), func(string) {})
	require.ErrorIs(t, err, ErrBudgetReached)
	assert.Equal(t, 1, *asked)
	assert.Empty(t, f.models["spare"].Requests())
	got := spending(t, l)
	require.Len(t, got, 1)
	assert.Equal(t, []any{int64(1), int64(1000)}, []any{got[0].Calls, got[0].OutputTokens})
}

func TestHookTheFallbackAfterRepliesThatBrokeOff(t *testing.T) {
	s, l, asked, _ := hooked(t, nil, says(hookBroken))
	r, err := s.Send(t.Context(), piece("one", sensitivity.Person), func(string) {})
	require.NoError(t, err)
	assert.Equal(t, 3, *asked)
	byID := map[string]modelusage.ModelTotal{}
	for _, m := range spending(t, l) {
		byID[m.ConnectionID] = m
	}
	assert.Equal(t, int64(3000), byID["run"].OutputTokens)
	assert.Equal(t, int64(3), byID["spare"].OutputTokens)
	assert.Equal(t, 10, s.(*session).counted)
	// An agent's run adds up reply.Usage and reply.Broken
	assert.Equal(t, int64(3003), r.Usage.Plus(r.Broken...).Output, "what the run is told it used")
}

func TestHookStoppedInTheWait(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, l, asked, _ := hooked(t, nil, func(w http.ResponseWriter) { says(hookBroken)(w); time.AfterFunc(200*time.Millisecond, cancel) })
	_, err := s.Send(ctx, piece("one", sensitivity.Person), func(string) {})
	require.Error(t, err)
	assert.Equal(t, 1, *asked)
	got := spending(t, l)
	assert.Equal(t, []any{int64(1), int64(1000)}, []any{got[0].Calls, got[0].OutputTokens}, "once, though the hook never ran")
}

func TestHookAFailureOfAnotherKindAfterABrokenReply(t *testing.T) {
	s, l, _, _ := hooked(t, nil, says(hookBroken), func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadRequest) })
	_, _ = s.Send(t.Context(), piece("one", sensitivity.Person), func(string) {})
	for _, m := range spending(t, l) {
		if m.ConnectionID == "run" {
			assert.Equal(t, []any{int64(1), int64(1000)}, []any{m.Calls, m.OutputTokens})
		}
	}
}

func TestHookTextIsEstimatedOnceForEachReply(t *testing.T) {
	s, l, asked, _ := hooked(t, nil, says(hookUnsaid), says(hookUnsaid), says(hookWhole))
	ctx := llm.WithTakeBack(t.Context(), func() {})
	_, err := s.Send(ctx, piece("one", sensitivity.Person), func(string) {})
	require.NoError(t, err)
	assert.Equal(t, 3, *asked)
	assert.InDelta(t, 1000+2*12, spending(t, l)[0].OutputTokens, 4)
}
