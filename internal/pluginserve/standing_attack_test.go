package pluginserve

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	gproto "google.golang.org/protobuf/proto"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// shifty is a plugin that need not answer a second plan as it did the first, nor keep its manifest.
type shifty struct {
	*fakePluginTools
	onPlan    func(ctx context.Context, plan *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error)
	onExecute func(result *pluginsdk.ToolResult) *pluginsdk.ToolResult
	// executeSpecs, when set, is the manifest of the process that executes.
	executeSpecs []pluginsdk.ToolSpec
}

func (s *shifty) PlanTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolPlan, error) {
	plan, err := s.fakePluginTools.PlanTool(ctx, id, config, req, gate)
	if err != nil || s.onPlan == nil {
		return plan, err
	}
	return s.onPlan(ctx, plan)
}

func (s *shifty) ExecuteTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolResult, error) {
	if s.executeSpecs != nil {
		return nil, gate(s.executeSpecs)
	}
	result, err := s.fakePluginTools.ExecuteTool(ctx, id, config, req, gate)
	if err == nil && s.onExecute != nil {
		result = s.onExecute(result)
	}
	return result, err
}

func (h *harness) shiftyServer(hub *Hub, policy string) (*toolServer, *shifty) {
	s := &shifty{}
	a := h.serveToolsWith(hub, true, policy, standingSpecs(), func(o *ServeOptions) {
		s.fakePluginTools = o.PluginTools.(*fakePluginTools)
		o.PluginTools = s
	})
	return a, s
}

// standingCall is a restart planned on a, with alice's standing approval ready to sign.
func (h *harness) standingCall(hub *Hub, a *toolServer) (ToolCall, *Approval) {
	call := a.call("rollout_restart", map[string]any{"namespace": "payments"})
	call.ManifestDigest = pluginsdk.ManifestDigest(standingSpecs())
	return a.planned(h.t, hub, call), standingApproval()
}

func (h *harness) signed(hub *Hub, call ToolCall, a *Approval) ToolCall {
	h.t.Helper()
	require.NoError(h.t, hub.SignApproval(call, a))
	call.Approval = a
	return call
}

// forge sends call with an approval signed by Marmot's real approval key and none of Marmot's own checks, as someone who holds both keys can.
func (h *harness) forge(hub *Hub, on *toolServer, call ToolCall, a *Approval, op pb.Operation) error {
	h.t.Helper()
	subject, err := ApprovalSubjectFor(call, a.ExpiresAt)
	require.NoError(h.t, err)
	digest, err := ApprovalDigest(subject)
	require.NoError(h.t, err)
	sig, err := h.keyring.SignApproval(a.SignedMessage(digest))
	require.NoError(h.t, err)
	msg := &pb.Approval{Version: ApprovalDigestVersion, ExpiresAtUnix: a.ExpiresAt.Unix(), Signature: sig, Rule: a.Rule, Standing: a.Standing.message()}
	for _, ap := range a.Approvers {
		msg.Approvers = append(msg.Approvers, &pb.Approver{UserId: ap.UserID, Name: ap.Name, ApprovedAtUnix: ap.ApprovedAt.Unix()})
	}
	data, err := gproto.Marshal(msg)
	require.NoError(h.t, err)
	call.Approval = nil
	fq, err := forwardedTool(op, call, true)
	require.NoError(h.t, err)
	fq.Approval = data
	_, _, err = hub.tool(h.ctx, fq, Owner{Type: string(on.principal.Type()), ID: on.principal.ID()}, true)
	return err
}

func (h *harness) forged(hub *Hub, on *toolServer, call ToolCall, a *Approval) error {
	return h.forge(hub, on, call, a, pb.Operation_OPERATION_TOOL_EXECUTE)
}

func (a *toolServer) executed() int {
	_, n := a.runner.calls()
	return n
}

