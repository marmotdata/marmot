//go:build linux

package localrunner

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
)

const stsAudience = "sts.amazonaws.com"

// mints is an issuer that keeps what it was asked for.
type mints struct {
	mu     sync.Mutex
	claims []workloadidentity.Claims
	tokens []string
}

func (m *mints) Mint(_ context.Context, c workloadidentity.Claims) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	token := "eyJhbGciOiJSUzI1NiJ9." + hex.EncodeToString([]byte(uuid.NewString())) + ".c2lnbmF0dXJl"
	m.claims, m.tokens = append(m.claims, c), append(m.tokens, token)
	return token, nil
}

func (m *mints) PipelineSubject(name, _ string) string { return "pipeline:" + name }

func (m *mints) all() ([]workloadidentity.Claims, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]workloadidentity.Claims{}, m.claims...), append([]string{}, m.tokens...)
}

func (m *mints) count() int { claims, _ := m.all(); return len(claims) }

// signingIn is a pipeline that signs in with Marmot's identity, whose plugin writes the tokens it is given to the file returned.
func (r *rig) signingIn(name string, more map[string]any) (*runs.Schedule, string) {
	r.t.Helper()
	file := r.state + "-tokens"
	config := map[string]any{"state_file": r.state, "audience": stsAudience, "token_file": file}
	for k, v := range more {
		config[k] = v
	}
	s, err := r.schedules.CreateSchedule(r.ctx, name, "faketools", config, "0 3 * * *", true, false, false, nil)
	require.NoError(r.t, err)
	return s, file
}

func tokensIn(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file) //nolint:gosec // G304: the test's own directory
	require.NoError(t, err)
	return strings.Fields(string(data))
}

func TestEachCallSignsInWithATokenOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	issuer := &mints{}
	r.identity = issuer
	s, file := r.signingIn("p", nil)
	stored := r.pipeline("stored")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	r.turnOn(runner, stored)
	r.healthy(runner)
	for id, want := range map[string][2]string{s.ID: {"pipeline:p", s.PluginID}, stored.ID: {}} {
		subject, pluginID, err := runner.SignsInAs(r.ctx, id)
		require.NoError(t, err)
		assert.Equal(t, want, [2]string{subject, pluginID})
	}
	require.Zero(t, issuer.count(), "nothing is minted before a call")

	_, err := r.plan(runner, "stored")
	require.NoError(t, err)
	require.Zero(t, issuer.count(), "a stored credential needs no token")

	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() { _, err := r.plan(runner, "p"); assert.NoError(t, err) })
	}
	wg.Wait()
	require.NoError(t, r.execute(runner, r.approved(runner, r.call("p", 3, "a"), time.Now(), "bob")))
	claims, tokens := issuer.all()
	require.Len(t, claims, 7)
	for _, c := range claims {
		assert.Equal(t, workloadidentity.Claims{Kind: workloadidentity.KindPipeline, Pipeline: "p", PipelineID: s.ID, Operation: workloadidentity.OperationTool, Audience: stsAudience, Actor: "user:alice"}, c)
	}
	assert.ElementsMatch(t, tokens, tokensIn(t, file))

	// What the policy refuses is given no token.
	refused := r.call("p", 3, "b")
	refused.Binding, err = runner.Binding(r.ctx, s.ID)
	require.NoError(t, err)
	require.ErrorContains(t, r.execute(runner, refused), "refused")
	require.Equal(t, 7, issuer.count())

	pid := runner.childPID()
	r.killAnd(runner, func(string) {})
	require.NotEqual(t, pid, runner.childPID())
	_, err = r.plan(runner, "p")
	require.NoError(t, err)

	pid = runner.childPID()
	r.rename(s, "renamed")
	runner.sup.poke()
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 40*time.Second, 20*time.Millisecond)
	_, err = r.plan(runner, "renamed")
	require.NoError(t, err)
	claims, _ = issuer.all()
	assert.Equal(t, "renamed", claims[len(claims)-1].Pipeline)
	assert.Equal(t, s.ID, claims[len(claims)-1].PipelineID)
}

