package modelconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// fleet is a gate over several connections, each a model that keeps every request whole.
type fleet struct {
	svc      *Service
	settings *memorySettings
	models   map[string]*llmtest.Recorder
	log      decisions
}

// member is a connection whose id is its name.
func member(name string, l Location) Connection {
	return Connection{ID: name, Name: name, Location: l, ContextTokens: 100_000}
}

func newFleet(t *testing.T, rule string, conns ...Connection) *fleet {
	t.Helper()
	f := &fleet{settings: &memorySettings{values: map[string]string{}}, models: map[string]*llmtest.Recorder{}}
	if rule != "" {
		f.settings.values[SensitiveDataKey] = rule
	}
	f.svc = NewService(nil, f.settings, nil)
	f.svc.SetClassifier(kindClassifier{})
	for _, c := range conns {
		m := &llmtest.Recorder{ModelName: c.Name}
		f.models[c.ID] = m
		require.NoError(t, f.svc.AddProvided(Provided{Connection: c, Build: func(Purpose) (llm.ChatModel, error) { return m, nil }}))
	}
	return f
}

// run opens an agent's run on the connection named run.
func (f *fleet) run(t *testing.T, change func(*Opening)) Session {
	t.Helper()
	o := Opening{Use: UseAgent, Run: "run", Log: &f.log, System: []Piece{{Text: "You are an agent.", From: sensitivity.Origin{Kind: sensitivity.Marmot}}}}
	if change != nil {
		change(&o)
	}
	s, err := f.svc.Open(t.Context(), o)
	require.NoError(t, err)
	return s
}

func (f *fleet) noCanaryAt(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		require.Empty(t, f.models[id].Find(canary), id)
	}
	require.NotContains(t, fmt.Sprintf("%+v", f.log), canary)
}

func calls(ids ...string) *llm.Reply {
	r := &llm.Reply{Stop: llm.StopToolUse}
	for _, id := range ids {
		r.Calls = append(r.Calls, llm.ToolCall{ID: id, Name: "look", Input: json.RawMessage(`{}`)})
	}
	return r
}

func result(id, text string, k sensitivity.Kind) Turn {
	return Turn{Results: []Result{{ToolResult: llm.ToolResult{CallID: id, Content: text}, From: sensitivity.Origin{Kind: k}}}}
}

const continueOnLocal = `{"allowed":"local_private","continue_on":"local"}`

func broken(status int) error { return &llm.StatusError{StatusCode: status, Message: canary} }

func TestARunGoesOnWhereSensitiveDataMayGo(t *testing.T) {
	f := newFleet(t, continueOnLocal, member("run", LocationExternal), member("local", LocationLocal))
	f.models["run"].Answer = llmtest.Script(calls("a"))
	s := f.run(t, nil)
	_, err := s.Send(t.Context(), piece("Find out.", sensitivity.Person), nil)
	require.NoError(t, err)
	reply, err := s.Send(t.Context(), result("a", canary, sensitivity.Rows), nil)
	require.NoError(t, err)
	assert.Equal(t, "Done.", reply.Text)

	f.noCanaryAt(t, "run")
	require.Len(t, f.models["local"].Requests(), 1)
	got := f.models["local"].Requests()[0]
	assert.Equal(t, "You are an agent.", got.System)
	require.Len(t, got.Past, 1, "what was said so far goes with it")
	assert.Equal(t, "Find out.", got.Past[0].Turn.Text)
	assert.Equal(t, "a", got.Past[0].Reply.Calls[0].ID)
	assert.Equal(t, canary, got.Turn.Results[0].Content)

	require.Equal(t, []string{"switched sensitive_data"}, f.log.kinds(), "one line, not one for the switch and one for the data")
	d := f.log[0]
	assert.Equal(t, []any{"run", "local", SlotSensitive, "Read customers.email"}, []any{d.From.ID, d.To.ID, d.Slot, d.Why})
	assert.Equal(t, "local", s.Connection().ID)
	assert.Equal(t, sensitivity.Sensitive, s.Holds().Class)

	// It stays there
	_, err = s.Send(t.Context(), piece("Thanks.", sensitivity.Person), nil)
	require.NoError(t, err)
	assert.Len(t, f.models["run"].Requests(), 1)
	assert.Len(t, f.models["local"].Requests(), 2)
}

