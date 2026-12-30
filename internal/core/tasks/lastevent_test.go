package tasks

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/plugin"
)

func (a *actionHarness) send(t *testing.T, src *AlertSourceSecret, body string) {
	t.Helper()
	if _, err := a.svc.HandleWebhook(t.Context(), endpointOf(src.URL), signWebhook(src.Secret, a.clock, []byte(body)), []byte(body)); err != nil {
		t.Fatal(err)
	}
}

func payloadOf(t *testing.T, r *Run) string {
	t.Helper()
	var d triggerDetail
	if err := json.Unmarshal(r.TriggerDetail, &d); err != nil || len(d.Alerts) != 1 {
		t.Fatalf("the run was given %s: %v", r.TriggerDetail, err)
	}
	return d.Alerts[0].Payload
}

func TestARunByHandHasTheLastRequest(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	src, _ := a.webhook(t, "deploys")
	other, _ := a.webhook(t, "billing")
	task := a.mustCreate(t, webhookTask("on deploys", "deploys"))
	a.mustCreate(t, webhookTask("on bills", "billing"))
	a.send(t, other, `{"bill":9}`)

	_, err := a.svc.RunNow(ctx, a.alice, task.ID)
	if !errors.Is(err, ErrNoEventYet) || !strings.Contains(err.Error(), "deploys") || !strings.Contains(err.Error(), "test request") {
		t.Fatalf("with no request yet: %v", err)
	}
	rights, err := a.svc.Rights(ctx, a.alice, task)
	if err != nil || !errors.Is(rights[0].Run, ErrNoEventYet) {
		t.Fatalf("its button says why: %+v %v", rights, err)
	}
	if n := a.text(t, `SELECT count(*)::text FROM task_runs WHERE task_id = $1`, task.ID); n != "0" {
		t.Fatalf("a refused run was queued: %s", n)
	}

	a.send(t, src, `{"order":71,"password":"hunter22222"}`)
	a.clock = a.clock.Add(time.Minute)
	a.send(t, src, `{"order":72,"password":"hunter22222"}`)
	a.finishRuns(t, task.ID)
	// The harness has its own clock, and the database another
	a.exec(t, `UPDATE tasks SET updated_at = $2 WHERE id = $1`, task.ID, a.clock.Add(-time.Hour))
	if rights, err = a.svc.Rights(ctx, a.alice, task); err != nil || rights[0].Run != nil {
		t.Fatalf("once a request came: %+v %v", rights, err)
	}
	run, err := a.svc.RunNow(ctx, a.alice, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored := &Run{TriggerDetail: []byte(a.text(t, `SELECT trigger_detail::text FROM task_runs WHERE id = $1`, run.ID))}
	got := payloadOf(t, stored)
	if run.Trigger != TriggerManual || !strings.Contains(got, "72") || strings.Contains(got, "hunter22222") {
		t.Errorf("a %s run was given %s", run.Trigger, got)
	}
	if !fromWebhook(stored.TriggerDetail) {
		t.Error("what a webhook's request started is held to more, and so is a run by hand on one")
	}
}

// Whoever an agent is handed to reads nothing it was sent while it ran as someone else.
func TestARunByHandHasNoRequestFromBeforeATakeover(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	src, _ := a.webhook(t, "deploys")
	task := a.mustCreate(t, webhookTask("on deploys", "deploys"))
	a.send(t, src, `{"order":71}`)
	a.finishRuns(t, task.ID)
	a.exec(t, `UPDATE task_runs SET run_as_type = 'user', run_as_id = $2 WHERE task_id = $1`, task.ID, a.alice.Principal.ID())
	if _, err := a.svc.lastEvent(ctx, task); err != nil {
		t.Fatalf("while it runs as it did: %v", err)
	}
	a.exec(t, `UPDATE tasks SET run_as_id = gen_random_uuid(), updated_at = NOW() + INTERVAL '1 minute' WHERE id = $1`, task.ID)
	if events, err := a.svc.store.eventsSent(ctx, task.ID); err != nil || len(events) != 0 {
		t.Errorf("after it was taken over: %d events, %v", len(events), err)
	}
}

func TestARunByHandHasTheLastPipelineRunItWaitsFor(t *testing.T) {
	a := newActionHarness(t)
	in := ordersTask()
	in.Trigger = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Pipelines: []string{"shop"}, Result: ResultFailed}}}
	task := a.mustCreate(t, in)
	ok := connectionFailure()
	ok.Status, ok.ErrorMessage = plugin.StatusCompleted, ""
	a.svc.runs = &fakeRuns{runs: []*plugin.Run{ok}}
	if _, err := a.svc.lastEvent(t.Context(), task); !errors.Is(err, ErrNoEventYet) || !strings.Contains(err.Error(), "may not see pipeline runs") {
		t.Fatalf("for someone who may not see them: %v", err)
	}
	a.access.perms = append(a.access.perms, "ingestion:view")
	if _, err := a.svc.lastEvent(t.Context(), task); !errors.Is(err, ErrNoEventYet) || !strings.Contains(err.Error(), "no run of shop has failed") {
		t.Fatalf("with no failure: %v", err)
	}
	failed := connectionFailure()
	ended := failed.StartedAt.Add(time.Minute)
	failed.CompletedAt = &ended
	a.svc.runs = &fakeRuns{runs: []*plugin.Run{ok, failed}}
	d, err := a.svc.lastEvent(t.Context(), task)
	if err != nil || len(d.Events) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	if ev := d.Events[0]; ev.Pipeline != "shop" || ev.Result != ResultFailed || !ev.At.Equal(ended) || !strings.Contains(ev.Detail, "connection refused") {
		t.Errorf("the failure: %+v", ev)
	}
}

// A cluster can be looked at with nothing reported yet, as after an agent is made for one that is failing already.
func TestARunByHandOfAnAgentAPluginStartsNeedsNoEvent(t *testing.T) {
	on := &EventTrigger{SourceKind: SourcePlugin, Plugin: "kubernetes", Events: []string{"workload_unhealthy"}, Sources: []string{servedSource}}
	a := newActionHarness(t)
	in := ordersTask()
	in.Trigger = Trigger{Type: TriggerEvent, On: on}
	task := a.mustCreate(t, in)
	run, err := a.svc.RunNow(t.Context(), a.alice, task.ID)
	if err != nil || len(run.TriggerDetail) != 0 {
		t.Errorf("%+v %v", run, err)
	}
}
