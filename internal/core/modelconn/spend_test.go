package modelconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	testAgent = "10000000-0000-0000-0000-00000000000a"
	testRun   = "80000000-0000-0000-0000-000000000001"
	testUser  = "20000000-0000-0000-0000-000000000001"
)

// withLedger gives the fleet a real ledger.
func (f *fleet) withLedger(t *testing.T) *modelusage.Ledger {
	t.Helper()
	f.svc.usage = modelusage.New(pgtest.TempDB(t))
	return f.svc.usage
}

func (f *fleet) agentRun(t *testing.T, budget *float64, change func(*Opening)) Session {
	t.Helper()
	return f.run(t, func(o *Opening) {
		o.Subject, o.BudgetUSD = Subject{TaskID: testAgent, RunID: testRun, UserID: testUser}, budget
		if change != nil {
			change(o)
		}
	})
}

func priced(c Connection, in, out float64) Connection {
	c.InputPricePerMTok, c.OutputPricePerMTok = &in, &out
	return c
}

func uses(in, out int64) *llm.Reply {
	return &llm.Reply{Text: "ok", Model: "answered", Usage: llm.TokenUsage{Input: in, Output: out}}
}

func spending(t *testing.T, l *modelusage.Ledger) []modelusage.ModelTotal {
	t.Helper()
	models, err := l.Models(t.Context(), modelusage.Filter{Month: time.Now()})
	require.NoError(t, err)
	return models
}

func TestEveryCallIsInTheLedger(t *testing.T) {
	f := newFleet(t, continueOnLocal, priced(member("run", LocationExternal), 1, 2), priced(member("plan", ""), 1, 1), member("local", LocationLocal))
	l := f.withLedger(t)
	f.models["run"].Answer = llmtest.Script(uses(100, 10), uses(200, 20))
	f.models["plan"].Answer = llmtest.Script(uses(1000, 100))
	f.models["local"].Answer = llmtest.Script(uses(7, 3), &llm.Reply{Text: "unreported"})
	s := f.agentRun(t, nil, func(o *Opening) { o.Planning = "plan" })
	ask := func(k sensitivity.Kind) {
		t.Helper()
		_, err := s.Send(t.Context(), piece("x", k), nil)
		require.NoError(t, err)
	}
	ask(sensitivity.Person)
	ask(sensitivity.Person)
	_, err := s.Planning(t.Context())
	require.NoError(t, err)
	ask(sensitivity.Person)
	ask(sensitivity.Rows)
	ask(sensitivity.Rows)
	s.Close(t.Context())

	got := spending(t, l)
	require.Len(t, got, 3)
	assert.Equal(t, []any{"run", "run", "external", "answered", int64(2), int64(300), int64(30)}, []any{got[0].Slot, got[0].ConnectionID, got[0].Location, got[0].Model, got[0].Calls, got[0].InputTokens, got[0].OutputTokens})
	assert.InDelta(t, 0.00036, *got[0].CostUSD, 1e-12)
	assert.Equal(t, []any{"planning", "plan", "external", int64(1000)}, []any{got[1].Slot, got[1].ConnectionID, got[1].Location, got[1].InputTokens}, "where nobody said counts as external")
	assert.Equal(t, []any{"sensitive", "local", "local", int64(2)}, []any{got[2].Slot, got[2].ConnectionID, got[2].Location, got[2].Calls})
	assert.Nil(t, got[2].CostUSD, "no price is not a price of 0")
	assert.Greater(t, got[2].InputTokens, int64(7), "what the server did not report is estimated")

	total, err := l.Total(t.Context(), modelusage.Filter{RunID: testRun, UserID: testUser, TaskID: testAgent})
	require.NoError(t, err)
	assert.Equal(t, int64(5), total.Calls)
}