func TestAContextThatIsAlreadySensitiveOpensWhereItMayGo(t *testing.T) {
	for _, use := range []Use{UseChat, UseAgent, UseDraft} {
		f := newFleet(t, continueOnLocal, member("run", LocationExternal), member("local", LocationLocal))
		s := f.run(t, func(o *Opening) {
			o.Use, o.Scope, o.Holds = use, "scope", sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read customers.email"}
		})
		assert.Equal(t, "local", s.Connection().ID)
		_, err := s.Send(t.Context(), piece(canary, sensitivity.Person), nil)
		require.NoError(t, err)
		f.noCanaryAt(t, "run")
		assert.NotEmpty(t, f.models["local"].Find(canary))
		assert.Equal(t, []string{"switched sensitive_data"}, f.log.kinds())
	}
}

func TestWithNowhereToGoOnTheRunIsRefused(t *testing.T) {
	small := member("local", LocationLocal)
	small.ContextTokens = 8100
	for name, tc := range map[string]struct {
		rule  string
		conns []Connection
		why   string
	}{
		"none chosen":  {"", []Connection{member("local", LocationLocal)}, ""},
		"gone":         {continueOnLocal, nil, "no longer connected"},
		"not allowed":  {continueOnLocal, []Connection{member("local", "")}, "may not receive"},
		"under local":  {`{"allowed":"local","continue_on":"local"}`, []Connection{member("local", LocationPrivate)}, "may not receive"},
		"too small":    {continueOnLocal, []Connection{small}, "too small"},
		"the same one": {`{"continue_on":"run"}`, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, tc.rule, append(tc.conns, member("run", LocationExternal))...)
			f.models["run"].Answer = llmtest.Script(calls("a"), &llm.Reply{Text: "ok"})
			s := f.run(t, nil)
			_, err := s.Send(t.Context(), piece(strings.Repeat("word ", 200), sensitivity.Person), nil)
			require.NoError(t, err)
			_, err = s.Send(t.Context(), result("a", canary, sensitivity.Rows), nil)
			var refused *RefusedError
			require.ErrorAs(t, err, &refused)
			assert.Contains(t, refused.ContinueOn, tc.why)
			assert.Equal(t, tc.why == "", refused.ContinueOn == "")
			assert.Contains(t, ExplainRefusal(err, true), tc.why)
			for id, m := range f.models {
				assert.Empty(t, m.Find(canary), id)
			}
			assert.Equal(t, []string{"refused sensitive_data"}, f.log.kinds())
			assert.Equal(t, sensitivity.Clean, s.Holds().Class)
			_, err = s.Send(t.Context(), result("a", "nothing", sensitivity.Catalog), nil)
			require.NoError(t, err, "the run is as it was")
		})
	}
	t.Run("a model that cannot take over", func(t *testing.T) {
		f := newFleet(t, continueOnLocal, member("run", LocationExternal))
		plain := &llmtest.Scripted{Replies: []any{&llm.Reply{Text: "ok"}}}
		require.NoError(t, f.svc.AddProvided(Provided{Connection: member("local", LocationLocal), Build: func(Purpose) (llm.ChatModel, error) { return plain, nil }}))
		s := f.run(t, nil)
		_, err := s.Send(t.Context(), piece("Find out.", sensitivity.Person), nil)
		require.NoError(t, err)
		_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
		require.ErrorIs(t, err, ErrSensitiveData)
		assert.Empty(t, plain.Turns)
	})
}

