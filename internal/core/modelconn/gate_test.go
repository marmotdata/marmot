package modelconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// memorySettings holds settings as the JSON they are stored as.
type memorySettings struct {
	values map[string]string
	err    error
}

func (m *memorySettings) Get(_ context.Context, key string, dst any) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	raw, ok := m.values[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal([]byte(raw), dst)
}

func (m *memorySettings) Set(context.Context, string, any, string) error {
	return errors.New("not used")
}

// kindClassifier answers from the origin alone: Rows are sensitive, Untraced cannot be traced and the rest is as a clean catalogue would have it.
type kindClassifier struct{}

func (kindClassifier) Classify(_ context.Context, o sensitivity.Origin) sensitivity.Held {
	switch o.Kind {
	case sensitivity.Marmot, sensitivity.Person, sensitivity.Catalog, sensitivity.Knowledge, sensitivity.Record:
		return sensitivity.Held{Class: sensitivity.Clean}
	case sensitivity.Rows:
		return sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read customers.email"}
	case sensitivity.Derived:
		return o.From
	}
	return sensitivity.Held{Class: sensitivity.UntracedText, Why: "Used what a tool returned"}
}

type decisions []Decision

func (d *decisions) Decided(_ context.Context, one Decision) { *d = append(*d, one) }

func (d *decisions) kinds() []string {
	out := []string{}
	for _, one := range *d {
		out = append(out, string(one.Kind)+" "+string(one.Reason))
	}
	return out
}

// rig is a gate over one connection whose model keeps what it was sent.
type rig struct {
	svc      *Service
	model    *llmtest.Scripted
	settings *memorySettings
	log      decisions
}

func newRig(t *testing.T, l Location, rule string) *rig {
	t.Helper()
	r := &rig{settings: &memorySettings{values: map[string]string{}}, model: &llmtest.Scripted{}}
	if rule != "" {
		r.settings.values[SensitiveDataKey] = rule
	}
	for range 100 {
		r.model.Replies = append(r.model.Replies, &llm.Reply{Text: "ok"})
	}
	r.svc = NewService(nil, r.settings, nil)
	r.svc.SetClassifier(kindClassifier{})
	require.NoError(t, r.svc.AddProvided(Provided{
		Connection: Connection{ID: "model", Name: "Claude Haiku", Location: l},
		Build:      func(Purpose) (llm.ChatModel, error) { return r.model, nil },
	}))
	return r
}

func (r *rig) open(t *testing.T, change func(*Opening)) (Session, error) {
	t.Helper()
	o := Opening{Use: UseChat, Run: "model", Scope: "scope", Log: &r.log, System: []Piece{{Text: "You are Marmot.", From: sensitivity.Origin{Kind: sensitivity.Marmot}}}}
	if change != nil {
		change(&o)
	}
	return r.svc.Open(t.Context(), o)
}

// received is everything the model was sent, as one string.
func (r *rig) received() string {
	raw, _ := json.Marshal([]any{r.model.System, r.model.Tools, r.model.Turns, r.model.Opened})
	return string(raw)
}

func piece(text string, k sensitivity.Kind) Turn {
	return Turn{Text: []Piece{{Text: text, From: sensitivity.Origin{Kind: k}}}}
}

const canary = "canary-7f3a"

func requireRefused(t *testing.T, r *rig, err error) *RefusedError {
	t.Helper()
	var refused *RefusedError
	require.ErrorAs(t, err, &refused)
	require.ErrorIs(t, err, ErrSensitiveData)
	require.NotContains(t, r.received(), canary)
	require.NotContains(t, err.Error(), canary)
	require.NotContains(t, fmt.Sprintf("%+v", r.log), canary)
	return refused
}