func TestAFailedCallCountsWhenTheModelMayHaveWorkedOnIt(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		used bool
	}{
		"cancelled":        {fmt.Errorf("api: %w", context.Canceled), true},
		"timed out":        {fmt.Errorf("api: %w", context.DeadlineExceeded), true},
		"broke off":        {&llm.StatusError{StatusCode: http.StatusOK}, true},
		"cut connection":   {fmt.Errorf("api: %w", io.ErrUnexpectedEOF), true},
		"unreadable call":  {errors.New("error parsing tool call"), true},
		"turned away":      {broken(400), false},
		"server error":     {broken(500), false},
		"busy":             {&llm.RateLimitError{StatusCode: 429, Err: errors.New("busy")}, false},
		"nobody there":     {fmt.Errorf("api: %w", &net.OpError{Op: "dial", Err: errors.New("connection refused")}), false},
		"not a model":      {llm.ErrNotAModelAPI, false},
		"refused address":  {llm.ErrRefusedAddress, false},
		"dropped mid-read": {fmt.Errorf("api: %w", &net.OpError{Op: "read", Err: errors.New("reset")}), true},
	} {
		assert.Equal(t, tc.used, spent(tc.err), name)
	}

	f := newFleet(t, "", priced(member("run", LocationLocal), 1, 1))
	l := f.withLedger(t)
	ctx, cancel := context.WithCancel(t.Context())
	f.models["run"].Answer = func(llmtest.Request) (*llm.Reply, error) { cancel(); return nil, context.Canceled }
	s := f.agentRun(t, nil, nil)
	_, err := s.Send(ctx, piece(strings.Repeat("word ", 700), sensitivity.Person), nil)
	require.ErrorIs(t, err, context.Canceled)
	got := spending(t, l)
	require.Len(t, got, 1, "also once whatever asked for the call is gone")
	assert.InDelta(t, 1000, got[0].InputTokens, 50)
	assert.Equal(t, modelusage.StatusEstimated, got[0].CostStatus)
}