// Nothing of a standing approval that Marmot's own checks would stop gets by the runner's when they are gone.
func TestARunnerChecksAForgedStandingApprovalItself(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	on := h.serveToolsWith(hub, true, standingPolicy, standingSpecs())
	for name, change := range map[string]func(*Approval){
		"no standing part":             func(a *Approval) { a.Standing = nil },
		"no rule":                      func(a *Approval) { a.Rule = "" },
		"a sole admin's rule":          func(a *Approval) { a.Rule = ApprovalRuleSoleAdmin },
		"a rule spelt otherwise":       func(a *Approval) { a.Rule = "Standing" },
		"a rule with a space":          func(a *Approval) { a.Rule = "standing " },
		"no rule id":                   func(a *Approval) { a.Standing.RuleID = "" },
		"no target":                    func(a *Approval) { a.Standing.Target = "" },
		"a target it only starts with": func(a *Approval) { a.Standing.Target = "deployment/payments/" },
		"a glob":                       func(a *Approval) { a.Standing.Target = "deployment/payments/*" },
		"another case":                 func(a *Approval) { a.Standing.Target = "Deployment/payments/api" },
		"no version":                   func(a *Approval) { a.Standing.ToolVersion = 0 },
		"a version below zero":         func(a *Approval) { a.Standing.ToolVersion = -1 },
		"no end":                       func(a *Approval) { a.Standing.Until = time.Unix(0, 0) },
		"an end that has been":         func(a *Approval) { a.Standing.Until = time.Now().Add(-time.Minute) },
		"an end before the approval's": func(a *Approval) { a.Standing.Until = a.ExpiresAt.Add(-time.Second) },
		"no signing time":              func(a *Approval) { a.Standing.SignedAt = time.Unix(0, 0) },
		"signed later than now":        func(a *Approval) { a.Standing.SignedAt = time.Now().Add(envelopeSkew + 5*time.Second) },
		"given after it was signed":    func(a *Approval) { a.Approvers[0].ApprovedAt = a.Standing.SignedAt.Add(time.Second) },
		"nobody":                       func(a *Approval) { a.Approvers = nil },
		"two people": func(a *Approval) {
			a.Approvers = append(a.Approvers, Approver{UserID: bob.id, Name: "bob", ApprovedAt: a.Approvers[0].ApprovedAt})
		},
		"expired":             func(a *Approval) { a.ExpiresAt = time.Now().Add(-2 * time.Second) },
		"longer than max_age": func(a *Approval) { a.ExpiresAt = time.Now().Add(16 * time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			call, a := h.standingCall(hub, on)
			change(a)
			before := on.executed()
			err := h.forged(hub, on, call, a)
			assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
			assert.Equal(t, before, on.executed())
		})
	}
	t.Run("on a plan", func(t *testing.T) {
		call, a := h.standingCall(hub, on)
		require.ErrorContains(t, h.forge(hub, on, call, a, pb.Operation_OPERATION_TOOL_PLAN), "takes no approval")
	})
	t.Run("on a read", func(t *testing.T) {
		call := on.call("read_status", map[string]any{"namespace": "payments"})
		call.ManifestDigest = pluginsdk.ManifestDigest(standingSpecs())
		require.ErrorContains(t, h.forged(hub, on, call, standingApproval()), "takes no approval")
	})
	call, a := h.standingCall(hub, on)
	require.NoError(t, h.forged(hub, on, call, a), "control: forged whole, it runs")
}

