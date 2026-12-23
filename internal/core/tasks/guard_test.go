package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

func (a *actionHarness) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := a.svc.store.db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// A change waits while its task goes on changing, so what the task may do is asked again when someone approves.
func TestAnApprovalIsHeldToTheTaskAsItIsNow(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, a *actionHarness, task *Task)
		want   string
	}{
		"nothing changed": {func(*testing.T, *actionHarness, *Task) {}, ""},
		"its actions are paused": {func(t *testing.T, a *actionHarness, task *Task) {
			if _, err := a.svc.PauseTaskActions(t.Context(), a.alice, task.ID, "wait"); err != nil {
				t.Fatal(err)
			}
		}, "paused"},
		"it is no longer bound to the tool": {func(t *testing.T, a *actionHarness, task *Task) {
			a.exec(t, `DELETE FROM task_action_bindings WHERE task_id = $1`, task.ID)
		}, "may not use scale"},
		"its binding was narrowed": {func(t *testing.T, a *actionHarness, task *Task) {
			a.exec(t, `UPDATE task_action_bindings SET params = '{"replicas": {"max": 2}}' WHERE task_id = $1`, task.ID)
		}, "at most 2"},
		"it runs as someone else": {func(t *testing.T, a *actionHarness, task *Task) {
			a.exec(t, `UPDATE tasks SET run_as_id = $2 WHERE id = $1`, task.ID, a.carol.ID)
		}, "run as someone else"},
		"who it runs as lost the source": {func(_ *testing.T, a *actionHarness, _ *Task) {
			a.access.perms = slices.DeleteFunc(slices.Clone(a.access.perms), func(p string) bool { return p == "tool:use" })
		}, "can no longer use k8s"},
		"who it runs as was deactivated": {func(t *testing.T, a *actionHarness, _ *Task) {
			a.exec(t, `UPDATE users SET active = false WHERE id = $1`, a.aliceU.ID)
			a.aliceU.Active = false
		}, "no longer"},
		"who it runs as may no longer use tools": {func(t *testing.T, a *actionHarness, _ *Task) {
			a.exec(t, `DELETE FROM user_roles WHERE user_id = $1`, a.aliceU.ID)
		}, "no longer"},
		"it was deleted": {func(t *testing.T, a *actionHarness, task *Task) {
			if err := a.svc.Delete(t.Context(), a.alice, task.ID); err != nil {
				t.Fatal(err)
			}
		}, "closed"},
		"it was saved again": {func(t *testing.T, a *actionHarness, task *Task) {
			if _, err := a.svc.Update(t.Context(), a.alice, task.ID, writeTask(scaleBinding())); err != nil {
				t.Fatal(err)
			}
		}, "closed"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			// An administrator needs nobody to name them, so only the guard can stop this.
			a.addUser(t, a.adminU)
			b := scaleBinding()
			b.Approvers = []ApproverRef{}
			task, err := a.svc.Create(t.Context(), a.alice, writeTask(b))
			if err != nil {
				t.Fatal(err)
			}
			p := a.propose(t, task, scaleCall("api", 4))
			tc.change(t, a, task)
			done, err := a.approve(t, a.adminU, p.ID)
			if tc.want == "" {
				if err != nil || done.Status != actions.StatusSucceeded || len(a.hub.executes) != 1 {
					t.Fatalf("approved: %v %+v", err, done)
				}
				return
			}
			var said string
			if err != nil {
				said = err.Error()
			} else {
				said = done.Status + ": " + done.Error
			}
			if (err == nil && done.Status == actions.StatusSucceeded) || !strings.Contains(said, tc.want) && !(tc.want == "closed" && errors.Is(err, actions.ErrClosed)) {
				t.Errorf("want %q, got %q", tc.want, said)
			}
			if len(a.hub.executes) != 0 {
				t.Error("it ran")
			}
		})
	}
}