func TestTheGateFailsClosed(t *testing.T) {
	t.Run("a piece with no origin", func(t *testing.T) {
		r := newRig(t, LocationExternal, "")
		s, err := r.open(t, nil)
		require.NoError(t, err)
		_, err = s.Send(t.Context(), Turn{Text: []Piece{{Text: canary}}}, nil)
		require.Equal(t, ReasonUntraced, requireRefused(t, r, err).Reason)
	})
	t.Run("a result with no origin", func(t *testing.T) {
		r := newRig(t, LocationExternal, "")
		s, err := r.open(t, nil)
		require.NoError(t, err)
		_, err = s.Send(t.Context(), Turn{Results: []Result{{ToolResult: llm.ToolResult{CallID: "c1", Content: canary}}}}, nil)
		_ = requireRefused(t, r, err)
	})
	t.Run("a system prompt with an unlabelled piece", func(t *testing.T) {
		r := newRig(t, LocationExternal, "")
		_, err := r.open(t, func(o *Opening) { o.System = append(o.System, Piece{Text: canary}) })
		_ = requireRefused(t, r, err)
	})
	t.Run("a location nobody declared", func(t *testing.T) {
		for _, l := range []Location{"", "Local", "somewhere"} {
			r := newRig(t, l, "")
			s, err := r.open(t, nil)
			require.NoError(t, err)
			_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
			_ = requireRefused(t, r, err)
		}
	})
	t.Run("a stored history nobody vouches for", func(t *testing.T) {
		for _, held := range []sensitivity.Held{{}, {Class: "unknown"}, {Class: "fine"}} {
			r := newRig(t, LocationExternal, "")
			_, err := r.open(t, func(o *Opening) { o.History, o.Holds = json.RawMessage(`["`+canary+`"]`), held })
			require.NotEmpty(t, requireRefused(t, r, err).Why)
		}
	})
	t.Run("no classifier", func(t *testing.T) {
		r := newRig(t, LocationExternal, `{"allowed":"local_private","untraced":"allowed"}`)
		r.svc.SetClassifier(nil)
		_, err := r.open(t, nil)
		_ = requireRefused(t, r, err)
	})
	t.Run("a setting that cannot be read", func(t *testing.T) {
		r := newRig(t, LocationLocal, "")
		s, err := r.open(t, nil)
		require.NoError(t, err)
		r.settings.err = errors.New("connection lost")
		_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
		require.Error(t, err)
		require.NotContains(t, r.received(), canary)
		_, err = r.open(t, nil)
		require.Error(t, err)
	})
	t.Run("a setting with values nobody knows", func(t *testing.T) {
		r := newRig(t, LocationLocal, `{"allowed":"everywhere","untraced":"maybe"}`)
		s, err := r.open(t, nil)
		require.NoError(t, err)
		_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
		_ = requireRefused(t, r, err)
		_, err = s.Send(t.Context(), piece(canary, sensitivity.Untraced), nil)
		_ = requireRefused(t, r, err)
	})
	t.Run("a use nobody knows", func(t *testing.T) {
		_, err := newRig(t, LocationLocal, "").open(t, func(o *Opening) { o.Use = "other" })
		require.Error(t, err)
	})
	t.Run("a budget that would not be enforced", func(t *testing.T) {
		budget := 5.0
		_, err := newRig(t, LocationLocal, "").open(t, func(o *Opening) { o.BudgetUSD = &budget })
		require.Error(t, err)
	})
	t.Run("a cancelled context", func(t *testing.T) {
		r := newRig(t, LocationLocal, "")
		s, err := r.open(t, nil)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = s.Send(ctx, piece(canary, sensitivity.Rows), nil)
		require.ErrorIs(t, err, context.Canceled)
		require.NotContains(t, r.received(), canary)
	})
	t.Run("a closed session", func(t *testing.T) {
		r := newRig(t, LocationLocal, "")
		s, err := r.open(t, nil)
		require.NoError(t, err)
		s.Close(t.Context())
		_, err = s.Send(t.Context(), piece(canary, sensitivity.Marmot), nil)
		require.Error(t, err)
		require.NotContains(t, r.received(), canary)
	})
}