func TestAChatIsToldToMove(t *testing.T) {
	f := newFleet(t, continueOnLocal, member("run", LocationExternal), member("local", LocationLocal))
	f.models["run"].Protocol, f.models["local"].Protocol = "a", "b"
	s := f.run(t, func(o *Opening) { o.Use, o.Scope = UseChat, "scope" })
	_, err := s.Send(t.Context(), piece("Hello.", sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
	var move *MoveError
	require.ErrorAs(t, err, &move)
	assert.Equal(t, "local", move.To.ID)
	assert.Equal(t, "Read customers.email", move.Why)
	assert.NotContains(t, err.Error(), canary)
	f.noCanaryAt(t, "run", "local")
	assert.Equal(t, []string{"switched sensitive_data"}, f.log.kinds())
	assert.Equal(t, "run", s.Connection().ID)
	assert.Equal(t, sensitivity.Clean, s.Holds().Class)

	// The assistant opens the conversation there, and is told when its history cannot be read
	history, err := s.History()
	require.NoError(t, err)
	_, err = f.svc.Open(t.Context(), Opening{Use: UseChat, Run: "run", Scope: "scope", History: history, Holds: sensitivity.Held{Class: sensitivity.Sensitive, Why: "x"}})
	require.ErrorIs(t, err, llm.ErrForeignHistory)
}

func TestThePlanningModelTakesOverOnce(t *testing.T) {
	f := newFleet(t, "", member("run", LocationLocal), member("plan", LocationExternal))
	f.models["run"].Answer = llmtest.Script(calls("a"), &llm.Reply{Text: "I will change it", Calls: calls("write").Calls})
	s := f.run(t, func(o *Opening) { o.Planning = "plan" })
	_, err := s.Send(t.Context(), piece("Tidy up.", sensitivity.Person), nil)
	require.NoError(t, err)
	turn := result("a", "a table", sensitivity.Catalog)
	_, err = s.Send(t.Context(), turn, nil)
	require.NoError(t, err)

	again, err := s.Planning(t.Context())
	require.NoError(t, err)
	require.True(t, again)
	assert.Equal(t, "plan", s.Connection().ID)
	_, err = s.Send(t.Context(), turn, nil)
	require.NoError(t, err)
	got := f.models["plan"].Requests()
	require.Len(t, got, 1)
	require.Len(t, got[0].Past, 1, "the reply that asked for the change is left out")
	assert.Equal(t, "a table", got[0].Turn.Results[0].Content)
	assert.Empty(t, f.models["plan"].Find("I will change it"))
	require.Equal(t, []string{"planning "}, f.log.kinds())
	assert.Equal(t, []any{"run", "plan", SlotPlanning}, []any{f.log[0].From.ID, f.log[0].To.ID, f.log[0].Slot})

	again, err = s.Planning(t.Context())
	require.NoError(t, err)
	assert.False(t, again, "once, and one way")
	assert.Len(t, f.log, 1)
}

func TestTheDefaultPlanningModel(t *testing.T) {
	f := newFleet(t, "", member("run", LocationLocal), member("plan", LocationLocal))
	f.settings.values[SettingsKey] = `{"planning_model_id":"plan"}`
	s := f.run(t, nil)
	again, err := s.Planning(t.Context())
	require.NoError(t, err)
	assert.True(t, again)

	// One that is gone stops no agent, since none of them named it
	f.settings.values[SettingsKey] = `{"planning_model_id":"gone"}`
	s = f.run(t, nil)
	again, err = s.Planning(t.Context())
	require.NoError(t, err)
	assert.False(t, again)
	assert.Contains(t, f.log[len(f.log)-1].Why, "no longer connected")

	_, err = f.svc.Open(t.Context(), Opening{Use: UseChat, Run: "run", Scope: "s", Planning: "plan"})
	require.Error(t, err, "only a run has one")
}

func TestAPlanningModelThatMayNotOrCannotIsNotUsed(t *testing.T) {
	small := member("plan", LocationLocal)
	small.ContextTokens = 8005
	for name, tc := range map[string]struct {
		plan Connection
		why  string
	}{
		"forbidden": {member("plan", LocationExternal), "may not receive"},
		"too small": {small, "too small"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, "", member("run", LocationLocal), tc.plan)
			s := f.run(t, func(o *Opening) { o.Planning = "plan" })
			_, err := s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
			require.NoError(t, err)
			for range 2 {
				again, err := s.Planning(t.Context())
				require.NoError(t, err)
				require.False(t, again)
			}
			require.Equal(t, []string{"sensitive_allowed sensitive_data", "planning "}, f.log.kinds(), "said once")
			assert.Contains(t, f.log[1].Why, tc.why)
			assert.Empty(t, f.log[1].To)
			_, err = s.Send(t.Context(), piece("Go on.", sensitivity.Marmot), nil)
			require.NoError(t, err)
			assert.Empty(t, f.models["plan"].Requests())
		})
	}
}