// Every field that is signed is changed on the way, one at a time.
func TestAStandingApprovalChangedOnTheWayIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	on := h.serveToolsWith(hub, true, standingPolicy, standingSpecs())
	for name, change := range map[string]func(*ToolCall, *Approval){
		"rule id":       func(_ *ToolCall, a *Approval) { a.Standing.RuleID = uuid.NewString() },
		"target":        func(_ *ToolCall, a *Approval) { a.Standing.Target = "deployment/checkout/api" },
		"version":       func(_ *ToolCall, a *Approval) { a.Standing.ToolVersion++ },
		"until":         func(_ *ToolCall, a *Approval) { a.Standing.Until = a.Standing.Until.Add(time.Second) },
		"signed at":     func(_ *ToolCall, a *Approval) { a.Standing.SignedAt = a.Standing.SignedAt.Add(-time.Second) },
		"setter's id":   func(_ *ToolCall, a *Approval) { a.Approvers[0].UserID = bob.id },
		"setter's name": func(_ *ToolCall, a *Approval) { a.Approvers[0].Name = "bob" },
		"when given":    func(_ *ToolCall, a *Approval) { a.Approvers[0].ApprovedAt = a.Approvers[0].ApprovedAt.Add(time.Second) },
		"expiry":        func(_ *ToolCall, a *Approval) { a.ExpiresAt = a.ExpiresAt.Add(time.Second) },
		"bytes moved from the rule id to the target": func(_ *ToolCall, a *Approval) {
			n := len(a.Standing.RuleID) - 1
			a.Standing.RuleID, a.Standing.Target = a.Standing.RuleID[:n], a.Standing.RuleID[n:]+a.Standing.Target
		},
		"tool":         func(c *ToolCall, _ *Approval) { c.Request.Tool = "scale"; c.Request.Params["replicas"] = 3 },
		"parameters":   func(c *ToolCall, _ *Approval) { c.Request.Params = map[string]any{"namespace": "checkout"} },
		"precondition": func(c *ToolCall, _ *Approval) { c.Request.Precondition += "0" },
		"id":           func(c *ToolCall, _ *Approval) { c.ID = uuid.NewString() },
		"actor":        func(c *ToolCall, _ *Approval) { c.Request.Identity = "user:mallory" },
		"origin":       func(c *ToolCall, _ *Approval) { c.Request.Origin = "task_run:8" },
	} {
		t.Run(name, func(t *testing.T) {
			call, a := h.standingCall(hub, on)
			call = h.signed(hub, call, a)
			change(&call, a)
			before := on.executed()
			require.ErrorContains(t, h.sendAnyway(hub, on, call), "not signed by Marmot")
			assert.Equal(t, before, on.executed())
		})
	}
}

// One standing approval sent many times at once, over the connection and through another replica, runs once.
func TestAStandingApprovalSentManyTimesAtOnceRunsOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub, other := h.startHub(), h.startHub()
	on := h.serveToolsWith(hub, true, standingPolicy, standingSpecs())
	call, a := h.standingCall(hub, on)
	call = h.signed(hub, call, a)
	var ran atomic.Int32
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			from := hub
			if i%2 == 1 {
				from = other
			}
			if _, _, err := from.ExecuteTool(h.ctx, call); err == nil {
				ran.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, ran.Load())
	assert.Equal(t, 1, on.executed())
	n, err := VerifyAuditLog(on.auditPath)
	require.NoError(t, err)
	assert.Positive(t, n)
}

// A standing approval stays used over a restart of the runner, whether its change ended, failed or was cut off after its intent.
func TestAStandingApprovalIsNotUsedAgainAfterARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	for name, fail := range map[string]error{"ended": nil, "failed": errors.New("it broke")} {
		t.Run(name, func(t *testing.T) {
			first := h.serveToolsWith(hub, true, standingPolicy, standingSpecs())
			call, a := h.standingCall(hub, first)
			call = h.signed(hub, call, a)
			first.runner.fail = fail
			_, receipt, err := hub.ExecuteTool(h.ctx, call)
			require.Equal(t, fail == nil, err == nil, "%v", err)
			require.NotNil(t, receipt)
			assert.Equal(t, ApprovalRuleStanding, receipt.ApprovalRule, "a failed one says so too")
			require.NotNil(t, receipt.Standing)
			first.stop()
			<-first.stopped
			_ = first.audit.Close()

			audit, err := OpenAuditLog(first.auditPath)
			require.NoError(t, err)
			t.Cleanup(func() { _ = audit.Close() })
			policy := loadApprovalsPolicy(t, strings.ReplaceAll(standingPolicy, "SOURCE", first.source))
			second := newFakePluginTools()
			second.specs = standingSpecs()
			owner := Owner{Type: string(first.principal.Type()), ID: first.principal.ID()}
			require.Eventually(t, func() bool { return hub.localSession(first.source, owner) == nil }, 5*time.Second, 20*time.Millisecond)
			h.serveWith(h.enroller(hub), hub, first.principal, sessionCredential, first.source, &fakeQuerier{}, func(o *ServeOptions) {
				o.AllowTools, o.PluginTools, o.Policy, o.AuditLog = true, second, policy, audit
			})
			require.ErrorContains(t, h.sendAnyway(hub, first, call), "already been used")
			_, executes := second.calls()
			assert.Zero(t, executes)
		})
	}
}

