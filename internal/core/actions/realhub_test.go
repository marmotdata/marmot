package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	mcrypto "github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// These run the broker against a real hub and a real serving process, to show that what Marmot gets wrong, or is made to send, is still refused where the tool runs. They use a task run's origin, the one kind every released plugin takes.

const realPolicy = `
approvals:
  trust: marmot
  max_age: 15m
sources:
  k8s:
    tools:
      label: {}
      scale: {}
      rollout_restart: {}
      delete_deployment: {approvals: 2}
      workload_status: {}
`

// countingTools is a plugin whose object has a version, which a plan reads and an execute must match.
type countingTools struct {
	mu       sync.Mutex
	version  int
	executes []pluginsdk.ToolRequest
}

func (c *countingTools) ToolManifest(context.Context, string) ([]pluginsdk.ToolSpec, error) {
	return testManifest(), nil
}

func (c *countingTools) PlanTool(_ context.Context, _ string, _ map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolPlan, error) {
	if err := gate(testManifest()); err != nil {
		return nil, err
	}
	if _, err := pluginsdk.CheckToolRequest(testManifest(), req, false); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return &pluginsdk.ToolPlan{Target: target(req), TargetKind: "kubernetes/deployment", Summary: req.Tool, Precondition: strconv.Itoa(c.version)}, nil
}

func (c *countingTools) ExecuteTool(_ context.Context, _ string, _ map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolResult, error) {
	if err := gate(testManifest()); err != nil {
		return nil, err
	}
	if _, err := pluginsdk.CheckToolRequest(testManifest(), req, true); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if req.Tool != "workload_status" && req.Precondition != strconv.Itoa(c.version) {
		return nil, status.Error(codes.FailedPrecondition, "it changed since it was planned")
	}
	c.executes = append(c.executes, req)
	if req.Tool == "workload_status" {
		return &pluginsdk.ToolResult{Target: target(req), Summary: "read", Output: []byte(`{"ready":1}`)}, nil
	}
	c.version++
	res := &pluginsdk.ToolResult{Target: target(req), TargetKind: "kubernetes/deployment", Summary: "done"}
	if req.Tool == "scale" {
		res.Undo = &pluginsdk.ToolRequest{Tool: "scale", Params: map[string]any{"namespace": req.StringParam("namespace"), "name": req.StringParam("name"), "replicas": 2}}
	}
	return res, nil
}

func (c *countingTools) ran() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.executes)
}

// meddlingHub is a hub in the hands of someone who controls Marmot's process after people approved. Each hook is optional.
type meddlingHub struct {
	*pluginserve.Hub
	serve func(*pluginserve.ServedTools)
	sign  func(*pluginserve.Approval)
	send  func(*pluginserve.ToolCall)
	last  *pluginserve.ToolCall
}

func (m *meddlingHub) ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	served, connected, err := m.Hub.ServedTools(ctx, source)
	if err == nil && m.serve != nil {
		m.serve(served)
	}
	return served, connected, err
}

func (m *meddlingHub) SignApproval(call pluginserve.ToolCall, a *pluginserve.Approval) error {
	if m.sign != nil {
		m.sign(a)
	}
	return m.Hub.SignApproval(call, a)
}

func (m *meddlingHub) ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	if m.send != nil {
		m.send(&call)
	}
	m.last = &call
	return m.Hub.ExecuteTool(ctx, call)
}

type mayServe struct{}

func (mayServe) MayServe(context.Context, *pluginserve.Enrolment) (bool, error) { return true, nil }

type realHarness struct {
	*harness
	real  *meddlingHub
	tools *countingTools
	audit string
}

func newRealHarness(t *testing.T) *realHarness {
	t.Helper()
	return newRealHarnessWith(t, realPolicy)
}

