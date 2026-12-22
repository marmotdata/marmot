//go:build linux

package localrunner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// The approval service over the local runner, joined as a server joins them: what is switched on, what a pipeline points at and the hub all come from here.

var (
	_ actions.Switches = (*pipelinetools.Store)(nil)
	_ actions.Bindings = (*Runner)(nil)
	_ actions.Hub      = pluginserve.HubFunc(nil)
)

// oneToken is a session of the only person there is, just signed in.
type oneToken string

func (id oneToken) ValidateToken(context.Context, string) (*auth.Claims, error) {
	return &auth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: string(id), IssuedAt: jwt.NewNumericDate(time.Now())}}, nil
}

// recordingHub keeps the calls it sends.
type recordingHub struct {
	actions.Hub
	mu   sync.Mutex
	sent []pluginserve.ToolCall
}

func (h *recordingHub) ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	h.mu.Lock()
	h.sent = append(h.sent, call)
	h.mu.Unlock()
	return h.Hub.ExecuteTool(ctx, call)
}

func (h *recordingHub) executes() []pluginserve.ToolCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]pluginserve.ToolCall(nil), h.sent...)
}

// admin is the seeded admin, the one person who can approve anything on a new instance.
func (r *rig) admin() *user.User {
	r.t.Helper()
	u := &user.User{Username: "admin", Active: true, Roles: []user.Role{{Name: auth.AdminRoleName}}}
	require.NoError(r.t, r.db.QueryRow(r.ctx, `SELECT id::text FROM users WHERE username = 'admin'`).Scan(&u.ID))
	return u
}

func (r *rig) actions(runner *Runner) (*actions.Service, *recordingHub, actions.Person) {
	r.t.Helper()
	admin := r.admin()
	hub := &recordingHub{Hub: runner.ToolHub(nil)}
	s := actions.NewService(actions.Config{}, actions.Deps{
		DB: r.db, Hub: hub, Switches: runner.Tools(), Bindings: runner, Tokens: oneToken(admin.ID), OnBehalf: func(context.Context) bool { return false },
	})
	require.NoError(r.t, s.SetGuard(actions.OriginTaskRun, actions.Unguarded{}))
	who, err := s.SignedIn(r.ctx, actions.SignIn{Principal: auth.NewUserPrincipal(admin), Credential: auth.Credential{Type: auth.CredentialSession}, Token: "t"})
	require.NoError(r.t, err)
	return s, hub, who
}

func (r *rig) ask(s *actions.Service, pipeline, tool string, params map[string]any) *actions.Proposal {
	r.t.Helper()
	out, err := s.Propose(r.ctx, actions.Request{By: auth.NewUserPrincipal(r.admin()), Origin: actions.Origin(actions.OriginTaskRun, uuid.NewString()), Pipeline: pipeline, Tool: tool, Params: params, Reason: "a test"})
	require.NoError(r.t, err)
	require.NotNil(r.t, out.Proposal)
	return out.Proposal
}

// servingNow waits until a server's runner answers for a pipeline.
func (r *rig) servingNow(runner *Runner, pipeline string) {
	r.t.Helper()
	runner.sup.poke()
	r.healthy(runner)
	_, err := r.plan(runner, pipeline)
	require.NoError(r.t, err)
}

func (r *rig) counter() string {
	data, err := os.ReadFile(r.state)
	if errors.Is(err, os.ErrNotExist) {
		return "none"
	}
	require.NoError(r.t, err)
	return string(data)
}

// audited are the audit entries of one change in everything a server's runners wrote, in order.
func (r *rig) audited(runner *Runner, id string) []pluginserve.AuditEntry {
	r.t.Helper()
	files, err := filepath.Glob(filepath.Join(runner.auditDir(), "*.jsonl"))
	require.NoError(r.t, err)
	var out []pluginserve.AuditEntry
	for _, f := range files {
		data, err := os.ReadFile(f) //nolint:gosec // G304: the test's own temporary directory
		require.NoError(r.t, err)
		for lines := bufio.NewScanner(bytes.NewReader(data)); lines.Scan(); {
			if !strings.Contains(lines.Text(), id) {
				continue
			}
			var e pluginserve.AuditEntry
			require.NoError(r.t, json.Unmarshal(lines.Bytes(), &e))
			out = append(out, e)
		}
	}
	return out
}