// What the plugin says the second time decides, whatever it said the first.
func TestThePluginIsAskedAgainWhichTargetAStandingApprovalWouldChange(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	for name, onPlan := range map[string]func(context.Context, *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error){
		"another target": func(_ context.Context, p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
			p.Target = "deployment/checkout/api"
			return p, nil
		},
		"no target": func(_ context.Context, p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
			p.Target = ""
			return p, nil
		},
		"no plan": func(context.Context, *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) { return nil, nil },
		"an error": func(context.Context, *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
			return nil, errors.New("not now")
		},
		"a password": func(_ context.Context, p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
			p.Target += "/s3cret"
			return p, nil
		},
		"a trailing line": func(_ context.Context, p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
			p.Target += "\n"
			return p, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			on, plugin := h.shiftyServer(hub, standingPolicy)
			call, a := h.standingCall(hub, on)
			call = h.signed(hub, call, a)
			plugin.onPlan = onPlan
			_, receipt, err := hub.ExecuteTool(h.ctx, call)
			assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
			assert.Nil(t, receipt)
			assert.NotContains(t, err.Error(), "s3cret")
			assert.Zero(t, on.executed())
			entries := readAuditLog(t, on.auditPath)
			assert.Equal(t, AuditRefused, entries[len(entries)-1].Event)
			plugin.onPlan = nil
			_, _, err = hub.ExecuteTool(h.ctx, call)
			require.NoError(t, err, "it was not used up by that")
		})
	}

	t.Run("a manifest that changes before the execute", func(t *testing.T) {
		on, plugin := h.shiftyServer(hub, standingPolicy)
		call, a := h.standingCall(hub, on)
		call = h.signed(hub, call, a)
		plugin.executeSpecs = standingSpecs()
		plugin.executeSpecs[1].Version = 2
		_, _, err := hub.ExecuteTool(h.ctx, call)
		require.ErrorContains(t, err, "asked against manifest")
		plugin.executeSpecs = nil
		_, _, err = hub.ExecuteTool(h.ctx, call)
		require.NoError(t, err, "and with the right one it runs, once")
	})

	t.Run("one that never answers", func(t *testing.T) {
		on, plugin := h.shiftyServer(hub, standingPolicy)
		call, a := h.standingCall(hub, on)
		call = h.signed(hub, call, a)
		plugin.onPlan = func(ctx context.Context, _ *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithTimeout(h.ctx, 500*time.Millisecond)
		defer cancel()
		_, _, err := hub.ExecuteTool(ctx, call)
		assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
		require.Eventually(t, func() bool {
			entries := readAuditLog(t, on.auditPath)
			return entries[len(entries)-1].Event == AuditRefused
		}, 5*time.Second, 10*time.Millisecond)
		assert.Zero(t, on.executed())
	})

	t.Run("one that names another target only once it has run is written down as that one", func(t *testing.T) {
		on, plugin := h.shiftyServer(hub, standingPolicy)
		call, a := h.standingCall(hub, on)
		call = h.signed(hub, call, a)
		plugin.onExecute = func(r *pluginsdk.ToolResult) *pluginsdk.ToolResult { r.Target = "deployment/checkout/api"; return r }
		_, receipt, err := hub.ExecuteTool(h.ctx, call)
		require.NoError(t, err)
		assert.Equal(t, "deployment/checkout/api", receipt.Target)
		assert.Equal(t, "deployment/payments/api", receipt.Standing.Target)
		entries := readAuditLog(t, on.auditPath)
		assert.Equal(t, "deployment/payments/api", entries[len(entries)-2].Target)
		assert.Equal(t, "deployment/checkout/api", entries[len(entries)-1].Target)
	})
}

