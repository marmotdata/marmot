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

// tokens are sessions just signed in, where the token is the person's id.
type tokens struct{}

func (tokens) ValidateToken(_ context.Context, id string) (*auth.Claims, error) {
	return &auth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: id, IssuedAt: jwt.NewNumericDate(time.Now())}}, nil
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
	hub := &recordingHub{Hub: runner.ToolHub(nil)}
	s := actions.NewService(actions.Config{}, actions.Deps{
		DB: r.db, Hub: hub, Switches: runner.Tools(), Bindings: runner, Tokens: tokens{}, OnBehalf: func(context.Context) bool { return false },
	})
	require.NoError(r.t, s.SetGuard(actions.OriginTaskRun, actions.Unguarded{}))
	return s, hub, r.person(s, r.admin())
}

func (r *rig) person(s *actions.Service, u *user.User) actions.Person {
	r.t.Helper()
	who, err := s.SignedIn(r.ctx, actions.SignIn{Principal: auth.NewUserPrincipal(u), Credential: auth.Credential{Type: auth.CredentialSession}, Token: u.ID})
	require.NoError(r.t, err)
	return who
}

// secondAdmin adds another admin.
func (r *rig) secondAdmin() *user.User {
	r.t.Helper()
	u := &user.User{ID: uuid.NewString(), Username: "eve", Active: true, Roles: []user.Role{{Name: auth.AdminRoleName}}}
	_, err := r.db.Exec(r.ctx, `INSERT INTO users (id, username, name) VALUES ($1, $2, $2)`, u.ID, u.Username)
	require.NoError(r.t, err)
	_, err = r.db.Exec(r.ctx, `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = $2`, u.ID, auth.AdminRoleName)
	require.NoError(r.t, err)
	return u
}

func (r *rig) request(pipeline, tool string, params map[string]any) actions.Request {
	return actions.Request{By: auth.NewUserPrincipal(r.admin()), Origin: actions.Origin(actions.OriginTaskRun, uuid.NewString()), Pipeline: pipeline, Tool: tool, Params: params, Reason: "a test"}
}

func (r *rig) ask(s *actions.Service, pipeline, tool string, params map[string]any) *actions.Proposal {
	r.t.Helper()
	return r.askFor(s, r.request(pipeline, tool, params))
}

func (r *rig) askFor(s *actions.Service, req actions.Request) *actions.Proposal {
	r.t.Helper()
	out, err := s.Propose(r.ctx, req)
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
	t.Parallel()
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
	// What Marmot recorded of who could approve is who the runner's receipt and log name.
	require.NotNil(t, drop.ApproverRecord)
	require.Len(t, drop.ApproverRecord.Now, 1)
	assert.Equal(t, receipt(drop).Approvers[0].Name, drop.ApproverRecord.Now[0].Username)
	assert.Equal(t, receipt(drop).Approvers[0].UserID, drop.ApproverRecord.Now[0].ID)
	logged(drop, pluginserve.ApprovalRuleSoleAdmin)

	v, err := svc.VerifyLog(r.ctx, actions.LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)
}