// The expected answers are written out here rather than worked out from Permits.
func TestEveryKindLocationAndSetting(t *testing.T) {
	type origin struct {
		name  string
		from  sensitivity.Origin
		class sensitivity.Class
	}
	origins := []origin{
		{"untraced", sensitivity.Origin{}, sensitivity.UntracedText},
		{"marmot", sensitivity.Origin{Kind: sensitivity.Marmot}, sensitivity.Clean},
		{"person", sensitivity.Origin{Kind: sensitivity.Person}, sensitivity.Clean},
		{"catalog", sensitivity.Origin{Kind: sensitivity.Catalog}, sensitivity.Clean},
		{"rows", sensitivity.Origin{Kind: sensitivity.Rows}, sensitivity.Sensitive},
		{"knowledge", sensitivity.Origin{Kind: sensitivity.Knowledge}, sensitivity.Clean},
		{"record", sensitivity.Origin{Kind: sensitivity.Record}, sensitivity.Clean},
		{"derived from clean", sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Clean}}, sensitivity.Clean},
		{"derived from sensitive", sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read customers.email"}}, sensitivity.Sensitive},
		{"derived from untraced", sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.UntracedText}}, sensitivity.UntracedText},
		{"derived from nothing said", sensitivity.Origin{Kind: sensitivity.Derived}, sensitivity.Unknown},
		{"a kind nobody knows", sensitivity.Origin{Kind: 99}, sensitivity.UntracedText},
	}
	// sensitive lists the locations sensitive data may go to under each allowed value
	sensitive := map[string][]Location{
		"":                  {LocationLocal, LocationPrivate},
		AllowedLocalPrivate: {LocationLocal, LocationPrivate},
		AllowedLocal:        {LocationLocal},
		AllowedAny:          {LocationLocal, LocationPrivate, LocationExternal, ""},
		"nonsense":          {},
	}
	for allowed, where := range sensitive {
		for _, untraced := range []string{"", UntracedSensitive, UntracedAllowed, "nonsense"} {
			for _, l := range []Location{LocationLocal, LocationPrivate, LocationExternal, ""} {
				for _, o := range origins {
					t.Run(fmt.Sprintf("allowed=%s untraced=%s at=%s %s", allowed, untraced, l, o.name), func(t *testing.T) {
						r := newRig(t, l, fmt.Sprintf(`{"allowed":%q,"untraced":%q}`, allowed, untraced))
						s, err := r.open(t, nil)
						require.NoError(t, err)
						want := o.class == sensitivity.Clean || (o.class == sensitivity.UntracedText && untraced == UntracedAllowed)
						for _, w := range where {
							want = want || w == l
						}
						_, err = s.Send(t.Context(), Turn{Text: []Piece{{Text: canary, From: o.from}}}, nil)
						if !want {
							_ = requireRefused(t, r, err)
							assert.Equal(t, sensitivity.Clean, s.Holds().Class, "a refused turn is not part of the context")
							require.Len(t, r.log, 1)
							assert.Equal(t, DecisionRefused, r.log[0].Kind)
							assert.Empty(t, r.log[0].To)
							return
						}
						require.NoError(t, err)
						assert.Contains(t, r.received(), canary)
						assert.Equal(t, o.class, s.Holds().Class)
						if o.class == sensitivity.Clean {
							assert.Empty(t, r.log)
						} else {
							require.Len(t, r.log, 1)
							assert.Equal(t, DecisionAllowed, r.log[0].Kind)
						}
					})
				}
			}
		}
	}
}

func TestOnePieceDecidesForTheWholeTurn(t *testing.T) {
	r := newRig(t, LocationExternal, "")
	s, err := r.open(t, nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), Turn{
		Text:    []Piece{{Text: "clean", From: sensitivity.Origin{Kind: sensitivity.Marmot}}, {Text: "also clean", From: sensitivity.Origin{Kind: sensitivity.Person}}},
		Results: []Result{{ToolResult: llm.ToolResult{CallID: "c1", Content: "clean"}, From: sensitivity.Origin{Kind: sensitivity.Catalog}}, {ToolResult: llm.ToolResult{CallID: "c2", Content: canary}, From: sensitivity.Origin{Kind: sensitivity.Rows}}},
	}, nil)
	refused := requireRefused(t, r, err)
	assert.Equal(t, "Read customers.email", refused.Why)
	assert.Equal(t, ReasonSensitive, refused.Reason)
	assert.Empty(t, r.model.Turns, "nothing of the turn was sent")
	// The context is as it was, so it goes on
	_, err = s.Send(t.Context(), piece("next", sensitivity.Person), nil)
	require.NoError(t, err)
}