func TestATokenShowsNowhere(t *testing.T) {
	logs := captureLogs(t)
	r := newRig(t)
	issuer := &mints{}
	r.identity = issuer
	s, _ := r.signingIn("p", map[string]any{"say": map[string]any{"plan": " as {token}", "error": "401 for Bearer {token}", "log": "calling with {token}"}})
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	r.healthy(runner)
	plan, err := r.plan(runner, "p")
	require.NoError(t, err)
	assert.Equal(t, "set to 3 as [redacted]", plan.Summary)
	svc, _, who := r.actions(runner)
	p := r.ask(svc, "p", "set_count", map[string]any{"count": 3})
	p, err = svc.Approve(r.ctx, who, p.ID, p.Version, "")
	require.NoError(t, err)
	assert.Contains(t, p.Error, "401 for Bearer [redacted]")

	var row, events string
	require.NoError(t, r.db.QueryRow(r.ctx, `SELECT to_jsonb(p)::text FROM task_action_proposals p WHERE id = $1`, p.ID).Scan(&row))
	require.NoError(t, r.db.QueryRow(r.ctx, `SELECT string_agg(body, ' ') FROM task_action_events`).Scan(&events))
	audit, err := os.ReadFile(filepath.Join(runner.auditDir(), runner.auditFile))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return strings.Count(logs.String(), "calling with [redacted]") >= 3 }, 5*time.Second, 20*time.Millisecond, "the plugin's standard error is in the server's log")
	for what, text := range map[string]string{"the change": row, "the action log": events, "the audit file": string(audit), "the server's log": logs.String(), "the receipt": string(p.ExecuteReceipt)} {
		assert.NotContains(t, text, "eyJ", what)
	}
	_, tokens := issuer.all()
	require.Len(t, tokens, 3)
	assert.Contains(t, string(audit), "[redacted]")
}

// asking is a call held up in the plugin, with what its runner asks for tokens with.
type asking struct {
	nonce []byte
	frame *frame
	free  func()
	done  chan error
}

func (r *rig) heldCall(runner *Runner, s *runs.Schedule, frames *frames, hold string) *asking {
	r.t.Helper()
	require.NoError(r.t, os.WriteFile(hold, nil, 0o600))
	_ = os.Remove(hold + ".reached")
	id := uuid.NewString()
	call := r.approved(runner, r.call(s.Name, 4, id), time.Now(), "bob")
	a := &asking{frame: frames.last(), done: make(chan error, 1), free: sync.OnceFunc(func() { _ = os.Remove(hold) })}
	r.t.Cleanup(a.free)
	go func() {
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		defer cancel()
		_, _, err := runner.Hub().ExecuteTool(ctx, call)
		a.done <- err
	}()
	require.Eventually(r.t, func() bool { _, err := os.Stat(hold + ".reached"); return err == nil }, 10*time.Second, 10*time.Millisecond)
	entries := r.audited(runner, id)
	require.NotEmpty(r.t, entries)
	nonce, err := hex.DecodeString(entries[0].Nonce)
	require.NoError(r.t, err)
	a.nonce = nonce
	return a
}

func (a *asking) ask(ctx context.Context, audience string) error {
	_, err := mintWith(a.frame.IdentityURL, a.frame.EnrolCertSHA256, a.frame.APIKey)(ctx, a.nonce, audience)
	return err
}

// frames keeps what each child was told.
type frames struct {
	mu  sync.Mutex
	all []*frame
}

func (f *frames) last() *frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.all[len(f.all)-1]
}

func (f *frames) watch(runner *Runner) {
	runner.sup.mu.Lock()
	defer runner.sup.mu.Unlock()
	start := runner.sup.start
	runner.sup.start = func(fr *frame, onReport func(report)) (child, error) {
		f.mu.Lock()
		f.all = append(f.all, fr)
		f.mu.Unlock()
		return start(fr, onReport)
	}
}

