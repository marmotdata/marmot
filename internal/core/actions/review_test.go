package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

func names(as []Account) []string {
	out := []string{}
	for _, a := range as {
		out = append(out, a.Username)
	}
	return out
}

// record is the approver record in the last approval's log entry, checked to be the one the proposal shows.
func (h *harness) record(id string) ApproverRecord {
	h.t.Helper()
	var got struct {
		Approvers ApproverRecord `json:"approvers"`
	}
	for _, e := range h.events(id) {
		if e.Kind == EventApproved {
			got.Approvers = ApproverRecord{}
			require.NoError(h.t, json.Unmarshal(e.Detail, &got))
		}
	}
	shown := h.reload(id).ApproverRecord
	require.NotNil(h.t, shown)
	assert.Equal(h.t, got.Approvers, *shown, "a reader sees on the change what the log says")
	return got.Approvers
}

func TestAnApprovalIsForThePlanThePersonRead(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	seen := h.reload(p.ID)
	require.NotEmpty(t, seen.Version)
	h.hub.plan = func(pl *pluginsdk.ToolPlan) { pl.Summary, pl.Diff = "something else entirely", "- a\n+ b" }
	re, err := h.Replan(ctx, h.person("bob"), p.ID)
	require.NoError(t, err)
	assert.NotEqual(t, seen.Version, re.Version)

	for _, version := range []string{seen.Version, "", "x"} {
		_, err = h.Service.Approve(ctx, h.person("alice"), p.ID, version, "")
		require.ErrorIs(t, err, ErrPlanAgain)
		require.ErrorIs(t, err, ErrPlanChanged)
	}
	assert.Zero(t, h.executes())
	assert.Empty(t, h.reload(p.ID).Approvals)
	got, err := h.Service.Approve(ctx, h.person("alice"), p.ID, re.Version, "")
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	assert.Equal(t, re.Plan.Precondition, h.hub.executes[0].Request.Precondition)

	t.Run("a second approver may have read it before the first approved", func(t *testing.T) {
		h.hub.plan = nil
		p := h.propose(h.request("bob", "delete_deployment"))
		_, err := h.Service.Approve(ctx, h.person("admin"), p.ID, p.Version, "")
		require.NoError(t, err)
		got, err := h.Service.Approve(ctx, h.person("alice"), p.ID, p.Version, "")
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	})
	t.Run("planning again drops the approvals given", func(t *testing.T) {
		p := h.propose(h.request("bob", "delete_deployment"))
		_, err := h.approve("admin", p.ID)
		require.NoError(t, err)
		re, err := h.Replan(ctx, h.person("bob"), p.ID)
		require.NoError(t, err)
		assert.Empty(t, re.Approvals)
		got, err := h.approve("alice", p.ID)
		require.NoError(t, err)
		assert.Equal(t, StatusApproving, got.Status)
	})
	t.Run("everything shown and everything that runs is in it", func(t *testing.T) {
		base := func() *Proposal {
			return &Proposal{ID: "1", Params: map[string]any{"n": 1}, Risk: 1, Reversibility: "reversible", ManifestDigest: "d", ApprovalRule: RuleApprovers, Plan: &Plan{Summary: "s", Precondition: "1"}}
		}
		was, err := versionOf(base())
		require.NoError(t, err)
		for name, change := range map[string]func(*Proposal){
			"plan": func(p *Proposal) { p.Plan.Summary = "t" }, "diff": func(p *Proposal) { p.Plan.Diff = "x" }, "warnings": func(p *Proposal) { p.Plan.Warnings = []string{"w"} },
			"precondition": func(p *Proposal) { p.Plan.Precondition = "2" }, "manifest": func(p *Proposal) { p.ManifestDigest = "e" }, "parameters": func(p *Proposal) { p.Params["n"] = 2 },
			"risk": func(p *Proposal) { p.Risk = 2 }, "rule": func(p *Proposal) { p.ApprovalRule = RuleTwoPeople }, "approvals": func(p *Proposal) { p.approvalsFloor = 2 },
			"another change": func(p *Proposal) { p.ID = "2" },
		} {
			p := base()
			change(p)
			got, err := versionOf(p)
			require.NoError(t, err)
			assert.NotEqual(t, was, got, name)
		}
	})
}