func TestTextIsJoinedAndStreamed(t *testing.T) {
	r := newRig(t, LocationLocal, "")
	s, err := r.open(t, nil)
	require.NoError(t, err)
	var streamed string
	reply, err := s.Send(t.Context(), Turn{Text: []Piece{{Text: "a ", From: sensitivity.Origin{Kind: sensitivity.Marmot}}, {Text: "b", From: sensitivity.Origin{Kind: sensitivity.Person}}}}, func(p string) { streamed += p })
	require.NoError(t, err)
	assert.Equal(t, "ok", reply.Text)
	assert.Equal(t, "ok", streamed)
	assert.Equal(t, "a b", r.model.Turns[0].Text)
	assert.Equal(t, "You are Marmot.", r.model.System)
}

func TestSensitiveDataStaysWithItsContext(t *testing.T) {
	r := newRig(t, LocationLocal, "")
	s, err := r.open(t, nil)
	require.NoError(t, err)
	for _, k := range []sensitivity.Kind{sensitivity.Person, sensitivity.Untraced, sensitivity.Rows, sensitivity.Rows, sensitivity.Person} {
		_, err = s.Send(t.Context(), piece("x", k), nil)
		require.NoError(t, err)
	}
	assert.Equal(t, sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read customers.email"}, s.Holds())
	assert.Equal(t, []string{"sensitive_allowed untraced_data", "sensitive_allowed sensitive_data"}, r.log.kinds(), "each is logged the first time only")

	// What it held is handed back when it goes on, on a model that may not have it
	history, err := s.History()
	require.NoError(t, err)
	out := newRig(t, LocationExternal, "")
	_, err = out.open(t, func(o *Opening) { o.History, o.Holds = history, s.Holds() })
	assert.Equal(t, "Read customers.email", requireRefused(t, out, err).Why)

	// A context recorded as clean goes on anywhere
	_, err = out.open(t, func(o *Opening) { o.History, o.Holds = history, sensitivity.Held{Class: sensitivity.Clean} })
	require.NoError(t, err)
}

func TestARuleTightenedDuringARunAppliesToItsNextCall(t *testing.T) {
	r := newRig(t, LocationExternal, `{"allowed":"any","untraced":"allowed"}`)
	s, err := r.open(t, nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece("untraced", sensitivity.Untraced), nil)
	require.NoError(t, err)
	assert.Equal(t, sensitivity.UntracedText, s.Holds().Class, "what it holds is kept although the rule let it through")
	delete(r.settings.values, SensitiveDataKey)
	_, err = s.Send(t.Context(), piece("hello", sensitivity.Person), nil)
	_ = requireRefused(t, r, err)
}

func (r *rig) declare(l Location) { r.svc.provided[0].Connection.Location = l }

func TestALocationChangedDuringARunAppliesToItsNextCall(t *testing.T) {
	r := newRig(t, LocationLocal, "")
	s, err := r.open(t, nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece("rows", sensitivity.Rows), nil)
	require.NoError(t, err)

	r.declare(LocationExternal)
	_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
	assert.Equal(t, LocationExternal, requireRefused(t, r, err).Connection.Location)

	// Declared local again, perhaps for another address: this session still has the model it was opened with
	r.declare(LocationLocal)
	_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
	_ = requireRefused(t, r, err)
	s, err = r.open(t, nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece("rows", sensitivity.Rows), nil)
	require.NoError(t, err)
}

func TestADeletedConnectionIsSentNothingMore(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"m","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	svc := newService(t, false)
	svc.SetClassifier(kindClassifier{})
	in := ollamaInput("Local")
	in.BaseURL = srv.URL
	c, err := svc.Create(t.Context(), in, "tester")
	require.NoError(t, err)
	s, err := svc.Open(t.Context(), Opening{Use: UseAgent, Run: c.ID})
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece("hello", sensitivity.Person), nil)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.NoError(t, svc.Delete(t.Context(), c.ID, "tester"))
	_, err = s.Send(t.Context(), piece("hello", sensitivity.Person), nil)
	require.ErrorIs(t, err, ErrNotFound)
	require.Equal(t, 1, calls)
}