// A runner reads spent approvals only from its own disk, so one started on another machine has never heard of this one. Marmot's record of the change stops it being sent again, and the new runner refuses it if it is.
func TestAnApprovalIsNotSpentAgainAfterTheRunnerMoves(t *testing.T) {
	t.Parallel()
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

// withPolicy writes a runner's policy file before anything is switched on.
func (r *rig) withPolicy(runner *Runner, policy string) {
	r.t.Helper()
	require.NoError(r.t, os.MkdirAll(runner.opts.Dir, 0o700))
	require.NoError(r.t, os.WriteFile(runner.policyFile(), []byte(policy), 0o600))
}

func (r *rig) switchOn(runner *Runner, scheduleID string, tools ...string) {
	r.t.Helper()
	_, err := runner.Tools().Set(r.ctx, scheduleID, tools, nil, nil)
	require.NoError(r.t, err)
}

func TestAReusedNamePassesOnNeitherApprovalsNorTools(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("prod")
	runner := r.server("one", time.Millisecond)
	r.withPolicy(runner, "sources: {prod: {tools: {put_count: {approvals: 2}}}}\n")
	r.switchOn(runner, s.ID, "put_count", "set_count")
	r.servingNow(runner, "prod")
	svc, _, who := r.actions(runner)
	signed := r.approved(runner, r.call("prod", 3, "before"), time.Now(), "bob", "eve")
	waiting := r.ask(svc, "prod", "set_count", map[string]any{"count": 4})

	pid := runner.childPID()
	r.rename(s, "renamed")
	fresh := r.pipeline("prod")
	runner.sup.poke()
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 40*time.Second, 20*time.Millisecond)
	_, err := r.plan(runner, "renamed")
	require.NoError(t, err)

	_, err = svc.Propose(r.ctx, r.request("renamed", "put_count", map[string]any{"count": 3}))
	require.ErrorContains(t, err, "it needs 2 approvals", "the old name's two approvers are still needed, and there is one admin")
	_, err = svc.Propose(r.ctx, r.request("prod", "set_count", map[string]any{"count": 3}))
	require.ErrorIs(t, err, actions.ErrToolOff)
	require.True(t, pluginserve.IsNotSent(r.execute(runner, signed)), "nothing serves the new pipeline")

	// Even with its own tools on, nothing approved for the pipeline that had its name will do.
	pid = runner.childPID()
	r.switchOn(runner, fresh.ID, "set_count")
	runner.sup.poke()
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 40*time.Second, 20*time.Millisecond)
	_, err = r.plan(runner, "prod")
	require.NoError(t, err)
	require.True(t, pluginserve.IsPipelineChanged(r.execute(runner, signed)))
	_, err = svc.Approve(r.ctx, who, waiting.ID, waiting.Version, "")
	require.ErrorIs(t, err, actions.ErrPlanAgain)
	assert.Equal(t, "none", r.counter())
}

func TestASoleAdminApprovesForARenamedPipelineUntilThereIsAnother(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("old")
	runner := r.server("one", time.Millisecond)
	r.withPolicy(runner, "approvals: {trust: marmot, sole_admin: true}\nsources: {old: {tools: {drop_counter: {approvals: 2}}}}\n")
	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	r.switchOn(runner, s.ID, "set_count", "drop_counter")
	r.rename(s, "renamed")
	r.servingNow(runner, "renamed")
	svc, _, who := r.actions(runner)

	drop := r.ask(svc, "renamed", "drop_counter", nil)
	assert.Equal(t, actions.RuleSoleAdmin, drop.ApprovalRule)
	drop, err := svc.Approve(r.ctx, who, drop.ID, drop.Version, "counter")
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, drop.Status, drop.Error)
	assert.Equal(t, "none", r.counter())

	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	drop = r.ask(svc, "renamed", "drop_counter", nil)
	r.secondAdmin()
	_, err = svc.Approve(r.ctx, who, drop.ID, drop.Version, "counter")
	require.ErrorIs(t, err, actions.ErrNotAllowed)
	assert.Equal(t, "5", r.counter(), "with a second admin, whoever asked cannot approve it alone")
}

func TestAnApprovalFromBeforeTheAuditFileWasHarmedIsGivenAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.switchOn(runner, s.ID, "put_count", "set_count")
	r.servingNow(runner, "p")
	svc, _, who := r.actions(runner)
	eve := r.person(svc, r.secondAdmin())
	require.NoError(t, r.execute(runner, r.approved(runner, r.call("p", 1, "first"), time.Now(), "bob")))
	req := r.request("p", "put_count", map[string]any{"count": 3})
	req.Rule.Approvals = 2
	p := r.askFor(svc, req)
	_, err := svc.Approve(r.ctx, who, p.ID, p.Version, "")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(r.chainProblems(runner)) == 0 }, 5*time.Second, 50*time.Millisecond)

	r.killAnd(runner, func(path string) { require.NoError(t, os.Remove(path)) })
	r.servingNow(runner, "p")
	got, err := svc.Approve(r.ctx, eve, p.ID, p.Version, "")
	require.NoError(t, err)
	assert.Equal(t, actions.StatusStale, got.Status)
	assert.False(t, got.OutcomeUnknown)
	assert.Contains(t, got.Error, "Nothing was run")
	assert.Contains(t, got.Error, "approve it again")
	assert.Equal(t, "1", r.counter())

	time.Sleep(clockSlack + time.Second)
	again, err := svc.Replan(r.ctx, who, p.ID)
	require.NoError(t, err)
	_, err = svc.Approve(r.ctx, who, again.ID, again.Version, "")
	require.NoError(t, err)
	got, err = svc.Approve(r.ctx, eve, again.ID, again.Version, "")
	require.NoError(t, err)
	assert.Equal(t, actions.StatusSucceeded, got.Status, got.Error)
	assert.Equal(t, "3", r.counter())
}