func TestAnUndoThatMayHaveRunIsNotAskedForAgain(t *testing.T) {
	for code, answer := range map[string]func() (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error){
		CodeOutcomeUnknown: func() (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
			return nil, nil, status.Error(codes.Unavailable, "transport is closing")
		},
		CodeReceiptUnverified: func() (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
			return nil, nil, pluginserve.ErrReceiptNotVerified
		},
	} {
		t.Run(code, func(t *testing.T) {
			h := newHarness(t)
			ctx := t.Context()
			p := h.propose(h.request("bob", "scale"))
			_, err := h.approve("alice", p.ID)
			require.NoError(t, err)
			h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) { return answer() }
			u, err := h.Undo(ctx, h.person("alice"), p.ID)
			require.NoError(t, err)
			got, err := h.approve("alice", u.ID)
			require.NoError(t, err)
			require.Equal(t, code, got.ErrorCode)

			_, err = h.Undo(ctx, h.person("alice"), p.ID)
			require.ErrorIs(t, err, ErrNotUndoable)
			require.ErrorContains(t, err, "may already have run")
			assert.False(t, h.reload(p.ID).Undoable)
			assert.Equal(t, 2, h.executes(), "the change and one undo")

			// An undo that is known to have failed gives its place back.
			h.exec(`UPDATE task_action_proposals SET error_code = 'failed' WHERE id = $1`, u.ID)
			_, err = h.Undo(ctx, h.person("alice"), p.ID)
			require.NoError(t, err)
		})
	}
}

func TestUndoAndReplanNeedPermissionToUseToolsNow(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.hub.policy("label", func(s *pluginserve.ToolSummary) { s.Approvals = 0 })
	overMCP := h.request("bob", "label")
	overMCP.Origin = Origin(OriginMCPCall, uuid.NewString())
	ran := h.propose(overMCP)
	require.Equal(t, StatusSucceeded, ran.Status)
	waits := h.propose(h.request("bob", "scale"))
	bob := h.person("bob")
	h.exec(`DELETE FROM user_roles WHERE user_id = $1`, h.users["bob"].ID)

	_, err := h.Undo(ctx, bob, ran.ID)
	require.ErrorContains(t, err, "permission")
	_, err = h.Replan(ctx, bob, waits.ID)
	require.ErrorContains(t, err, "permission")
	_, err = h.Propose(ctx, h.request("bob", "scale"))
	require.ErrorContains(t, err, "may no longer use tools", "his request still carries the role he had")
	assert.Equal(t, 1, h.executes())

	_, err = h.Replan(ctx, h.person("alice"), waits.ID)
	require.ErrorContains(t, err, "cannot be planned again", "alice may, and it would still act as bob")
	undo, err := h.Undo(ctx, h.person("alice"), ran.ID)
	require.NoError(t, err, "what bob did can be undone after he has gone")
	assert.Equal(t, StatusSucceeded, undo.Status, undo.Error)
}

func TestAChangeIsNotRunForSomeoneWhoHasGone(t *testing.T) {
	account := uuid.NewString()
	for name, gone := range map[string]func(*harness){
		"deactivated":           func(h *harness) { h.deactivate("bob") },
		"no longer uses tools":  func(h *harness) { h.exec(`DELETE FROM user_roles WHERE user_id = $1`, h.users["bob"].ID) },
		"a task's account gone": func(h *harness) { h.exec(`UPDATE service_accounts SET active = false WHERE id = $1`, account) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			req := h.request("bob", "scale")
			if name == "a task's account gone" {
				h.exec(`INSERT INTO service_accounts (id, name) VALUES ($1, 'on-call')`, account)
				h.exec(`INSERT INTO service_account_roles (service_account_id, role_id) SELECT $1, id FROM roles WHERE name = 'user'`, account)
				req.By = auth.NewServiceAccountPrincipal(account, "on-call", []string{"user"}, []string{"tool:use", "assets:view"})
			}
			ok := h.propose(req)
			req.Params["replicas"] = float64(5)
			p := h.propose(req)
			got, err := h.approve("alice", ok.ID)
			require.NoError(t, err)
			require.Equal(t, StatusSucceeded, got.Status, got.Error)
			gone(h)
			got, err = h.approve("alice", p.ID)
			require.NoError(t, err)
			assert.Equal(t, StatusRefused, got.Status)
			assert.Contains(t, got.Error, "no longer active")
			assert.Equal(t, 1, h.executes())
			h.logVerifies()
		})
	}
}