func TestARunStopsAtItsBudget(t *testing.T) {
	c := priced(member("run", LocationLocal), 1000, 1000)
	c.MaxOutputTokens = 1000
	spare := priced(member("spare", LocationLocal), 0, 0)
	f := newFleet(t, "", c, spare)
	l := f.withLedger(t)
	f.models["run"].Answer = llmtest.Script(uses(1000, 500), uses(1000, 500))
	budget := 3.0
	s := f.agentRun(t, &budget, func(o *Opening) { o.Fallback = "spare" })
	_, err := s.Send(t.Context(), piece("one", sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
	require.ErrorIs(t, err, ErrBudgetReached)
	assert.Len(t, f.models["run"].Requests(), 1, "nothing of the refused call was sent")
	assert.Empty(t, f.models["spare"].Requests(), "a budget that is reached is no failure of the model")
	assert.Equal(t, []string{"budget_reached budget"}, f.log.kinds())
	assert.Equal(t, sensitivity.Clean, s.Holds().Class)
	for _, manages := range []bool{true, false} {
		words := ExplainRefusal(err, manages)
		assert.Contains(t, words, "$3.00")
		assert.NotContains(t, words, canary)
	}

	// Raising it lifts it, and nothing stays reserved
	s.Close(t.Context())
	more := 6.0
	s = f.agentRun(t, &more, nil)
	_, err = s.Send(t.Context(), piece("two", sensitivity.Person), nil)
	require.NoError(t, err)
	s.Close(t.Context())
	total, err := l.Total(t.Context(), modelusage.Filter{TaskID: testAgent})
	require.NoError(t, err)
	assert.InDelta(t, 3.0, *total.CostUSD, 1e-9)
}

func TestABudgetNeedsAPriceOnEveryModelUsed(t *testing.T) {
	f := newFleet(t, "", member("run", LocationLocal))
	f.withLedger(t)
	budget := 5.0
	s := f.agentRun(t, &budget, nil)
	_, err := s.Send(t.Context(), piece("one", sensitivity.Person), nil)
	require.ErrorIs(t, err, modelusage.ErrNoPrice)
	assert.Empty(t, f.models["run"].Requests())
	assert.Contains(t, ExplainRefusal(err, true), "Model run has no price")
	assert.Contains(t, ExplainRefusal(err, true), "Settings > Models")
	assert.Contains(t, ExplainRefusal(err, false), "Ask an administrator")

	// The fallback too
	f = newFleet(t, "", priced(member("run", LocationLocal), 0, 0), member("spare", LocationLocal))
	f.withLedger(t)
	f.models["run"].Answer = llmtest.Script(broken(500))
	s = f.agentRun(t, &budget, func(o *Opening) { o.Fallback = "spare" })
	_, err = s.Send(t.Context(), piece("one", sensitivity.Person), nil)
	require.ErrorIs(t, err, modelusage.ErrNoPrice)
	require.ErrorContains(t, err, "status 500")
	assert.Empty(t, f.models["spare"].Requests())
}

func TestABudgetIsNotHeldOnTrust(t *testing.T) {
	budget := 5.0
	f := newFleet(t, "", priced(member("run", LocationLocal), 1, 1), priced(member("spare", LocationLocal), 1, 1))
	_, err := f.svc.Open(t.Context(), Opening{Use: UseAgent, Run: "run", BudgetUSD: &budget})
	require.Error(t, err, "without a ledger")
	_, err = f.svc.Open(t.Context(), Opening{Use: UseDraft, Run: "run", BudgetUSD: &budget})
	require.Error(t, err, "only an agent has one")

	// A ledger that is gone lets nothing through and is no reason to try the fallback
	db := pgtest.TempDB(t)
	f.svc.usage = modelusage.New(db)
	s := f.agentRun(t, &budget, func(o *Opening) { o.Fallback = "spare" })
	db.Close()
	_, err = s.Send(t.Context(), piece("one", sensitivity.Person), nil)
	require.Error(t, err)
	assert.Empty(t, f.models["run"].Requests())
	assert.Empty(t, f.models["spare"].Requests())

	// Without a budget the reply is worth more than its row
	s = f.agentRun(t, nil, nil)
	_, err = s.Send(t.Context(), piece("one", sensitivity.Person), nil)
	require.NoError(t, err)
}

// ollama is a server that runs its model with window tokens once it has loaded it.
func ollama(t *testing.T, window int, loaded *bool) (string, *int) {
	t.Helper()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			asked++
			*loaded = true
			_, _ = io.WriteString(w, `{"model":"m","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		case "/api/show":
			_, _ = io.WriteString(w, `{"model_info":{"qwen.context_length":262144}}`)
		case "/api/ps":
			models := []map[string]any{}
			if *loaded {
				models = append(models, map[string]any{"name": "qwen:27b", "model": "qwen:27b", "context_length": window})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"models": models})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1", &asked
}

// Ollama refuses nothing that is too long: it drops the oldest messages and answers. The window it really runs a model with is often smaller than the one entered.
func TestTheWindowTheServerReallyHasIsTheOneThatCounts(t *testing.T) {
	loaded := false
	base, asked := ollama(t, 4096, &loaded)
	svc := newService(t, false)
	svc.SetClassifier(kindClassifier{})
	in := ollamaInput("Local")
	in.BaseURL, in.Model = base, "qwen:27b"
	c, err := svc.Create(t.Context(), in, "tester")
	require.NoError(t, err)
	s, err := svc.Open(t.Context(), Opening{Use: UseAgent, Run: c.ID})
	require.NoError(t, err)
	half := piece(strings.Repeat("word ", 1700), sensitivity.Person)
	_, err = s.Send(t.Context(), half, nil)
	require.NoError(t, err, "until the model is loaded Ollama does not say")
	_, err = s.Send(t.Context(), half, nil)
	require.ErrorIs(t, err, llm.ErrContextOverflow)
	require.ErrorContains(t, err, "4096")
	assert.Equal(t, 1, *asked)
}