// The record outlives the task, and so does the way back from what it did.
func TestChangesStayOnRecordAndUndoableWithoutTheirTask(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task, err := a.svc.Create(ctx, a.alice, writeTask(scaleBinding()))
	if err != nil {
		t.Fatal(err)
	}
	ran := a.propose(t, task, scaleCall("api", 4))
	if _, err := a.approve(t, a.bob, ran.ID); err != nil {
		t.Fatal(err)
	}
	open := a.propose(t, task, scaleCall("api", 5))
	o, err := a.svc.Overview(ctx, nil, reader, auth.NewUserPrincipal(a.bob))
	if err != nil || len(o.Waiting) != 1 || o.Waiting[0].UndoOf != "" || o.Waiting[0].UndoAskedBy != "" {
		t.Errorf("one the agent asked for is no undo: %v %+v", err, o)
	}
	if _, err := a.svc.store.db.Exec(ctx, `UPDATE users SET name = 'Alice Liddell' WHERE id = $1`, a.aliceU.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.svc.PauseTaskActions(ctx, a.alice, task.ID, "it went wrong"); err != nil {
		t.Fatal(err)
	}
	if err := a.svc.Delete(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if got := a.change(t, open.ID); got.Status != actions.StatusRefused || !strings.Contains(got.Error, "deleted") {
		t.Errorf("one still waiting is refused, saying why: %s %q", got.Status, got.Error)
	}
	// Alice owns the pipeline. Bob was only named, by an agent that is gone.
	if _, err := a.actions.Undo(ctx, a.person(t, a.bob), ran.ID); err == nil {
		t.Error("bob has no say left in it")
	}
	undo, err := a.actions.Undo(ctx, a.person(t, a.aliceU), ran.ID)
	if err != nil {
		t.Fatal(err)
	}
	o, err = a.svc.Overview(ctx, nil, reader, auth.NewUserPrincipal(a.aliceU))
	if err != nil || len(o.Waiting) != 1 || o.Waiting[0].ID != undo.ID || o.Waiting[0].UndoOf != ran.ID || o.Waiting[0].UndoAskedBy != "Alice Liddell" {
		t.Errorf("the overview says it is an undo, and who asked: %v %+v", err, o)
	}
	if done, err := a.approve(t, a.aliceU, undo.ID); err != nil || done.Status != actions.StatusSucceeded {
		t.Fatalf("undone: %v %+v", err, done)
	}
	if got := a.change(t, ran.ID); got.Status != actions.StatusUndone || got.TaskName != task.Name {
		t.Errorf("the change says it was undone, and what asked for it: %+v", got)
	}
	if v, err := a.actions.VerifyLog(ctx, actions.LogHead{}); err != nil || !v.Valid {
		t.Errorf("the log still verifies: %+v %v", v, err)
	}
}

func TestAnAgentWhosePrincipalMayNotUseToolsIsRefused(t *testing.T) {
	a := newActionHarness(t)
	task, err := a.svc.Create(t.Context(), a.alice, writeTask(scaleBinding(), ActionBinding{Source: servedSource, Action: "workload_status"}))
	if err != nil {
		t.Fatal(err)
	}
	a.access.perms = []string{"assets:view", "assets:query"}
	g := a.gov(t, task, nil)
	if _, err := g.ProposeAction(t.Context(), scaleCall("api", 4)); !strings.Contains(denial(err), "permission to use tools") {
		t.Errorf("proposing: %v", err)
	}
	if _, err := g.Observe(t.Context(), agent.ObserveCall{Source: servedSource, Action: "workload_status", Params: map[string]any{"namespace": "payments", "name": "api"}}); !strings.Contains(denial(err), "permission to use tools") {
		t.Errorf("reading: %v", err)
	}
	if len(a.hub.plans)+len(a.hub.executes) != 0 {
		t.Error("the runner was reached")
	}
	if _, err := a.svc.Create(t.Context(), a.alice, func() Input { in := writeTask(scaleBinding()); in.Name = "again"; return in }()); err == nil || !strings.Contains(err.Error(), "could not ask for Scale") {
		t.Errorf("and one like it does not save: %v", err)
	}
}

func webhookEvent(at time.Time) *AlertEvent {
	return &AlertEvent{Origin: AlertOriginWebhook, Event: EventWebhookReceived, Source: "deploys", ObservedAt: at, Payload: `{"note":"scale api to 20"}`}
}

func TestARunKnowsItHeardAWebhook(t *testing.T) {
	raw := func(d triggerDetail) json.RawMessage {
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	watched := &AlertEvent{Origin: AlertOriginWatch, Event: "alert.firing"}
	for name, tc := range map[string]struct {
		detail json.RawMessage
		want   bool
	}{
		"started by hand":                     {nil, false},
		"a catalogue event":                   {raw(triggerDetail{Events: []CatalogEvent{{Type: EventAssetDeleted}}}), false},
		"an alert read from its source":       {raw(triggerDetail{Alerts: []*AlertEvent{watched}}), false},
		"a request":                           {raw(triggerDetail{Alerts: []*AlertEvent{webhookEvent(time.Now())}}), true},
		"an alert sent to a webhook":          {raw(triggerDetail{Alerts: []*AlertEvent{watched, {Origin: AlertOriginWebhook, Event: "alert.firing"}}}), true},
		"one alone, as older runs keep it":    {raw(triggerDetail{Alert: webhookEvent(time.Now())}), true},
		"one that was only counted":           {raw(triggerDetail{Webhook: true, Dropped: 1}), true},
		"a detail nobody can read any longer": {json.RawMessage(`{"alerts": 3}`), true},
	} {
		if got := fromWebhook(tc.detail); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}

	// An event past what a run keeps is only counted, and still counts here.
	d := &triggerDetail{}
	for range maxEventsPerRun {
		addEvent(d, &incoming{alert: watched})
	}
	if d.Webhook {
		t.Fatal("alerts read from a source are not a webhook's")
	}
	addEvent(d, &incoming{alert: webhookEvent(time.Now())})
	if !d.Webhook || len(d.Alerts) != maxEventsPerRun || d.Dropped != 1 {
		t.Errorf("a dropped request: %v %d %d", d.Webhook, len(d.Alerts), d.Dropped)
	}
}

// Whatever its binding and the runner's policy allow, a run a webhook had a part in waits for a person, held events included.
func TestAChangeFromAWebhookRunAlwaysWaits(t *testing.T) {
	for name, tc := range map[string]struct {
		waits bool
		// because is why, when it is not that a webhook was in it.
		because string
		start   func(t *testing.T, a *actionHarness, taskID string)
	}{
		"started by hand": {false, "", func(t *testing.T, a *actionHarness, taskID string) {
			if _, err := a.svc.RunNow(t.Context(), a.alice, taskID); err != nil {
				t.Fatal(err)
			}
		}},
		"a request": {true, "", func(t *testing.T, a *actionHarness, taskID string) {
			insertRun(t, a, taskID, &triggerDetail{Alerts: []*AlertEvent{webhookEvent(a.clock)}})
		}},
		"a request only counted": {true, "", func(t *testing.T, a *actionHarness, taskID string) {
			insertRun(t, a, taskID, &triggerDetail{Alerts: []*AlertEvent{{Origin: AlertOriginWatch, Source: servedSource, Event: "alert.firing"}}, Webhook: true, Dropped: 1})
		}},
		"an alert read from its source": {true, reasonOutsideText, func(t *testing.T, a *actionHarness, taskID string) {
			insertRun(t, a, taskID, &triggerDetail{Alerts: []*AlertEvent{{Origin: AlertOriginWatch, Source: servedSource, Event: "alert.firing"}}})
		}},
		"an alert read from its source, only counted": {true, reasonOutsideText, func(t *testing.T, a *actionHarness, taskID string) {
			insertRun(t, a, taskID, &triggerDetail{Fetched: true, Dropped: 1})
		}},
		"a plugin's event that names a workload and its state": {false, "", func(t *testing.T, a *actionHarness, taskID string) {
			insertRun(t, a, taskID, &triggerDetail{Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Event: "workload_unhealthy", Facts: map[string]any{"condition": "crash_looping", "restart_count": 4}}}})
		}},
		"held requests, one past what a run keeps": {true, "", func(t *testing.T, a *actionHarness, taskID string) {
			for i := range maxHeldReleased + 1 {
				ev := &AlertEvent{Origin: AlertOriginWatch, Source: servedSource, Event: "alert.firing", ObservedAt: a.clock}
				if i == maxHeldReleased {
					ev = webhookEvent(a.clock)
				}
				holdEvent(t, a, taskID, ev, a.clock.Add(time.Duration(i)*time.Millisecond))
			}
			if _, err := a.svc.RunHeldEvents(t.Context(), a.alice, taskID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			ctx := t.Context()
			a.servePost(0)
			b := postBinding("#ops")
			b.Approvals, b.Approvers = 0, only(a.bob.ID)
			task, err := a.svc.Create(ctx, a.alice, writeTask(b, ActionBinding{Source: servedSource, Action: "workload_status"}))
			if err != nil {
				t.Fatal(err)
			}
			tc.start(t, a, task.ID)
			a.model.replies = []func(llm.Turn) *llm.Reply{
				reply(toolCall("c1", "observe", map[string]any{"source": servedSource, "action": "workload_status", "params": map[string]any{"namespace": "payments", "name": "api"}})),
				reply(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "post_report", "reason": "to tell the team", "evidence": []string{"o1"},
					"params": map[string]any{"channel": "#ops", "title": "High error rate"}})),
				reply(toolCall("c3", "check_changes", map[string]any{})),
				reply(toolCall("c4", "submit_result", map[string]any{"outcome": "completed", "summary": "Done as asked."})),
			}
			run := a.runOne(t)
			list, _, err := a.actions.ListForTask(ctx, task.ID, actions.Filter{})
			if err != nil || len(list) != 1 {
				t.Fatalf("one change: %d %v, run %s %s, %+v", len(list), err, run.Status, run.Error, a.model.turns)
			}
			p := a.change(t, list[0].ID)
			if !tc.waits {
				if p.Status != actions.StatusSucceeded || len(a.hub.executes) != 2 {
					t.Fatalf("the binding lets it run at once otherwise: %s", p.Status)
				}
				return
			}
			if p.Status != actions.StatusPending || p.ApprovalReason != cmp.Or(tc.because, reasonWebhook) || p.ApprovalsRequired != 1 || len(a.hub.executes) != 1 {
				t.Errorf("it waits, saying why: %s %q %d", p.Status, p.ApprovalReason, p.ApprovalsRequired)
			}
			if told := a.model.turns[3].Results[0].Content; !strings.Contains(told, "waiting for one person's approval") || !strings.Contains(told, p.ApprovalReason) {
				t.Errorf("the run is told the same: %s", told)
			}
			if done, err := a.approve(t, a.bob, p.ID); err != nil || done.Status != actions.StatusSucceeded {
				t.Errorf("and runs once a person approves it: %v %+v", err, done)
			}
		})
	}
}