// Each of these is something an admin can do to get a destructive change through. None is stopped, and each is there to see on the change and in the log.
func TestWhoCouldApproveIsRecordedWhateverTheRule(t *testing.T) {
	ctx := context.Background()
	t.Run("an account made to give the second approval", func(t *testing.T) {
		h := newHarness(t)
		onlyAdmin(h)
		h.hub.served.Policy.SoleAdmin = true
		p := h.propose(h.request("bob", "delete_deployment"))
		assert.Contains(t, h.detail(p.ID, EventProposed), "may_approve")
		h.addUser("puppet", "admin")
		h.exec(`UPDATE users SET created_at = '2030-01-02' WHERE username = 'puppet'`)
		live := h.reload(p.ID).ApproverRecord
		require.NotNil(t, live, "it is there before anyone approves")
		assert.Equal(t, []string{"puppet"}, names(live.Joined))
		_, err := h.Replan(ctx, h.person("admin"), p.ID)
		require.NoError(t, err)
		_, err = h.approve("admin", p.ID)
		require.NoError(t, err)
		got, err := h.approve("puppet", p.ID)
		require.NoError(t, err)
		require.Equal(t, StatusSucceeded, got.Status)
		assert.Equal(t, RuleTwoPeople, got.ApprovalRule)
		h.deactivate("puppet")
		rec := h.record(p.ID)
		assert.Equal(t, []string{"admin"}, names(rec.WhenPlanned))
		require.Equal(t, []string{"puppet"}, names(rec.Joined), "planning it again does not hide who joined")
		assert.Equal(t, 2030, rec.Joined[0].CreatedAt.Year())
		assert.Empty(t, rec.Deactivated, "it stays as it was when they approved")
	})
	t.Run("an approver who lost the role before it was asked for", func(t *testing.T) {
		h := newHarness(t)
		onlyAdmin(h)
		h.addUser("dave", "admin")
		h.hub.served.Policy.SoleAdmin = true
		h.exec(`DELETE FROM user_roles WHERE user_id = $1`, h.users["dave"].ID)
		p := h.propose(h.request("bob", "delete_deployment"))
		_, err := h.Approve(ctx, h.person("admin"), p.ID, "payments/api")
		require.NoError(t, err)
		assert.Contains(t, names(h.record(p.ID).Others), "dave")
	})
	t.Run("only a destructive change", func(t *testing.T) {
		h := newHarness(t)
		p := h.propose(h.request("bob", "scale"))
		_, err := h.approve("alice", p.ID)
		require.NoError(t, err)
		assert.Nil(t, h.reload(p.ID).ApproverRecord)
	})
}

func TestALogWhoseEndIsGoneDoesNotVerify(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	_, err = h.pool.Exec(ctx, `TRUNCATE task_action_events`)
	require.ErrorContains(t, err, "append-only")
	verify := func(noted LogHead) *LogVerification {
		v, err := h.VerifyLog(ctx, noted)
		require.NoError(t, err)
		return v
	}
	whole := verify(LogHead{})
	require.True(t, whole.Valid, whole.Problem)
	noted := LogHead{Entries: whole.Entries, Head: whole.Head}
	require.NoError(t, h.logEvent(ctx, Entry{Kind: EventRead, Actor: "user:bob"}))
	assert.True(t, verify(noted).Valid, "a longer log still holds what was noted")

	// A read belongs to no change, so only a noted head shows that its entry went.
	later := verify(LogHead{})
	cut := func(where string) {
		h.exec(`ALTER TABLE task_action_events DISABLE TRIGGER USER`)
		h.exec(`DELETE FROM task_action_events WHERE ` + where)
		h.exec(`ALTER TABLE task_action_events ENABLE TRIGGER USER`)
	}
	cut(fmt.Sprint("seq = ", later.Entries))
	assert.True(t, verify(LogHead{}).Valid)
	v := verify(LogHead{Entries: later.Entries, Head: later.Head})
	assert.False(t, v.Valid)
	assert.Contains(t, v.Problem, "removed from its end")

	cut("seq > 1")
	v = verify(LogHead{})
	assert.False(t, v.Valid)
	assert.Contains(t, v.Problem, "its last entry is proposed")
	assert.Nil(t, v.BrokenAt)

	cut("true")
	h.propose(h.request("bob", "scale"))
	v = verify(LogHead{})
	assert.False(t, v.Valid)
	assert.Contains(t, v.Problem, "nothing about it")

	h.exec(`DELETE FROM task_action_proposals WHERE id = $1`, p.ID)
	assert.True(t, verify(LogHead{}).Valid, "a chain and its changes rebuilt together hold")
	v = verify(LogHead{Entries: 1, Head: noted.Head})
	assert.False(t, v.Valid, "but not against a head noted before")
	assert.Contains(t, v.Problem, "rebuilt")
}