func TestAnUnrecordedHistoryIsNotUntracedText(t *testing.T) {
	history := func(o *Opening) { o.History = json.RawMessage(`["` + canary + `"]`) }
	for _, tc := range []struct {
		l    Location
		rule string
		sent bool
	}{
		{LocationExternal, `{"allowed":"local_private","untraced":"allowed"}`, false},
		{LocationPrivate, `{"allowed":"local","untraced":"allowed"}`, false},
		{LocationPrivate, "", true},
		{LocationLocal, `{"allowed":"local"}`, true},
		{LocationExternal, `{"allowed":"any"}`, true},
	} {
		r := newRig(t, tc.l, tc.rule)
		_, err := r.open(t, history)
		if tc.sent {
			require.NoError(t, err)
			continue
		}
		refused := requireRefused(t, r, err)
		assert.Equal(t, ReasonUnrecorded, refused.Reason)
		for _, manages := range []bool{true, false} {
			assert.Contains(t, ExplainRefusal(err, manages), "start a new conversation")
		}
	}

	// In a context whose own state is known, a new conversation would not help
	r := newRig(t, LocationExternal, "")
	s, err := r.open(t, nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece(canary, sensitivity.Derived), nil)
	assert.Equal(t, ReasonSensitive, requireRefused(t, r, err).Reason)
}

// tableLookup is a catalogue with one table, tagged as personal data.
type tableLookup struct{ err error }

func (l tableLookup) Asset(_ context.Context, mrn string) (*sensitivity.Asset, error) {
	return &sensitivity.Asset{MRN: mrn, Name: "leads", Tags: []string{"PII"}}, l.err
}

func TestTheGateWithTheRealClassifier(t *testing.T) {
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "warehouse", Statement: "SELECT id FROM leads WHERE name = '" + canary + "'", Columns: []string{"id"}, MRNs: []string{"mrn://table/postgresql/leads"}}
	for why, l := range map[string]tableLookup{
		"Read leads, tagged PII": {},
		"Marmot could not read its catalog to check mrn://table/postgresql/leads": {err: errors.New("connection lost")},
	} {
		// Text that cannot be traced is allowed, which must not let either of these through
		r := newRig(t, LocationExternal, `{"untraced":"allowed"}`)
		r.svc.SetClassifier(sensitivity.NewClassifier(l))
		s, err := r.open(t, nil)
		require.NoError(t, err)
		_, err = s.Send(t.Context(), Turn{Results: []Result{{ToolResult: llm.ToolResult{CallID: "c1", Content: canary}, From: from}}}, nil)
		assert.Equal(t, why, requireRefused(t, r, err).Why)
	}
}

func TestAFailedCallStillCountsAsSent(t *testing.T) {
	r := newRig(t, LocationLocal, "")
	r.model.Replies = []any{errors.New("the server hung up")}
	s, err := r.open(t, nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), piece("x", sensitivity.Rows), nil)
	require.Error(t, err)
	assert.Equal(t, sensitivity.Sensitive, s.Holds().Class)
}

func TestTheUpgradeRuleRefusesNothing(t *testing.T) {
	r := newRig(t, "", `{"allowed":"any","chosen":false}`)
	s, err := r.open(t, func(o *Opening) { o.History = json.RawMessage(`[]`) })
	require.NoError(t, err)
	for _, k := range []sensitivity.Kind{sensitivity.Rows, sensitivity.Untraced} {
		_, err = s.Send(t.Context(), piece("x", k), nil)
		require.NoError(t, err)
	}
}