// What arrives after the planning model took over is held to the rule like anything else, and the run may go back to its first model for it.
func TestSensitiveDataAfterThePlanningSwitch(t *testing.T) {
	f := newFleet(t, `{"continue_on":"run"}`, member("run", LocationLocal), member("plan", LocationExternal))
	s := f.run(t, func(o *Opening) { o.Planning = "plan" })
	_, err := s.Send(t.Context(), piece("Tidy up.", sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Planning(t.Context())
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece("Tidy up.", sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
	require.NoError(t, err)
	f.noCanaryAt(t, "plan")
	assert.NotEmpty(t, f.models["run"].Find(canary))
	assert.Equal(t, []string{"planning ", "switched sensitive_data"}, f.log.kinds())
}

func TestAConnectionAnAgentNamesMustExist(t *testing.T) {
	f := newFleet(t, "", member("run", LocationLocal))
	for slot, change := range map[Slot]func(*Opening){
		SlotRun:      func(o *Opening) { o.Run = "gone" },
		SlotPlanning: func(o *Opening) { o.Planning = "gone" },
		SlotFallback: func(o *Opening) { o.Fallback = "gone" },
	} {
		o := Opening{Use: UseAgent, Run: "run"}
		change(&o)
		_, err := f.svc.Open(t.Context(), o)
		require.ErrorIs(t, err, ErrNotFound)
		var missing *SlotError
		require.ErrorAs(t, err, &missing)
		assert.Equal(t, slot, missing.Slot)
	}
}

func TestTheFallbackTakesOver(t *testing.T) {
	garbled := errors.New("error parsing tool call: " + canary)
	for name, tc := range map[string]struct {
		fail   []any
		reason Reason
		why    string
	}{
		"the server failed":           {[]any{broken(500)}, ReasonProviderError, "status 500"},
		"the key was refused":         {[]any{broken(401)}, ReasonProviderError, "status 401"},
		"it could not be reached":     {[]any{errors.New("dial tcp: " + canary)}, ReasonProviderError, "could not be reached"},
		"too long":                    {[]any{fmt.Errorf("%w: %s", llm.ErrContextOverflow, canary)}, ReasonContextTooSmall, "context window"},
		"stopped for its window":      {[]any{&llm.Reply{Text: "cut", Stop: llm.StopOther, Detail: "model_context_window_exceeded"}}, ReasonContextTooSmall, "context window"},
		"calls nobody can read twice": {[]any{garbled, garbled}, ReasonUnreadableCalls, "could not read"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, "", member("run", LocationLocal), member("spare", LocationExternal), member("plan", LocationLocal))
			f.models["run"].Answer = llmtest.Script(append([]any{calls("a")}, tc.fail...)...)
			s := f.run(t, func(o *Opening) { o.Fallback, o.Planning = "spare", "plan" })
			_, err := s.Send(t.Context(), piece("Find out.", sensitivity.Person), nil)
			require.NoError(t, err)
			turn := result("a", "found", sensitivity.Catalog)
			for range len(tc.fail) - 1 {
				_, err = s.Send(t.Context(), turn, nil)
				require.Error(t, err, "the first is the caller's to send again")
				turn.Text = []Piece{{Text: llm.CallAgain, From: sensitivity.Origin{Kind: sensitivity.Marmot}}}
			}
			reply, err := s.Send(t.Context(), turn, nil)
			require.NoError(t, err)
			assert.Equal(t, "Done.", reply.Text)
			got := f.models["spare"].Requests()
			require.Len(t, got, 1)
			require.Len(t, got[0].Past, 1)
			assert.Equal(t, "found", got[0].Turn.Results[0].Content)
			assert.Empty(t, got[0].Turn.Text, "what was wrong with another model's reply is not this one's to hear")
			require.Equal(t, []string{"fallback " + string(tc.reason)}, f.log.kinds())
			assert.Contains(t, f.log[0].Why, tc.why)
			assert.Equal(t, "spare", f.log[0].To.ID)
			f.noCanaryAt(t, "spare")

			// To the end of the run, whatever else is named
			again, err := s.Planning(t.Context())
			require.NoError(t, err)
			assert.False(t, again)
			assert.Equal(t, "spare", s.Connection().ID)
		})
	}
}

func TestWhatNeverCallsTheFallback(t *testing.T) {
	for name, fail := range map[string]any{
		"a refusal":             &llm.Reply{Text: "I cannot.", Stop: llm.StopRefusal},
		"a rate limit":          &llm.RateLimitError{StatusCode: 429, Err: errors.New("busy")},
		"a time-out":            fmt.Errorf("messages api: %w", context.DeadlineExceeded),
		"a cancelled call":      fmt.Errorf("messages api: %w", context.Canceled),
		"the first of garbled":  errors.New("error parsing tool call"),
		"a stop for no reason":  &llm.Reply{Stop: llm.StopOther, Detail: "pause_turn"},
		"a reply that ran long": &llm.Reply{Stop: llm.StopMaxTokens},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, "", member("run", LocationLocal), member("spare", LocationLocal))
			f.models["run"].Answer = llmtest.Script(fail)
			s := f.run(t, func(o *Opening) { o.Fallback = "spare" })
			reply, err := s.Send(t.Context(), piece("Find out.", sensitivity.Person), nil)
			if want, ok := fail.(*llm.Reply); ok {
				require.NoError(t, err)
				assert.Equal(t, want.Stop, reply.Stop)
			} else {
				require.ErrorIs(t, err, fail.(error)) //nolint:errcheck,forcetypeassert // the map holds nothing else
			}
			assert.Empty(t, f.models["spare"].Requests())
			assert.Empty(t, f.log)
		})
	}
	t.Run("a context that has ended", func(t *testing.T) {
		f := newFleet(t, "", member("run", LocationLocal), member("spare", LocationLocal))
		ctx, cancel := context.WithCancel(t.Context())
		f.models["run"].Answer = func(llmtest.Request) (*llm.Reply, error) { cancel(); return nil, broken(500) }
		s := f.run(t, func(o *Opening) { o.Fallback = "spare" })
		_, err := s.Send(ctx, piece("Find out.", sensitivity.Person), nil)
		require.Error(t, err)
		assert.Empty(t, f.models["spare"].Requests())
	})
	t.Run("a chat and a draft have none", func(t *testing.T) {
		f := newFleet(t, "", member("run", LocationLocal), member("spare", LocationLocal))
		for _, use := range []Use{UseChat, UseDraft} {
			_, err := f.svc.Open(t.Context(), Opening{Use: use, Run: "run", Scope: "s", Fallback: "spare"})
			require.Error(t, err)
		}
	})
}