func TestPausingIsOpenToKeysAndResumingIsNot(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	ci := auth.NewServiceAccountPrincipal(uuid.NewString(), "ci", []string{"admin"}, nil)
	set, err := h.Pause(ctx, ci, "incident")
	require.NoError(t, err)
	assert.True(t, set.Paused)
	_, err = h.Pause(ctx, h.principal("alice"), "")
	require.ErrorIs(t, err, ErrNotAllowed)

	admin := h.person("admin")
	_, err = h.Resume(ctx, Person{}, "")
	require.ErrorIs(t, err, ErrNotSignedIn)
	_, err = h.Resume(asAssistant(ctx), admin, "")
	require.ErrorIs(t, err, ErrNotSignedIn)
	_, err = h.Resume(ctx, h.person("alice"), "")
	require.ErrorIs(t, err, ErrNotAllowed)
	h.addUser("dave", "admin")
	dave := h.person("dave")
	h.deactivate("dave")
	_, err = h.Resume(ctx, dave, "")
	require.ErrorIs(t, err, ErrNotAllowed)
	now, err := h.Settings(ctx)
	require.NoError(t, err)
	assert.True(t, now.Paused)
	set, err = h.Resume(ctx, admin, "over")
	require.NoError(t, err)
	assert.False(t, set.Paused)
	assert.Equal(t, "user:admin", set.UpdatedBy)
}

func TestTextThatShowsAsBlankIsRefused(t *testing.T) {
	for _, s := range []string{"prod\u3164", "prod\u2800", "prod\u115f", "prod\u1160", "prod\uffa0", "prod\u034f", "prod\ufe0f", "\ufe0fprod", "prod\u00a0", "\u3000prod", "prod\u200b", "a\x00"} {
		_, bad := hasHidden(map[string]any{"v": s})
		assert.True(t, bad, "%+q", s)
		_, bad = hasHidden(map[string]any{"v": []any{"ok", s}})
		assert.True(t, bad, "%+q in a list", s)
	}
	for _, s := range []string{"prod", "Déjà vu", "東京　本社", "Прод", "❤️ done", "1️⃣ first", "👩‍💻", "می‌خواهم", "10 000", "a b"} {
		_, bad := hasHidden(map[string]any{"v": s})
		assert.False(t, bad, "%q is ordinary", s)
	}
}

func TestAnApproverIsWarnedOfWhatIsNotWhatItLooksLike(t *testing.T) {
	h := newHarness(t)
	req := h.request("bob", "label")
	req.Params["value"] = "\u0440rod"
	p := h.propose(req)
	assert.Equal(t, []string{"\"\u0440rod\" in the parameter value mixes Cyrillic and Latin letters, which can look alike."}, p.Plan.Warnings)

	h.hub.plan = func(pl *pluginsdk.ToolPlan) { pl.Target, pl.Diff = "deployment/p\u0430yments/api\u3164", "+ \u0430pi" }
	p = h.propose(h.request("bob", "scale"))
	require.Len(t, p.Plan.Warnings, 3)
	assert.Contains(t, p.Plan.Warnings[0], "in the target")
	assert.Contains(t, p.Plan.Warnings[1], "show as blank")
	assert.Contains(t, p.Plan.Warnings[2], "in the diff")

	for _, s := range []string{"東京prod", "Прод сервер prod", "naïve café", "σ-algebra", "5µs"} {
		assert.Empty(t, mixedWords(s), s)
	}
	var many string
	for i := range 9 {
		many += fmt.Sprintf(" \u0430pi%d", i)
	}
	w := readingWarnings(&Proposal{Plan: &Plan{Summary: many}})
	require.Len(t, w, maxReadingWarnings+1)
	assert.Contains(t, w[maxReadingWarnings], "left out 4 more")
}

func TestWarningsLeftOutAreCounted(t *testing.T) {
	var in []string
	for i := range 25 {
		in = append(in, fmt.Sprint("warning ", i))
	}
	in[0] = string(make([]byte, 0)) + fmt.Sprintf("%0600d", 1)
	pl := planOf(&pluginsdk.ToolPlan{Warnings: in})
	require.Len(t, pl.Warnings, maxWarnings+1)
	assert.Equal(t, "Marmot left out 5 more warnings.", pl.Warnings[maxWarnings])
	assert.Contains(t, pl.Warnings[0], "(cut short)")
	assert.Len(t, planOf(&pluginsdk.ToolPlan{Warnings: in[5:]}).Warnings, maxWarnings)
	pl = planOf(&pluginsdk.ToolPlan{Summary: fmt.Sprintf("%02000d", 1), Target: fmt.Sprintf("%0600d", 1)})
	assert.Len(t, pl.Warnings, 2)
}