func insertRun(t *testing.T, a *actionHarness, taskID string, d *triggerDetail) {
	t.Helper()
	tx, err := a.svc.store.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck // rollback after commit is a no-op
	if _, err := insertEventRun(t.Context(), tx, taskID, d, a.clock); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func holdEvent(t *testing.T, a *actionHarness, taskID string, ev *AlertEvent, at time.Time) {
	t.Helper()
	payload, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	a.exec(t, `WITH e AS (INSERT INTO task_trigger_events (kind, fingerprint, bucket, payload, observed_at) VALUES ($2, $3, $5, $4, $5) RETURNING id)
		INSERT INTO task_trigger_matches (event_id, task_id, target_key, outcome, created_at) SELECT id, $1, '', 'held', $5 FROM e`,
		taskID, SourceAlert, at.String(), payload, at)
}

// What a run is told of its change is what is known of it, and never more.
func TestTheRunHearsHonestlyWhatBecameOfItsChanges(t *testing.T) {
	for name, tc := range map[string]struct {
		end      error
		answered bool
		decide   func(t *testing.T, a *actionHarness, id string)
		want     agent.ChangeState
	}{
		"waiting":                 {decide: func(*testing.T, *actionHarness, string) {}, want: agent.ChangeWaiting},
		"succeeded":               {want: agent.ChangeSucceeded},
		"no answer came back":     {end: status.Error(codes.Unavailable, "transport is closing"), want: agent.ChangeUnknown},
		"the plugin ran too long": {end: status.Error(codes.DeadlineExceeded, "too slow"), answered: true, want: agent.ChangeUnknown},
		"no runner to send it to": {end: pluginserve.ErrNotConnected, want: agent.ChangeNotSent},
		"the plugin failed":       {end: status.Error(codes.ResourceExhausted, "quota"), answered: true, want: agent.ChangeFailed},
		"the runner refused it":   {end: status.Error(codes.PermissionDenied, "not here"), want: agent.ChangeRefused},
		"the target moved on":     {end: status.Error(codes.FailedPrecondition, "rv2"), answered: true, want: agent.ChangeOutdated},
		"turned down": {decide: func(t *testing.T, a *actionHarness, id string) {
			if _, err := a.actions.Reject(t.Context(), a.person(t, a.bob), id, "not today"); err != nil {
				t.Fatal(err)
			}
		}, want: agent.ChangeDeclined},
		"left too long": {decide: func(t *testing.T, a *actionHarness, id string) {
			a.exec(t, `UPDATE task_action_proposals SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, id)
			if err := a.actions.Sweep(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, want: agent.ChangeExpired},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			ctx := t.Context()
			task, err := a.svc.Create(ctx, a.alice, writeTask(scaleBinding()))
			if err != nil {
				t.Fatal(err)
			}
			g := a.gov(t, task, nil)
			if none, err := g.Changes(ctx); err != nil || len(none) != 0 {
				t.Fatalf("before it asked for any: %v %v", none, err)
			}
			change, err := g.ProposeAction(ctx, scaleCall("api", 4))
			if err != nil || change.State != agent.ChangeWaiting {
				t.Fatalf("%v %+v", err, change)
			}
			// Another run's change is not this one's to hear of.
			a.propose(t, task, scaleCall("api", 5))
			a.hub.executeErr, a.hub.answered = tc.end, tc.answered
			if tc.decide != nil {
				tc.decide(t, a, change.ID)
			} else if _, err := a.approve(t, a.bob, change.ID); err != nil {
				t.Fatal(err)
			}
			got, err := g.Changes(ctx)
			if err != nil || len(got) != 1 || got[0].ID != change.ID || got[0].State != tc.want {
				t.Fatalf("want %s: %v %+v", tc.want, err, got)
			}
		})
	}
	if s := changeState(&actions.Proposal{Status: "something new"}); s != agent.ChangeUnknown {
		t.Errorf("a status nobody here knows is %s", s)
	}
}

func TestTheRunHearsWhyItsChangeCannotBeUndone(t *testing.T) {
	a := newActionHarness(t)
	task, err := a.svc.Create(t.Context(), a.alice, writeTask(scaleBinding()))
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []bool{false, true} {
		a.hub.undoOther = other
		g := a.gov(t, task, nil)
		change, err := g.ProposeAction(t.Context(), scaleCall("api", 4))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.approve(t, a.bob, change.ID); err != nil {
			t.Fatal(err)
		}
		got, err := g.Changes(t.Context())
		if err != nil || len(got) != 1 || got[0].State != agent.ChangeSucceeded || strings.Contains(got[0].NoUndo, "is not the one it declares") != other || (got[0].NoUndo == "") == other {
			t.Errorf("an undo dropped = %v: %v %+v", other, err, got)
		}
	}
}

// Whoever may read what an agent found may read what it asked to change, which gives them no say in it.
func TestWhoMayReadAnAgentMayReadItsChanges(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.addAccount(t, account(robotID, a.aliceU.ID, [2]string{"tool", "use"}, [2]string{"assets", "view"}))
	a.exec(t, `INSERT INTO service_account_roles (service_account_id, role_id) SELECT $1, id FROM roles WHERE name = 'user'`, robotID)
	b := scaleBinding()
	b.Approvers = only(a.bob.ID)
	in := writeTask(b)
	in.RunAsServiceAccountID = robotID
	task, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	p := a.propose(t, task, scaleCall("api", 4))
	got, err := a.actions.Get(ctx, a.alice.Principal, p.ID)
	if err != nil || got.CanApprove {
		t.Fatalf("its owner reads it and may not approve it: %v %+v", err, got)
	}
	if events, n, err := a.actions.EventsForTask(ctx, a.alice.Principal, task.ID, 0, 0); err != nil || n == 0 || len(events) != n {
		t.Errorf("and what happened: %d %v", n, err)
	}
	carol := auth.NewUserPrincipal(a.carol)
	if _, err := a.actions.Get(ctx, carol, p.ID); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("anyone else is told there is none: %v", err)
	}
	if _, n, err := a.actions.EventsForTask(ctx, carol, task.ID, 0, 0); err != nil || n != 0 {
		t.Errorf("nor what happened: %d %v", n, err)
	}
	g := a.svc.Guard().(actions.TaskReader)
	if may, err := g.MayReadTask(ctx, a.alice.Principal, "6f1c1c1e-0000-4000-8000-0000000000ff"); err != nil || may {
		t.Errorf("an agent that is gone: %v %v", may, err)
	}
	if may, err := g.MayReadTask(ctx, nil, task.ID); err != nil || may {
		t.Errorf("nobody: %v %v", may, err)
	}
}

// Owning the task gives its owner no say, so they are told what it asked for and how it ended, once.
func TestTheOwnerIsToldOfChangesOthersDecide(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	titles := func() []string {
		a.report.mu.Lock()
		defer a.report.mu.Unlock()
		out := a.report.titles
		a.report.titles = nil
		return out
	}
	b := scaleBinding()
	b.Approvers = only(a.bob.ID)
	task, err := a.svc.Create(ctx, a.alice, writeTask(b))
	if err != nil {
		t.Fatal(err)
	}
	p := a.propose(t, task, scaleCall("api", 4))
	if got := titles(); !slices.Equal(got, []string{"A change waits for approval"}) {
		t.Errorf("alice is told it waits on bob: %q", got)
	}
	if got, err := a.actions.Get(ctx, auth.NewUserPrincipal(a.aliceU), p.ID); err != nil || got.CanApprove {
		t.Errorf("and may not approve it herself: %v %+v", err, got)
	}
	if _, err := a.approve(t, a.aliceU, p.ID); !errors.Is(err, actions.ErrNotAllowed) {
		t.Errorf("nor by trying: %v", err)
	}
	// It ran as her, so whoever tells who a change was made as already told her.
	a.hub.executeErr = status.Error(codes.PermissionDenied, "not here")
	if _, err := a.approve(t, a.bob, p.ID); err != nil {
		t.Fatal(err)
	}
	if got := titles(); len(got) != 0 || !slices.Contains(a.told.ended, p.ID) {
		t.Errorf("she is told once that it did not run: %q", got)
	}

	in := writeTask(scaleBinding())
	in.Name = "hers to approve"
	hers, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	a.propose(t, hers, scaleCall("api", 4))
	if got := titles(); len(got) != 0 {
		t.Errorf("one of the approvers is not told twice: %q", got)
	}

	// A task that acts as a service account is still somebody's.
	robot := &serviceaccount.ServiceAccount{ID: "7f1c1c1e-0000-4000-8000-000000000001", Name: "deployer", Active: true}
	a.addAccount(t, robot)
	ann := NewAnnouncer(nil, a.svc.store.db, a.report, a.access)
	ann.Ended(ctx, &actions.Proposal{ID: p.ID, TaskID: hers.ID, Source: servedSource, Action: "scale", RunAs: actions.RunAs{Type: RunAsServiceAccount, ID: robot.ID}, Error: "It was refused."})
	if got := titles(); !slices.Equal(got, []string{"A change did not run as planned"}) {
		t.Errorf("alice is told what her agent's change came to: %q", got)
	}
	// An admin undid it, and that is what the agent's owner hears: not that the agent asked.
	undo := &actions.Proposal{ID: p.ID, TaskID: hers.ID, Source: servedSource, Action: "scale", UndoOf: p.ID, UndoAskedByID: a.adminU.ID, UndoAskedBy: "Ada Lovelace", RunAs: actions.RunAs{Type: RunAsUser, ID: a.aliceU.ID}, Error: "It was refused."}
	ann.Waiting(ctx, undo, nil)
	ann.Ended(ctx, undo)
	a.report.mu.Lock()
	said := a.report.messages
	a.report.mu.Unlock()
	if want := []string{
		"Ada Lovelace asked to undo a change agent \"hers to approve\" made: scale on " + servedSource + ". The people who may approve it have been told.",
		"Ada Lovelace asked to undo a change agent \"hers to approve\" made: scale on " + servedSource + ". It was refused.",
	}; len(said) < 2 || !slices.Equal(said[len(said)-2:], want) {
		t.Errorf("who asked for the undo: %q", said)
	}
	// The plan's own words lead where she may open the change, and only there.
	planned := &actions.Proposal{ID: p.ID, TaskID: hers.ID, TaskName: hers.Name, Source: servedSource, Action: "scale", Summary: "Run 4 copies of api", Risk: 2, RunAs: actions.RunAs{Type: RunAsUser, ID: a.aliceU.ID, Name: "Alice"}, Error: "It was refused."}
	last := func() string {
		a.report.mu.Lock()
		defer a.report.mu.Unlock()
		return a.report.messages[len(a.report.messages)-1]
	}
	ann.Waiting(ctx, planned, nil)
	if want := `"Run 4 copies of api" on ` + servedSource + `. Can cost money or interrupt work. Asked for by agent "hers to approve" as Alice. The people who may approve it have been told.`; last() != want {
		t.Errorf("she is told what it would do: %q", last())
	}
	perms := a.access.perms
	a.access.perms = slices.DeleteFunc(slices.Clone(perms), func(p string) bool { return p == "tool:use" })
	ann.Waiting(ctx, planned, nil)
	a.access.perms = perms
	if want := "hers to approve asked to make a change: scale on " + servedSource + ". The people who may approve it have been told."; last() != want {
		t.Errorf("without tools she is told no more than its name: %q", last())
	}
	titles()
	ann.Waiting(context.Background(), &actions.Proposal{ID: p.ID, Source: servedSource, Action: "scale"}, nil)
	if got := titles(); len(got) != 0 {
		t.Errorf("a change no task asked for is nobody's here: %q", got)
	}
}

// An alert read from a source is what reading that source shows, so a run whose principal may not use it is not told of it. What it may act on is held to it all the same.
func TestARunIsNotToldOfAlertsItsPrincipalMayNotSee(t *testing.T) {
	a := newActionHarness(t)
	task, err := a.svc.Create(t.Context(), a.alice, writeTask(scaleBinding()))
	if err != nil {
		t.Fatal(err)
	}
	insertRun(t, a, task.ID, &triggerDetail{Alerts: []*AlertEvent{
		{Origin: AlertOriginWatch, Source: "grafana-secret", Event: "alert.firing", Detail: "the acquisition closes on friday", ObservedAt: a.clock},
		{Origin: AlertOriginWebhook, Source: "alerts", Event: "alert.firing", Detail: "disk is full", ObservedAt: a.clock},
	}})
	a.access.perms = slices.DeleteFunc(slices.Clone(a.access.perms), func(p string) bool { return p == "tool:use" })
	a.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", "submit_result", map[string]any{"outcome": "completed", "summary": "Looked."}))}
	a.runOne(t)
	opening := a.model.turns[0].Text
	if strings.Contains(opening, "acquisition") || strings.Contains(opening, "grafana-secret") || !strings.Contains(opening, "disk is full") {
		t.Errorf("the model is told only what its principal may see: %s", opening)
	}
}