func TestExplainRefusal(t *testing.T) {
	err := fmt.Errorf("turn: %w", &RefusedError{Why: "Read customers.email", Reason: ReasonSensitive, Connection: Connection{Name: "Claude Haiku", Location: LocationExternal, BaseURL: "https://models.example.com"}})
	manager, member := ExplainRefusal(err, true), ExplainRefusal(err, false)
	assert.True(t, strings.HasPrefix(manager, "Marmot did not send this to Claude Haiku, which runs outside your network. Read customers.email."), manager)
	assert.Contains(t, manager, "Settings > Models")
	assert.NotContains(t, member, "Settings")
	assert.Contains(t, member, "Ask an administrator")
	assert.NotContains(t, member+err.Error(), "models.example.com")
	untraced := ExplainRefusal(&RefusedError{Why: "Used what a tool returned", Reason: ReasonUntraced}, true)
	assert.Contains(t, untraced, "no location set")
	assert.Contains(t, untraced, "cannot be traced")
	asked := ExplainRefusal(&RefusedError{Why: "Used what a tool returned", Reason: ReasonUntraced, Connection: Connection{Name: "Claude"}}, false)
	assert.Equal(t, "Marmot did not send this to Claude, which may run outside your network. Used what a tool returned. Marmot cannot tell whether that is personal or confidential, so it does not send it there. Ask an administrator of Marmot to let this model read personal and confidential data, or to connect one that may.", asked)
	assert.Empty(t, ExplainRefusal(errors.New("other"), true))
}

// Whatever is sent in whatever order, over however many sessions of one context, a model never holds a piece it may not have, and what it may have always arrives.
func TestNoSequenceReachesAModelThatMayNotHaveIt(t *testing.T) {
	const seeds = 2000
	refusals, sends := 0, 0
	for seed := range uint64(seeds) {
		rnd := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a repeatable sequence, not a secret
		pick := func(from ...string) string { return from[rnd.IntN(len(from))] }
		location := Location(pick("local", "private", "external", "", "odd"))
		allowed, untraced := pick("local_private", "local", "any", "", "odd"), pick("sensitive", "allowed", "", "odd")
		// The rule in the test's own words, so a mistake in the gate is not repeated here
		mayHave := func(c sensitivity.Class) bool {
			if c == sensitivity.Clean || allowed == "any" || (c == sensitivity.UntracedText && untraced == "allowed") {
				return true
			}
			return (location == "local" && allowed != "odd") || (location == "private" && (allowed == "local_private" || allowed == ""))
		}
		r := newRig(t, location, fmt.Sprintf(`{"allowed":%q,"untraced":%q}`, allowed, untraced))
		s, err := r.open(t, nil)
		require.NoError(t, err)
		n := 0
		forbidden, expected := []string{}, []string{}
		for range 12 {
			if rnd.IntN(5) == 0 {
				// The context is stored and picked up again
				history, err := s.History()
				require.NoError(t, err)
				holds := s.Holds()
				s, err = r.open(t, func(o *Opening) { o.History, o.Holds = history, holds })
				require.NoError(t, err, "seed %d: what was sent once may be sent again", seed)
			}
			var turn Turn
			var texts []string
			ok := true
			for range 1 + rnd.IntN(4) {
				n++
				text := fmt.Sprintf("piece-%d-%d.", seed, n)
				texts = append(texts, text)
				from := sensitivity.Origin{Kind: sensitivity.Kind(rnd.IntN(10))}
				if from.Kind == sensitivity.Derived {
					from.From = sensitivity.Held{Class: sensitivity.Class(pick("clean", "untraced", "unknown", "sensitive", "", "odd"))}
				}
				ok = ok && mayHave(kindClassifier{}.Classify(t.Context(), from).Class.Known())
				if rnd.IntN(2) == 0 {
					turn.Text = append(turn.Text, Piece{Text: text, From: from})
				} else {
					turn.Results = append(turn.Results, Result{ToolResult: llm.ToolResult{CallID: text, Content: text}, From: from})
				}
			}
			_, err := s.Send(t.Context(), turn, nil)
			if ok {
				sends++
				require.NoError(t, err, "seed %d", seed)
				expected = append(expected, texts...)
				continue
			}
			refusals++
			require.ErrorIs(t, err, ErrSensitiveData, "seed %d", seed)
			require.NotContains(t, err.Error(), "piece-")
			forbidden = append(forbidden, texts...)
		}
		got := r.received()
		for _, text := range forbidden {
			require.NotContains(t, got, text, "seed %d", seed)
		}
		for _, text := range expected {
			require.Contains(t, got, text, "seed %d", seed)
		}
		require.NotContains(t, fmt.Sprintf("%+v", r.log), "piece-")
	}
	require.NotZero(t, refusals)
	require.NotZero(t, sends)
}