// newRealHarnessWith is newRealHarness for a runner with another policy file.
func newRealHarnessWith(t *testing.T, policyFile string, configure ...func(*pluginserve.ServeOptions)) *realHarness {
	t.Helper()
	h := newHarness(t)
	ctx := t.Context()
	if _, err := plugin.GetRegistry().Get("actionstest"); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "actionstest", SupportsQuery: true, ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}}}, nil))
	}
	h.exec(`DELETE FROM ingestion_schedules`)
	key, err := mcrypto.GenerateKey()
	require.NoError(t, err)
	enc, err := mcrypto.NewEncryptor(key)
	require.NoError(t, err)
	store := pluginserve.NewStore(h.pool)
	keyring, err := pluginserve.LoadKeyring(ctx, store, enc, pluginserve.KeyConfig{})
	require.NoError(t, err)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(h.pool))
	owner := auth.NewServiceAccountPrincipal(uuid.NewString(), "runner", nil, []string{"ingestion:serve"})
	hub := pluginserve.NewHub(keyring, store, func(context.Context, string) (pluginserve.Owner, error) {
		return pluginserve.Owner{Type: string(owner.Type()), ID: owner.ID()}, nil
	}, mayServe{}, pluginserve.HubConfig{ListenAddress: "127.0.0.1:0"})
	require.NoError(t, hub.Start())
	t.Cleanup(hub.Stop)

	r := &realHarness{harness: h, real: &meddlingHub{Hub: hub}, tools: &countingTools{}, audit: filepath.Join(t.TempDir(), "audit.log")}
	policyPath := filepath.Join(t.TempDir(), "policy.yaml")
	require.NoError(t, os.WriteFile(policyPath, []byte(policyFile), 0o600))
	policy, err := pluginserve.LoadPolicy(policyPath)
	require.NoError(t, err)
	audit, err := pluginserve.OpenAuditLog(r.audit)
	require.NoError(t, err)
	enroller := pluginserve.NewEnroller(keyring, store, schedules, hub.Addr().String(), "")
	sctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		opts := pluginserve.ServeOptions{
			Sources: []pluginserve.LocalSource{{Name: pipeline, PluginID: "actionstest", Config: map[string]any{"host": "x"}, DisplayConfig: map[string]any{"host": "x"}}},
			Enrol: func(ctx context.Context, in pluginserve.EnrolInput) (*pluginserve.EnrolResult, error) {
				return enroller.Enrol(ctx, owner, auth.Credential{Type: auth.CredentialSession}, in)
			},
			Policy: policy, AuditLog: audit, AllowTools: true, PluginTools: r.tools,
		}
		for _, change := range configure {
			change(&opts)
		}
		_ = pluginserve.Serve(sctx, opts)
	}()
	t.Cleanup(func() { cancel(); <-done; _ = audit.Close() })
	require.Eventually(t, func() bool {
		_, connected, err := hub.ServedTools(ctx, pipeline)
		return err == nil && connected || errors.Is(err, pluginserve.ErrNoToolsAllowed)
	}, 10*time.Second, 20*time.Millisecond)
	h.exec(`UPDATE ingestion_schedules SET owner_user_id = $1 WHERE name = $2`, h.users["alice"].ID, pipeline)
	h.Service = h.server(r.real)
	// A sign-in and an approval are checked against the real clock by the serving process.
	h.now = time.Now
	h.clock = time.Now().UTC().Truncate(time.Second)
	return r
}

func (r *realHarness) ask(tool string) Request {
	req := r.request("bob", tool)
	req.Origin = Origin(OriginTaskRun, uuid.NewString())
	return req
}