func TestAChangeIsAskedForApprovedRunAndUndone(t *testing.T) {
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	svc, _, who := r.actions(runner)
	by := auth.NewUserPrincipal(r.admin())
	_, err := svc.Propose(r.ctx, actions.Request{By: by, Origin: "task_run:1", Pipeline: "p", Tool: "put_count", Params: map[string]any{"count": 3}})
	require.ErrorIs(t, err, actions.ErrToolOff)

	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	_, err = runner.Tools().Set(r.ctx, s.ID, []string{"set_count", "put_count", "drop_counter"}, nil, nil)
	require.NoError(t, err)
	r.servingNow(runner, "p")

	receipt := func(p *actions.Proposal) pluginserve.ToolReceipt {
		var out pluginserve.ToolReceipt
		require.NoError(t, json.Unmarshal(p.ExecuteReceipt, &out))
		require.True(t, out.Verified(), out.Problem)
		require.Len(t, out.Approvers, 1)
		assert.Equal(t, "admin", out.Approvers[0].Name)
		return out
	}
	logged := func(p *actions.Proposal, rule string) {
		var events []string
		for _, e := range r.audited(runner, p.ID) {
			events = append(events, e.Event)
			if e.Event != pluginserve.AuditToolPlan {
				assert.Equal(t, e.Event == pluginserve.AuditToolIntent, e.ApprovalDigest != "", "the intent says which approval is spent")
				assert.Len(t, e.Approvers, 1)
				assert.Equal(t, rule, e.ApprovalRule)
			}
		}
		assert.Equal(t, []string{pluginserve.AuditToolPlan, pluginserve.AuditToolIntent, pluginserve.AuditToolExecute}, events)
	}

	p := r.ask(svc, "p", "put_count", map[string]any{"count": 3})
	assert.Equal(t, actions.StatusPending, p.Status)
	assert.Equal(t, s.ID, p.PipelineID)
	assert.Equal(t, "5", r.counter(), "nothing runs before someone approves")
	p, err = svc.Approve(r.ctx, who, p.ID, p.Version, "")
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, p.Status, p.Error)
	assert.Equal(t, "3", r.counter())
	assert.Empty(t, receipt(p).ApprovalRule)
	logged(p, "")

	undo, err := svc.Undo(r.ctx, who, p.ID)
	require.NoError(t, err)
	assert.Equal(t, "3", r.counter(), "an undo waits for approval too")
	undo, err = svc.Approve(r.ctx, who, undo.ID, undo.Version, "")
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, undo.Status, undo.Error)
	assert.Equal(t, "5", r.counter())
	receipt(undo)
	logged(undo, "")
	p, err = svc.Get(r.ctx, by, p.ID)
	require.NoError(t, err)
	assert.Equal(t, actions.StatusUndone, p.Status)

	// One admin is all there is, so they may approve the highest risk alone, and say so by typing its target.
	drop := r.ask(svc, "p", "drop_counter", nil)
	assert.Equal(t, actions.RuleSoleAdmin, drop.ApprovalRule)
	_, err = svc.Approve(r.ctx, who, drop.ID, drop.Version, "")
	require.ErrorIs(t, err, actions.ErrConfirmTarget)
	assert.Equal(t, "5", r.counter())
	drop, err = svc.Approve(r.ctx, who, drop.ID, drop.Version, "counter")
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, drop.Status, drop.Error)
	assert.Equal(t, "none", r.counter())
	assert.Equal(t, pluginserve.ApprovalRuleSoleAdmin, receipt(drop).ApprovalRule)
	logged(drop, pluginserve.ApprovalRuleSoleAdmin)

	v, err := svc.VerifyLog(r.ctx, actions.LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)
}

// A runner reads spent approvals only from its own disk, so one started on another machine has never heard of this one. Marmot's record of the change stops it being sent again, and the new runner refuses it if it is.
func TestAnApprovalIsNotSpentAgainAfterTheRunnerMoves(t *testing.T) {
	r := newRig(t)
	s := r.pipeline("p")
	one, two := r.server("one", time.Millisecond), r.server("two", time.Millisecond)
	first, second := one, two
	_, err := one.Tools().Set(r.ctx, s.ID, []string{"set_count"}, nil, nil)
	require.NoError(t, err)
	one.sup.poke()
	two.sup.poke()
	require.Eventually(t, func() bool { return one.State().Healthy || two.State().Healthy }, 40*time.Second, 20*time.Millisecond)
	if two.State().Healthy {
		first, second = two, one
	}
	r.servingNow(first, "p")
	svc, sent, who := r.actions(first)
	done := r.ask(svc, "p", "set_count", map[string]any{"count": 3})
	lost := r.ask(svc, "p", "set_count", map[string]any{"count": 4})
	done, err = svc.Approve(r.ctx, who, done.ID, done.Version, "")
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, done.Status, done.Error)
	require.Equal(t, "3", r.counter())
	require.NoError(t, os.Remove(r.state))
	require.NotEmpty(t, r.audited(first, done.ID))
	// The first server goes away having marked the other change as being sent, and nobody knows whether it was.
	_, err = r.db.Exec(r.ctx, `UPDATE task_action_proposals SET status = 'executing', executed_at = NOW() WHERE id = $1`, lost.ID)
	require.NoError(t, err)

	first.Stop()
	r.servingNow(second, "p")
	require.Empty(t, r.audited(second, done.ID), "the second machine has its own disk")
	svc2, sent2, who := r.actions(second)
	var wg sync.WaitGroup
	for range 4 {
		for _, p := range []*actions.Proposal{done, lost} {
			wg.Go(func() {
				_, err := svc2.Approve(r.ctx, who, p.ID, p.Version, "")
				assert.ErrorIs(t, err, actions.ErrClosed)
				_, err = svc2.Replan(r.ctx, who, p.ID)
				assert.ErrorIs(t, err, actions.ErrNotPlannable)
			})
		}
	}
	wg.Wait()
	_, err = r.db.Exec(r.ctx, `UPDATE task_action_proposals SET executed_at = NOW() - INTERVAL '1 hour' WHERE id = $1`, lost.ID)
	require.NoError(t, err)
	require.NoError(t, svc2.Sweep(r.ctx))
	got, err := svc2.Get(r.ctx, auth.NewUserPrincipal(r.admin()), lost.ID)
	require.NoError(t, err)
	assert.True(t, got.OutcomeUnknown, "%+v", got.Status)
	_, err = svc2.Approve(r.ctx, who, lost.ID, lost.Version, "")
	require.ErrorIs(t, err, actions.ErrClosed)
	assert.Empty(t, sent2.executes())
	assert.Equal(t, "none", r.counter(), "it ran once and only once")

	// The very same signed call, past the service: the new runner cannot read what the last one spent, so it takes no approval from before.
	require.Len(t, sent.executes(), 1)
	_, receipt, err := second.Hub().ExecuteTool(r.ctx, sent.executes()[0])
	require.ErrorContains(t, err, "approve it again")
	assert.Nil(t, receipt)
	assert.Equal(t, "none", r.counter())
}