func TestATokenIsGivenOnlyForACallInFlight(t *testing.T) {
	t.Parallel()
	const refused = "Marmot answered 403: no identity token for this call"
	r := newRig(t)
	issuer := &mints{}
	r.identity = issuer
	hold := r.state + "-hold"
	s, _ := r.signingIn("p", map[string]any{"hold_file": hold})
	runner := r.server("one", time.Millisecond)
	seen := &frames{}
	seen.watch(runner)
	r.turnOn(runner, s)
	r.healthy(runner)

	a := r.heldCall(runner, s, seen, hold)
	require.Equal(t, 1, issuer.count())
	url, sum, key := a.frame.IdentityURL, a.frame.EnrolCertSHA256, a.frame.APIKey
	for name, wrong := range map[string]string{"none": "", "made up": "marmot_not-a-key"} {
		_, err := mintWith(url, sum, wrong)(r.ctx, a.nonce, stsAudience)
		require.ErrorContains(t, err, "Marmot answered 401", name)
	}
	_, err := mintWith(url, sum, key)(r.ctx, []byte("never sent"), stsAudience)
	require.ErrorContains(t, err, refused)
	_, err = mintWith(url, sum, key)(r.ctx, a.nonce, strings.Repeat("x", 8<<10))
	require.ErrorContains(t, err, "Marmot answered 400")
	require.ErrorContains(t, a.ask(r.ctx, "https://elsewhere.example"), refused)
	require.Equal(t, 1, issuer.count())
	// The plugin's own ask and the one for elsewhere count too.
	require.NoError(t, a.ask(r.ctx, stsAudience))
	require.NoError(t, a.ask(r.ctx, stsAudience))
	require.ErrorContains(t, a.ask(r.ctx, stsAudience), refused, "a fifth")
	require.Equal(t, 3, issuer.count())
	a.free()
	require.NoError(t, <-a.done)
	require.Eventually(t, func() bool { return strings.Contains(fmt.Sprint(a.ask(r.ctx, stsAudience)), "403") }, 5*time.Second, 20*time.Millisecond, "once it is answered")

	// Whatever became of the pipeline since the call was sent.
	for name, change := range map[string]string{
		"other settings": `UPDATE ingestion_schedules SET config = config || '{"note": "elsewhere"}' WHERE id = $1`,
		"another name":   `UPDATE ingestion_schedules SET name = name || ' renamed' WHERE id = $1`,
		"switched off":   `UPDATE pipeline_tools SET tools = '{other}' WHERE schedule_id = $1`,
	} {
		r := newRig(t)
		r.identity = issuer
		hold := r.state + "-hold"
		s, _ := r.signingIn("p", map[string]any{"hold_file": hold})
		runner := r.server("one", time.Millisecond)
		seen := &frames{}
		seen.watch(runner)
		r.turnOn(runner, s)
		r.healthy(runner)
		a := r.heldCall(runner, s, seen, hold)
		before := issuer.count()
		_, err := r.db.Exec(r.ctx, change, s.ID)
		require.NoError(t, err, name)
		require.ErrorContains(t, a.ask(r.ctx, stsAudience), refused, name)
		require.Equal(t, before, issuer.count(), name)
		a.free()
		require.NoError(t, <-a.done, name)
		runner.Stop()
	}
}

func TestNoTokenWhileAgentsAreStoppedNorWithAnOldKey(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	issuer := &mints{}
	r.identity = issuer
	hold := r.state + "-hold"
	s, _ := r.signingIn("p", map[string]any{"hold_file": hold})
	runner := r.server("one", time.Millisecond)
	seen := &frames{}
	seen.watch(runner)
	r.turnOn(runner, s)
	r.healthy(runner)
	a := r.heldCall(runner, s, seen, hold)
	r.held.Store(true)
	require.ErrorContains(t, a.ask(r.ctx, stsAudience), "403")
	r.held.Store(false)
	require.NoError(t, a.ask(r.ctx, stsAudience))
	require.Equal(t, 2, issuer.count())

	r.killAnd(runner, func(string) {})
	require.Error(t, <-a.done, "it ended with its runner")
	require.ErrorContains(t, a.ask(r.ctx, stsAudience), "401")
	a.frame = seen.last()
	require.ErrorContains(t, a.ask(r.ctx, stsAudience), "403", "the new runner cannot ask for the old one's call")
	require.Equal(t, 2, issuer.count())
}

func TestAnIdentityPipelineSaysWhatItLacks(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s, _ := r.signingIn("p", nil)
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	problem := func(text string) {
		t.Helper()
		require.Eventually(t, func() bool {
			problems := runner.State().Problems
			return len(problems) == 1 && strings.Contains(problems[0].Message, text)
		}, 15*time.Second, 50*time.Millisecond, "want %q", text)
	}
	problem("set server.root_url")
	_, err := runner.Binding(r.ctx, s.ID)
	require.ErrorIs(t, err, pipelinetools.ErrNotEligible, "whoever asks for a change is told too")

	// An event switched on while the pipeline had a stored credential.
	issuer := &mints{}
	r.identity = issuer
	two := r.server("two", time.Millisecond)
	runner.Stop()
	_, err = r.db.Exec(r.ctx, `UPDATE pipeline_tools SET triggers = '{"file_added": {}}'`)
	require.NoError(t, err)
	runner = two
	runner.sup.poke()
	problem("events cannot be switched on for this pipeline")
	require.Zero(t, issuer.count())
	require.Zero(t, runner.childPID())
}

func TestMintedTokensAreKnownWhileTheyWork(t *testing.T) {
	var m mintedTokens
	now := time.Now()
	m.now = func() time.Time { return now }
	m.add("eyJ.one.x")
	now = now.Add(4 * time.Minute)
	m.add("eyJ.two.c2lnbmF0dXJl")
	assert.Equal(t, "a [redacted] b [redacted]", m.clean("a eyJ.one.x b eyJ.two.c2lnbmF0dXJl"))
	assert.Equal(t, "Bearer [redacted]...", m.clean("Bearer eyJ.two.c2lnbmF0dX..."), "the end of a long line is cut off")
	now = now.Add(2 * time.Minute)
	assert.Equal(t, "eyJ.one.x [redacted]", m.clean("eyJ.one.x eyJ.two.c2lnbmF0dXJl"), "one that no longer works is not kept")
	assert.Len(t, m.tokens, 1)
}