func TestRealRunnerRunsWhatWasApproved(t *testing.T) {
	r := newRealHarness(t)
	out, err := r.Propose(t.Context(), r.ask("workload_status"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"ready":1}`, out.Read.Output)

	p := r.propose(r.ask("scale"))
	got, err := r.approve("alice", p.ID)
	require.NoError(t, err)
	require.Equal(t, StatusSucceeded, got.Status, got.Error)
	var receipt pluginserve.ToolReceipt
	require.NoError(t, json.Unmarshal(got.ExecuteReceipt, &receipt))
	assert.True(t, receipt.Verified(), "the signed receipt is kept with the change")
	undo, err := r.Undo(t.Context(), r.person("bob"), p.ID)
	require.NoError(t, err)
	got, err = r.approve("alice", undo.ID)
	require.NoError(t, err)
	require.Equal(t, StatusSucceeded, got.Status, got.Error)
	assert.Equal(t, StatusUndone, r.reload(p.ID).Status)

	del := r.propose(r.ask("delete_deployment"))
	_, err = r.approve("alice", del.ID)
	require.NoError(t, err)
	got, err = r.approve("admin", del.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	assert.Equal(t, 4, r.tools.ran())
	_, err = pluginserve.VerifyAuditLog(r.audit)
	require.NoError(t, err)
	r.logVerifies()
}

func TestRealRunnerThatAllowsNoToolsIsNotSaidToBeAway(t *testing.T) {
	r := newRealHarnessWith(t, realPolicy, func(o *pluginserve.ServeOptions) { o.AllowTools = false })
	by := func(perms ...string) error {
		req := r.request("bob", "workload_status")
		req.By = auth.NewServiceAccountPrincipal(uuid.NewString(), "asks", nil, append(perms, "tool:use", "assets:view"))
		_, err := r.Propose(t.Context(), req)
		return err
	}
	require.EqualError(t, by("ingestion:view"), `The runner for pipeline "`+pipeline+`" does not allow tools to run. Whoever runs it can put that right.`)
	require.EqualError(t, by(), `There is no pipeline "`+pipeline+`" that you can use. Check its name, or ask an administrator.`)
}

func TestRealRunnerCallsAChangedTargetStale(t *testing.T) {
	r := newRealHarness(t)
	first, second := r.propose(r.ask("scale")), r.propose(r.ask("scale"))
	_, err := r.approve("alice", first.ID)
	require.NoError(t, err)
	got, err := r.approve("alice", second.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusStale, got.Status, got.Error)
	assert.Equal(t, 1, r.tools.ran())
}

// An old plugin is one that takes a task run's origin only, as every plugin built with the pinned SDK is.
func TestRealRunnerWithAnOldPlugin(t *testing.T) {
	if _, err := pluginsdk.CheckToolRequest(testManifest(), pluginsdk.ToolRequest{
		Tool: "label", Params: map[string]any{"namespace": "a", "name": "b"}, Identity: "user:a", Origin: "chat_turn:1",
	}, false); err == nil {
		t.Skip("this build's plugin SDK takes chat's origin")
	}
	r := newRealHarness(t)
	for _, tool := range []string{"scale", "workload_status"} {
		_, err := r.Propose(t.Context(), r.request("bob", tool))
		require.EqualError(t, err, oldPluginMessage, tool)
	}
	assert.Zero(t, r.tools.ran())
}

func TestRealRunnerRefusesAnApprovalUsedAgain(t *testing.T) {
	r := newRealHarness(t)
	p := r.propose(r.ask("rollout_restart"))
	got, err := r.approve("alice", p.ID)
	require.NoError(t, err)
	require.Equal(t, StatusSucceeded, got.Status, got.Error)
	_, _, err = r.real.Hub.ExecuteTool(t.Context(), *r.real.last)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	require.ErrorContains(t, err, "already been used")

	// Another server, as after the leader changes, finds the row spent.
	next := r.server(r.real)
	next.now = time.Now
	_, err = next.Approve(t.Context(), r.person("admin"), p.ID, p.Version, "")
	require.ErrorIs(t, err, ErrClosed)
	next.execute(t.Context(), p.ID)
	assert.Equal(t, 1, r.tools.ran())
}

func TestRealRunnerRefusesAnythingButWhatWasApproved(t *testing.T) {
	r := newRealHarness(t)
	for name, tc := range map[string]struct {
		send func(*pluginserve.ToolCall)
		sign func(*pluginserve.Approval)
		want string
	}{
		"parameters":   {send: func(c *pluginserve.ToolCall) { c.Request.Params["replicas"] = int64(0) }, want: "not signed by Marmot's approval key for this tool"},
		"precondition": {send: func(c *pluginserve.ToolCall) { c.Request.Precondition = "9" }, want: "not signed"},
		"origin":       {send: func(c *pluginserve.ToolCall) { c.Request.Origin = "task_run:other" }, want: "not signed"},
		"actor":        {send: func(c *pluginserve.ToolCall) { c.Request.Identity = "user:mallory" }, want: "not signed"},
		"tool": {send: func(c *pluginserve.ToolCall) {
			c.Request.Tool, c.Request.Params = "rollout_restart", map[string]any{"namespace": "payments", "name": "api"}
		}, want: "not signed"},
		"another approver":    {send: func(c *pluginserve.ToolCall) { c.Approval.Approvers[0].UserID = uuid.NewString() }, want: "not signed"},
		"no approval":         {send: func(c *pluginserve.ToolCall) { c.Approval = nil }, want: "carries none"},
		"longer than max_age": {sign: func(a *pluginserve.Approval) { a.ExpiresAt = a.ExpiresAt.Add(30 * time.Minute) }, want: "max_age"},
		"expired":             {sign: func(a *pluginserve.Approval) { a.ExpiresAt = time.Now().Add(-time.Minute).Truncate(time.Second) }, want: "expired"},
	} {
		t.Run(name, func(t *testing.T) {
			p := r.propose(r.ask("scale"))
			r.real.send, r.real.sign = tc.send, tc.sign
			defer func() { r.real.send, r.real.sign = nil, nil }()
			got, err := r.approve("alice", p.ID)
			require.NoError(t, err)
			assert.Equal(t, StatusRefused, got.Status)
			assert.Contains(t, got.Error, tc.want)
			assert.Zero(t, r.tools.ran())
		})
	}
}

// The runner's policy says two. Marmot cannot talk it into one, whatever it claims, unless the runner's own policy accepts a sole admin.
func TestRealRunnerHoldsItsOwnCount(t *testing.T) {
	r := newRealHarness(t)
	ctx := t.Context()
	onlyAdmin(r.harness)
	_, err := r.Propose(ctx, r.ask("delete_deployment"))
	require.ErrorContains(t, err, "does not accept a sole admin")

	claim := func(s *pluginserve.ServedTools) { s.Policy.SoleAdmin = true }
	for name, tc := range map[string]struct {
		serve func(*pluginserve.ServedTools)
		sign  func(*pluginserve.Approval)
		want  string
	}{
		"a report that says it accepts one":    {serve: claim, want: "does not accept a sole admin"},
		"one approval sent as an ordinary one": {serve: claim, sign: func(a *pluginserve.Approval) { a.Rule = "" }, want: "needs 2 distinct approvers"},
		"a report that says one approval suffices": {serve: func(s *pluginserve.ServedTools) {
			for i := range s.Policy.Tools {
				s.Policy.Tools[i].Approvals = 1
			}
		}, want: "needs 2 distinct approvers"},
	} {
		t.Run(name, func(t *testing.T) {
			r.real.serve, r.real.sign = tc.serve, tc.sign
			defer func() { r.real.serve, r.real.sign = nil, nil }()
			p := r.propose(r.ask("delete_deployment"))
			got, err := r.Approve(ctx, r.person("admin"), p.ID, "payments/api")
			require.NoError(t, err)
			assert.Equal(t, StatusRefused, got.Status)
			assert.Contains(t, got.Error, tc.want)
			assert.Zero(t, r.tools.ran())
		})
	}
}

// The whole of the sole admin's rule: the runner accepts one, one admin is all there is, and they typed the target's name.
func TestRealRunnerRunsWhatASoleAdminApproved(t *testing.T) {
	r := newRealHarnessWith(t, strings.Replace(realPolicy, "max_age: 15m", "max_age: 15m\n  sole_admin: true", 1))
	onlyAdmin(r.harness)
	p := r.propose(r.ask("delete_deployment"))
	assert.Equal(t, RuleSoleAdmin, p.ApprovalRule)
	_, err := r.approve("admin", p.ID)
	require.ErrorIs(t, err, ErrConfirmTarget)
	assert.Zero(t, r.tools.ran())
	got, err := r.Approve(t.Context(), r.person("admin"), p.ID, "payments/api")
	require.NoError(t, err)
	require.Equal(t, StatusSucceeded, got.Status, got.Error)
	var receipt pluginserve.ToolReceipt
	require.NoError(t, json.Unmarshal(got.ExecuteReceipt, &receipt))
	assert.True(t, receipt.Verified())
	assert.Equal(t, pluginserve.ApprovalRuleSoleAdmin, receipt.ApprovalRule)

	// An ordinary approval by the same one person still does not do.
	r.real.sign = func(a *pluginserve.Approval) { a.Rule = "" }
	p = r.propose(r.ask("delete_deployment"))
	got, err = r.Approve(t.Context(), r.person("admin"), p.ID, "payments/api")
	require.NoError(t, err)
	assert.Equal(t, StatusRefused, got.Status)
	assert.Contains(t, got.Error, "needs 2 distinct approvers")
	assert.Equal(t, 1, r.tools.ran())
}