func TestAFallbackThatMayNotOrFailsTooGivesBothReasons(t *testing.T) {
	small := member("spare", LocationLocal)
	small.ContextTokens = 8005
	for name, tc := range map[string]struct {
		spare  Connection
		answer any
		why    string
	}{
		"forbidden":  {member("spare", LocationExternal), nil, "may not receive"},
		"undeclared": {member("spare", ""), nil, "may not receive"},
		"too small":  {small, nil, "too small"},
		"the same":   {member("run", LocationLocal), nil, "already"},
		"fails too":  {member("spare", LocationLocal), broken(503), "status 503"},
		"seed":       {member("spare", LocationLocal), fmt.Errorf("%w: %w", llm.ErrSeedRefused, broken(400)), "another model began"},
	} {
		t.Run(name, func(t *testing.T) {
			conns := []Connection{member("run", LocationLocal)}
			if tc.spare.ID != "run" {
				conns = append(conns, tc.spare)
			}
			f := newFleet(t, "", conns...)
			f.models[tc.spare.ID].Answer = llmtest.Script(tc.answer)
			f.models["run"].Answer = llmtest.Script(broken(500))
			s := f.run(t, func(o *Opening) { o.Fallback = tc.spare.ID })
			_, err := s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
			var both *FallbackError
			require.ErrorAs(t, err, &both)
			assert.Contains(t, err.Error(), "status 500")
			assert.Contains(t, err.Error(), tc.why)
			assert.NotContains(t, err.Error(), canary, "what a server said may repeat what it was sent")
			require.ErrorIs(t, err, both.First)
			if tc.answer != nil {
				return
			}
			if tc.spare.ID != "run" {
				f.noCanaryAt(t, "spare")
			}
			last := f.log[len(f.log)-1]
			assert.Equal(t, DecisionFallback, last.Kind)
			assert.Empty(t, last.To)
			assert.Contains(t, last.Why, tc.why)
		})
	}
	t.Run("a failure later in the run", func(t *testing.T) {
		f := newFleet(t, "", member("run", LocationLocal), member("spare", LocationLocal))
		f.models["run"].Answer = llmtest.Script(broken(500))
		f.models["spare"].Answer = llmtest.Script(&llm.Reply{Text: "ok"}, broken(503))
		s := f.run(t, func(o *Opening) { o.Fallback = "spare" })
		_, err := s.Send(t.Context(), piece("a", sensitivity.Person), nil)
		require.NoError(t, err)
		_, err = s.Send(t.Context(), piece("b", sensitivity.Person), nil)
		require.ErrorContains(t, err, "status 500")
		require.ErrorContains(t, err, "status 503")
		assert.Len(t, f.models["run"].Requests(), 1, "no way back")
	})
}