func TestAnUndoIsTheToolsDeclaredInverse(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	wrong := &pluginsdk.ToolRequest{Tool: "delete_deployment", Params: map[string]any{"namespace": "payments", "name": "api"}}
	h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		res, r, err := h.hub.done(call)
		res.Undo = wrong
		return res, r, err
	}
	p, err := h.approve("alice", h.propose(h.request("bob", "scale")).ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, p.Status)
	assert.Nil(t, p.Result.Undo)
	assert.False(t, p.Undoable)
	assert.Contains(t, p.Result.Warnings[0], "not the one it declares")

	// One already saved is held to it too.
	h.exec(`UPDATE task_action_proposals SET result = jsonb_set(result, '{undo}', '{"action":"delete_deployment","params":{"namespace":"payments","name":"api"}}') WHERE id = $1`, p.ID)
	_, err = h.Undo(ctx, h.person("alice"), p.ID)
	require.ErrorIs(t, err, ErrNotUndoable)
	require.ErrorContains(t, err, "does not say")
}

func TestAnUndoTheDatabaseCannotHoldDoesNotLoseTheOutcome(t *testing.T) {
	for _, bad := range []string{"a\x00b", "a\xffb"} {
		h := newHarness(t)
		h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
			res, r, err := h.hub.done(call)
			res.Undo.Params["name"] = bad
			return res, r, err
		}
		got, err := h.approve("alice", h.propose(h.request("bob", "scale")).ID)
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status)
		assert.Nil(t, got.Result.Undo)
		assert.Contains(t, got.Result.Warnings[0], "cannot keep")
	}
}

type orPeople struct{ RolePeople }

func (orPeople) Approvable(context.Context, string, func(any) string) (string, error) {
	return `false OR true`, nil
}

func TestAnotherAccessSystemsConditionStaysInItsPlace(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	_, err := h.Reject(ctx, h.person("alice"), p.ID, "")
	require.NoError(t, err)
	h.deps.People = orPeople{}
	for _, name := range []string{"admin", "carol"} {
		_, n, err := h.List(ctx, h.principal(name), Filter{Waiting: true})
		require.NoError(t, err)
		assert.Zero(t, n, "a rejected change waits for nobody")
	}
}

// Whatever state a change is in, and whatever is switched off, someone it is not for hears only that there is no such change.
func TestAChangeTellsNothingToSomeoneItIsNotFor(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	carol := h.person("carol")
	ask := func(id string) {
		t.Helper()
		_, approve := h.Approve(ctx, carol, id, "")
		_, reject := h.Reject(ctx, carol, id, "")
		_, replan := h.Replan(ctx, carol, id)
		_, undo := h.Undo(ctx, carol, id)
		for name, err := range map[string]error{"approve": approve, "reject": reject, "replan": replan, "undo": undo} {
			require.Equal(t, ErrNotFound, err, name)
		}
	}
	p := h.propose(h.request("bob", "scale"))
	ask(p.ID)
	h.switches.set("scale", false)
	ask(p.ID)
	h.switches.set("scale", true)
	_, err := h.Pause(ctx, h.principal("admin"), "")
	require.NoError(t, err)
	ask(p.ID)
	_, err = h.Resume(ctx, h.person("admin"), "")
	require.NoError(t, err)
	assert.Equal(t, StatusPending, h.reload(p.ID).Status)
	_, err = h.approve("alice", p.ID)
	require.NoError(t, err)
	ask(p.ID)
	assert.Contains(t, kinds(h.events(p.ID)), EventApprovalRefused, "that she tried is in the log")
	_, err = h.Service.Approve(ctx, carol, uuid.NewString(), "x", "")
	require.Equal(t, ErrNotFound, err)
}

// Deactivating the second person exactly while the last approval lands never leaves one person's approval counting for two.
func TestDeactivatingSomeoneAsTheLastApprovalLands(t *testing.T) {
	h := newHarness(t)
	h.addUser("dave", "admin")
	h.hub.served.Policy.SoleAdmin = true
	for i := range 20 {
		h.exec(`UPDATE users SET active = true`)
		req := h.request("bob", "delete_deployment")
		req.Params["name"] = fmt.Sprintf("api-%d", i)
		p := h.propose(req)
		_, err := h.approve("dave", p.ID)
		require.NoError(t, err)
		admin, before := h.person("admin"), h.executes()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.Approve(context.Background(), admin, p.ID, p.Version, confirmName(p))
			done <- err
		}()
		time.Sleep(time.Duration(i%8) * 500 * time.Microsecond)
		h.deactivate("dave", "alice")
		err = <-done
		if h.executes() > before {
			require.Len(t, h.hub.executes[before].Approval.Approvers, 2, "one person ran it: %v", err)
		}
	}
	h.logVerifies()
}