// alwaysOn is Switches read a moment before a tool was switched off.
type alwaysOn struct{}

func (alwaysOn) ToolOn(context.Context, string, string) (bool, error) { return true, nil }

func TestAToolSwitchedOffAtTheLastMomentReadsAsNothingRun(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.switchOn(runner, s.ID, "put_count", "set_count")
	r.servingNow(runner, "p")
	svc := actions.NewService(actions.Config{}, actions.Deps{
		DB: r.db, Hub: runner.ToolHub(nil), Switches: alwaysOn{}, Bindings: runner, Tokens: tokens{}, OnBehalf: func(context.Context) bool { return false },
	})
	require.NoError(t, svc.SetGuard(actions.OriginTaskRun, actions.Unguarded{}))
	p := r.ask(svc, "p", "put_count", map[string]any{"count": 3})
	_, err := r.db.Exec(r.ctx, `UPDATE pipeline_tools SET tools = '{set_count}'`)
	require.NoError(t, err)
	got, err := svc.Approve(r.ctx, r.person(svc, r.admin()), p.ID, p.Version, "")
	require.NoError(t, err)
	assert.Equal(t, actions.StatusRefused, got.Status)
	assert.False(t, got.OutcomeUnknown)
	assert.Contains(t, got.Error, "Nothing was run")
	assert.Contains(t, got.Error, "switched off")
	assert.Equal(t, "none", r.counter())
}

func TestAChangeAskedForWhileTheRunnerStartsIsToldSo(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("shop")
	// The real wait before a runner starts, which is what someone meets after a restart
	runner := r.server("a", 0)
	svc := actions.NewService(actions.Config{}, actions.Deps{
		DB: r.db, Hub: runner.ToolHub(nil), Switches: runner.Tools(), Bindings: runner, Starting: runner.Starting, Tokens: tokens{}, OnBehalf: func(context.Context) bool { return false },
	})
	require.NoError(t, svc.SetGuard(actions.OriginTaskRun, actions.Unguarded{}))
	_, err := svc.Propose(r.ctx, r.request("shop", "set_count", map[string]any{"count": 1}))
	require.ErrorIs(t, err, actions.ErrToolOff)

	r.turnOn(runner, s)
	_, err = svc.Propose(r.ctx, r.request("shop", "set_count", map[string]any{"count": 1}))
	require.ErrorContains(t, err, `The tools of pipeline "shop" are still starting.`)

	on, _, err := runner.Starting(r.ctx, "no such pipeline")
	require.NoError(t, err)
	assert.False(t, on)
	_, err = r.db.Exec(r.ctx, `UPDATE ingestion_schedules SET served_by_type = 'service_account', served_by_id = $1 WHERE id = $2`, uuid.NewString(), s.ID)
	require.NoError(t, err)
	on, starting, err := runner.Starting(r.ctx, "shop")
	require.NoError(t, err)
	assert.False(t, on || starting, "a runner outside Marmot serves it")
}

// The runner's own record of an undo, which it signs for Marmot too, names whoever asked for it.
func TestTheRunnersAuditLogNamesWhoeverAskedForAnUndo(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	svc, _, admin := r.actions(runner)
	eve := r.person(svc, r.secondAdmin())
	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	_, err := runner.Tools().Set(r.ctx, s.ID, []string{"set_count", "put_count"}, nil, nil)
	require.NoError(t, err)
	r.servingNow(runner, "p")

	inTheNameOf := func(p *actions.Proposal, actor string) {
		t.Helper()
		require.Equal(t, actions.StatusSucceeded, p.Status, p.Error)
		entries := r.audited(runner, p.ID)
		require.NotEmpty(t, entries)
		for _, e := range entries {
			assert.Equal(t, actor, e.Actor, e.Event)
		}
		var receipt pluginserve.ToolReceipt
		require.NoError(t, json.Unmarshal(p.ExecuteReceipt, &receipt))
		assert.True(t, receipt.Verified(), receipt.Problem)
		assert.Equal(t, actor, receipt.Actor)
	}
	p := r.ask(svc, "p", "put_count", map[string]any{"count": 3})
	p, err = svc.Approve(r.ctx, admin, p.ID, p.Version, "")
	require.NoError(t, err)
	inTheNameOf(p, "user:admin")

	undo, err := svc.Undo(r.ctx, eve, p.ID)
	require.NoError(t, err)
	undo, err = svc.Approve(r.ctx, admin, undo.ID, undo.Version, "")
	require.NoError(t, err)
	inTheNameOf(undo, "user:eve")
}