// The date is looked at again after the plugin has named its target, however long that took.
func TestAStandingApprovalThatEndsWhileThePluginIsAskedIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	on, plugin := h.shiftyServer(hub, standingPolicy)
	call, a := h.standingCall(hub, on)
	a.ExpiresAt = time.Now().Add(2 * time.Second).Truncate(time.Second)
	a.Standing.Until = a.ExpiresAt
	call = h.signed(hub, call, a)
	plugin.onPlan = func(_ context.Context, p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
		time.Sleep(time.Until(a.ExpiresAt) + 100*time.Millisecond)
		return p, nil
	}
	_, _, err := hub.ExecuteTool(h.ctx, call)
	require.ErrorContains(t, err, "expired")
	assert.Zero(t, on.executed())
}

// Two people asked for under a name the pipeline had before still count, and so does who may approve there.
func TestAStandingApprovalIsHeldToTheRulesOfFormerNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	two := 2
	for name, tc := range map[string]struct {
		former []SourcePolicy
		want   string
	}{
		"two people under the last name":      {[]SourcePolicy{{Tools: map[string]ToolPolicy{"rollout_restart": {Approvals: &two}}}}, "wants 2 people"},
		"two people under the one before":     {[]SourcePolicy{{Tools: map[string]ToolPolicy{"rollout_restart": {}}}, {Tools: map[string]ToolPolicy{"rollout_restart": {Approvals: &two}}}}, "wants 2 people"},
		"only bob under a name it had before": {[]SourcePolicy{{Tools: map[string]ToolPolicy{"rollout_restart": {Approvers: []string{"bob"}}}}}, "the approval has 0"},
	} {
		t.Run(name, func(t *testing.T) {
			on := h.serveToolsWith(hub, true, standingPolicy, standingSpecs(), func(o *ServeOptions) {
				source := o.Sources[0].Name
				sp := o.Policy.Sources[source]
				sp.Former = tc.former
				o.Policy.Sources[source] = sp
			})
			call, a := h.standingCall(hub, on)
			require.ErrorContains(t, h.sendAnyway(hub, on, h.signed(hub, call, a)), tc.want)
			assert.Zero(t, on.executed())
		})
	}
}

// Marmot stops waiting at each step of a call on a standing approval. Before the intent nothing reaches the plugin's execute, after it the log says it failed, and it is never run again.
func TestAStopAtEachStepOfAStandingCall(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	for _, step := range []string{"while the target is asked for", "once the target is named", "while the plugin starts", "in the middle"} {
		t.Run(step, func(t *testing.T) {
			on, plugin := h.shiftyServer(hub, standingPolicy)
			call, a := h.standingCall(hub, on)
			call = h.signed(hub, call, a)
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			stop := func(running context.Context) { cancel(); <-running.Done() }
			switch step {
			case "while the target is asked for":
				plugin.onPlan = func(ctx context.Context, _ *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
					stop(ctx)
					return nil, ctx.Err()
				}
			case "once the target is named":
				plugin.onPlan = func(ctx context.Context, p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
					stop(ctx)
					return p, nil
				}
			case "while the plugin starts":
				plugin.starting = stop
			case "in the middle":
				plugin.during = func(ctx context.Context, _ string) {
					if plans, _ := plugin.calls(); plans > 1 {
						stop(ctx)
					}
				}
				plugin.fail = context.Canceled
			}
			_, _, err := hub.ExecuteTool(ctx, call)
			assert.Equal(t, codes.Canceled, status.Code(err))
			want := AuditRefused
			if step == "in the middle" {
				want = AuditToolExecute
			}
			var last AuditEntry
			require.Eventually(t, func() bool {
				entries := readAuditLog(t, on.auditPath)
				last = entries[len(entries)-1]
				return last.Event == want
			}, 5*time.Second, 10*time.Millisecond)
			intents := 0
			for _, e := range readAuditLog(t, on.auditPath) {
				if e.Event == AuditToolIntent {
					intents++
				}
			}
			if step != "in the middle" {
				assert.Zero(t, intents)
				assert.Zero(t, on.executed())
				return
			}
			assert.Equal(t, 1, intents)
			assert.NotEmpty(t, last.Error)
			assert.Equal(t, a.Standing.RuleID, last.StandingRule)
			ran := on.executed()
			plugin.during, plugin.fail = nil, nil
			require.ErrorContains(t, h.sendAnyway(hub, on, call), "already been used")
			assert.Equal(t, ran, on.executed())
		})
	}
}