func TestARefusedSeedEndsTheSwitch(t *testing.T) {
	f := newFleet(t, continueOnLocal, member("run", LocationExternal), member("local", LocationLocal), member("spare", LocationLocal))
	f.models["local"].Answer = llmtest.Script(fmt.Errorf("%w: status 400", llm.ErrSeedRefused))
	s := f.run(t, func(o *Opening) { o.Fallback = "spare" })
	_, err := s.Send(t.Context(), piece("a", sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
	require.ErrorIs(t, err, llm.ErrSeedRefused)
	assert.Empty(t, f.models["spare"].Requests(), "no third model")
}

func TestTrimmedResultsStayTrimmedOnTheNextModel(t *testing.T) {
	f := newFleet(t, continueOnLocal, member("run", LocationExternal), member("local", LocationLocal))
	f.models["run"].Answer = llmtest.Script(calls("a"), calls("b"))
	s := f.run(t, nil)
	_, err := s.Send(t.Context(), piece("Find out.", sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), result("a", "a long result", sensitivity.Catalog), nil)
	require.NoError(t, err)
	s.TrimResults(func(r llm.PastResult) (string, bool) {
		assert.Equal(t, "look", r.Tool)
		assert.Zero(t, r.Age)
		return "a (cut)", true
	})
	_, err = s.Send(t.Context(), result("b", canary, sensitivity.Rows), nil)
	require.NoError(t, err)
	assert.Empty(t, f.models["local"].Find("a long result"))
	assert.NotEmpty(t, f.models["local"].Find("a (cut)"))
}

func TestWhatDoesNotFitIsNotSent(t *testing.T) {
	small := member("run", LocationLocal)
	small.ContextTokens = 10_000
	f := newFleet(t, "", small, member("spare", LocationLocal))
	s := f.run(t, nil)
	long := strings.Repeat("word ", 8000)
	_, err := s.Send(t.Context(), piece(long, sensitivity.Person), nil)
	require.ErrorIs(t, err, llm.ErrContextOverflow)
	assert.Empty(t, f.models["run"].Requests(), "a server may drop the start of it and answer all the same")
	assert.Equal(t, sensitivity.Clean, s.Holds().Class)

	s = f.run(t, func(o *Opening) { o.Fallback = "spare" })
	_, err = s.Send(t.Context(), piece(long, sensitivity.Person), nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"fallback context_too_small"}, f.log.kinds())
	assert.Len(t, f.models["spare"].Requests(), 1)

	// The assistant keeps its own history within the window
	s = f.run(t, func(o *Opening) { o.Use, o.Scope = UseChat, "scope" })
	_, err = s.Send(t.Context(), piece(long, sensitivity.Person), nil)
	require.NoError(t, err)
}

// The server's own count of what came before is better than an estimate, so a run of long but cheap text goes on.
func TestTheServersCountIsUsedForWhatCameBefore(t *testing.T) {
	small := member("run", LocationLocal)
	small.ContextTokens = 10_000
	f := newFleet(t, "", small)
	f.models["run"].Answer = func(llmtest.Request) (*llm.Reply, error) {
		return &llm.Reply{Text: "ok", Usage: llm.TokenUsage{Input: 3000, Output: 10}}, nil
	}
	s := f.run(t, nil)
	half := strings.Repeat("word ", 4000)
	for range 2 {
		_, err := s.Send(t.Context(), piece(half, sensitivity.Person), nil)
		require.NoError(t, err)
	}
}

// Whatever is sent, in whatever order, with models failing, taking over and changing places and the rule changing under the run, no model is ever sent a piece it may not have at that moment.
func TestNoSequenceOfSwitchesReachesAModelThatMayNotHaveIt(t *testing.T) {
	const seeds = 3000
	seen := map[string]int{}
	for seed := range uint64(seeds) {
		rnd := rand.New(rand.NewPCG(seed, 7)) //nolint:gosec // a repeatable sequence, not a secret
		pick := func(from ...string) string { return from[rnd.IntN(len(from))] }
		allowed, untraced := "", ""
		rule := func() string {
			allowed, untraced = pick("local_private", "local_private", "local", "any", "", "odd"), pick("sensitive", "allowed", "", "odd")
			return fmt.Sprintf(`{"allowed":%q,"untraced":%q,"continue_on":%q}`, allowed, untraced, pick("run", "plan", "spare", "other", "gone", ""))
		}
		locations := map[string]string{}
		conns := []Connection{}
		for _, id := range []string{"run", "plan", "spare", "other"} {
			locations[id] = pick("local", "private", "external", "", "odd")
			c := member(id, Location(locations[id]))
			c.ContextTokens = 8000 + rnd.IntN(3)*500
			conns = append(conns, c)
		}
		f := newFleet(t, rule(), conns...)
		// The rule in the test's own words
		mayHave := func(id string, c sensitivity.Class) bool {
			if c == sensitivity.Clean || allowed == "any" || (c == sensitivity.UntracedText && untraced == "allowed") {
				return true
			}
			return (locations[id] == "local" && allowed != "odd") || (locations[id] == "private" && (allowed == "local_private" || allowed == ""))
		}
		pieces := map[string]sensitivity.Class{}
		for id, m := range f.models {
			m.Answer = func(req llmtest.Request) (*llm.Reply, error) {
				for text, class := range pieces {
					if len(req.Find(text)) > 0 && !mayHave(id, class) {
						t.Fatalf("seed %d: %s at %q was sent %s, which is %s, under allowed=%s untraced=%s", seed, id, locations[id], text, class, allowed, untraced)
					}
				}
				seen["requests "+id]++
				switch rnd.IntN(8) {
				case 0:
					return nil, broken(500)
				case 1:
					return nil, llm.ErrContextOverflow
				case 2:
					return nil, errors.New("error parsing tool call")
				}
				return &llm.Reply{Text: "ok"}, nil
			}
		}
		o := Opening{Use: Use(pick("agent", "agent", "agent", "draft")), Run: "run", Log: &f.log}
		if o.Use == UseAgent {
			o.Planning, o.Fallback = pick("plan", "run", "other", ""), pick("spare", "plan", "other", "")
		}
		s, err := f.svc.Open(t.Context(), o)
		require.NoError(t, err)
		n := 0
		for range 10 {
			switch rnd.IntN(6) {
			case 0:
				_, err := s.Planning(t.Context())
				require.NoError(t, err)
			case 1:
				f.settings.values[SensitiveDataKey] = rule()
			}
			var turn Turn
			for range 1 + rnd.IntN(3) {
				n++
				from := sensitivity.Origin{Kind: sensitivity.Kind(rnd.IntN(9))}
				if from.Kind == sensitivity.Derived {
					from.From = sensitivity.Held{Class: sensitivity.Class(pick("clean", "untraced", "unknown", "sensitive", ""))}
				}
				text := fmt.Sprintf("piece-%d-%d.", seed, n)
				pieces[text] = kindClassifier{}.Classify(t.Context(), from).Class.Known()
				turn.Text = append(turn.Text, Piece{Text: text, From: from})
			}
			if _, err := s.Send(t.Context(), turn, nil); err != nil {
				require.NotContains(t, err.Error(), "piece-")
			}
		}
		for _, k := range f.log.kinds() {
			seen[k]++
		}
		require.NotContains(t, fmt.Sprintf("%+v", f.log), "piece-")
	}
	for _, k := range []string{"requests run", "requests plan", "requests spare", "requests other", "switched sensitive_data", "switched untraced_data", "planning ", "fallback provider_error", "fallback context_too_small", "fallback unreadable_calls", "refused sensitive_data"} {
		require.NotZero(t, seen[k], "the sequences never came to %q", k)
	}
}

// A server that dropped the start of a request counted only what it kept, so its count says nothing of what the next one takes.
func TestACountOfWhatWasCutIsNotBelieved(t *testing.T) {
	small := member("run", LocationLocal)
	small.ContextTokens = 10_000
	f := newFleet(t, "", small)
	f.models["run"].Answer = func(llmtest.Request) (*llm.Reply, error) {
		return &llm.Reply{Text: "ok", CutFrom: 6000, Usage: llm.TokenUsage{Input: 2000, Output: 10}}, nil
	}
	s := f.run(t, nil)
	half := strings.Repeat("word ", 4000)
	_, err := s.Send(t.Context(), piece(half, sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece(half, sensitivity.Person), nil)
	require.ErrorIs(t, err, llm.ErrContextOverflow)
}