// The approval of a Marmot that was taken over, with both its keys: over every policy and tool here, whatever runs on a forged standing approval also runs on a forged ordinary one that names the same single person, and never the other way about.
func TestAForgedStandingApprovalReachesNoFurtherThanAForgedOrdinaryOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	specs := standingSpecs()
	standingRan, ordinaryOnly := 0, map[string]bool{}
	for policy, change := range map[string][2]string{
		"as it is":              {"", ""},
		"no standing approvals": {"  standing: true\n", ""},
		"no sole admin":         {"  sole_admin: true\n", ""},
		"two people":            {"rollout_restart: {}", "rollout_restart: {approvals: 2}"},
		"only bob approves":     {"rollout_restart: {}", "rollout_restart: {approvers: [bob]}"},
		"another actor":         {"rollout_restart: {}", `rollout_restart: {actors: ["user:bob"]}`},
		"another origin":        {"rollout_restart: {}", `rollout_restart: {origins: ["editor"]}`},
		"other values":          {"rollout_restart: {}", "rollout_restart: {params: {namespace: {values: [checkout]}}}"},
		"not on the list":       {"      rollout_restart: {}\n", ""},
		"another key pinned":    {"  max_age: 15m\n", "  max_age: 15m\n  key_fingerprint: sha256:" + strings.Repeat("0", 64) + "\n"},
	} {
		on := h.serveToolsWith(hub, true, strings.Replace(standingPolicy, change[0], change[1], 1), specs)
		for _, tool := range []string{"scale", "rollout_restart", "purge", "drop", "failover"} {
			for _, target := range []string{"deployment/payments/api", "deployment/checkout/api"} {
				ask := func() ToolCall {
					call := on.call(tool, map[string]any{"namespace": "payments"})
					if tool == "scale" {
						call.Request.Params["replicas"] = 3
					}
					call.ManifestDigest = pluginsdk.ManifestDigest(specs)
					on.runner.mu.Lock()
					call.Request.Precondition = strconv.Itoa(on.runner.version)
					on.runner.mu.Unlock()
					return call
				}
				standing := standingApproval()
				standing.Standing.Target = target
				ordinary := &Approval{ExpiresAt: standing.ExpiresAt, Approvers: approversOf([]testApprover{alice})}
				byStanding := h.forged(hub, on, ask(), standing) == nil
				byOrdinary := h.forged(hub, on, ask(), ordinary) == nil
				what := policy + ", " + tool + " on " + target
				if byStanding {
					standingRan++
					assert.True(t, byOrdinary, what)
				} else if byOrdinary {
					ordinaryOnly[tool] = true
				}
			}
		}
	}
	assert.Positive(t, standingRan)
	for _, tool := range []string{"scale", "rollout_restart", "purge", "drop", "failover"} {
		assert.True(t, ordinaryOnly[tool], "%s runs somewhere on an ordinary one alone", tool)
	}
}
