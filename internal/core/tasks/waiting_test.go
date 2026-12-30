package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// away takes a table away until the function it returns puts it back, so that reading it fails and nothing else does.
func (a *actionHarness) away(t *testing.T, table string) func() {
	t.Helper()
	a.exec(t, `ALTER TABLE `+table+` RENAME TO away_`+table)
	return func() { t.Helper(); a.exec(t, `ALTER TABLE away_`+table+` RENAME TO `+table) }
}

func (a *actionHarness) retry(t *testing.T, after time.Duration) {
	t.Helper()
	a.clock = a.clock.Add(after)
	if err := a.svc.retryEvents(t.Context(), a.clock); err != nil {
		t.Fatal(err)
	}
}

func wantOutcomes(t *testing.T, a *actionHarness, taskID string, want map[string]int) {
	t.Helper()
	got := a.outcomes(t, taskID)
	for k, n := range want {
		if got[k] != n {
			t.Errorf("outcomes %v, want %v", got, want)
			return
		}
	}
	if len(got) != len(want) {
		t.Errorf("outcomes %v, want %v", got, want)
	}
}

func everyTime(name string) Input {
	in := alertTask(name)
	in.Trigger.Repeat = RepeatEveryTime
	return in
}

// The pause setting is unknown, so nothing starts, and the event starts its run once the setting can be read.
func TestAnEventWaitsWhileThePauseSettingCannotBeRead(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	acts := a.mustCreate(t, everyTime("acts"))
	reads := everyTime("reads")
	reads.Actions = nil
	answers := a.mustCreate(t, reads)

	back := a.away(t, "task_action_settings")
	if err := a.svc.HandleTriggerEvent(ctx, runnerEvent("api", "crash_looping", a.clock)); err != nil {
		t.Fatal(err)
	}
	wantOutcomes(t, a, acts.ID, map[string]int{"waiting": 1})
	wantOutcomes(t, a, answers.ID, map[string]int{"started": 1})
	for range 3 {
		a.retry(t, eventRetryEvery)
	}
	if a.eventRuns(t, acts.ID, "") != 0 {
		t.Error("nothing starts while nobody knows")
	}
	// The tests that run beside this one log to the same place
	var said []string
	for l := range strings.Lines(logged.String()) {
		if strings.Contains(l, acts.ID) {
			said = append(said, l)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], "could not be decided") || strings.Contains(said[0], "Back-off") || strings.Contains(said[0], "crash_looping") {
		t.Errorf("one line, without what the event says: %s", said)
	}
	back()
	a.retry(t, time.Second)
	if a.eventRuns(t, acts.ID, "") != 0 {
		t.Error("it was just tried")
	}
	a.retry(t, eventRetryEvery)
	wantOutcomes(t, a, acts.ID, map[string]int{"started": 1})
	if a.eventRuns(t, acts.ID, StatusPending) != 1 {
		t.Fatal("it starts once the setting can be read")
	}
	detail := []byte(a.text(t, `SELECT trigger_detail::text FROM task_runs WHERE task_id = $1`, acts.ID))
	if got := alertsOf(detail); len(got) != 1 || got[0].Target.Name != "api" || got[0].Facts["condition"] != "crash_looping" || got[0].EventID == "" {
		t.Errorf("with all the event said: %s", detail)
	}
	a.retry(t, eventRetryEvery)
	if a.eventRuns(t, acts.ID, "") != 1 {
		t.Error("and only once")
	}
}

// A setting that says paused is a decision, made when the event came, and it is not tried again.
func TestAnEventThatCameWhilePausedIsNotTriedAgain(t *testing.T) {
	a := newActionHarness(t)
	task := a.mustCreate(t, everyTime("paused"))
	a.exec(t, `UPDATE task_action_settings SET actions_paused = true`)
	if err := a.svc.HandleTriggerEvent(t.Context(), runnerEvent("api", "crash_looping", a.clock)); err != nil {
		t.Fatal(err)
	}
	a.exec(t, `UPDATE task_action_settings SET actions_paused = false`)
	a.retry(t, eventRetryEvery)
	wantOutcomes(t, a, task.ID, map[string]int{"paused": 1})
}

func TestEventsThatWaitTooLongEndAsOneFailedRun(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, everyTime("late"))
	off := a.mustCreate(t, everyTime("paused since"))
	back := a.away(t, "task_action_settings")
	for _, c := range []string{"crash_looping", "oom_killed"} {
		if err := a.svc.HandleTriggerEvent(ctx, runnerEvent("api", c, a.clock)); err != nil {
			t.Fatal(err)
		}
	}
	a.exec(t, `UPDATE tasks SET enabled = false WHERE id = $1`, off.ID)
	a.retry(t, eventRetryLimit)
	if len(a.report.runs) != 0 {
		t.Fatal("not yet")
	}
	back()
	// Too old to act on by now, whether or not the setting can be read again
	a.retry(t, time.Second)
	wantOutcomes(t, a, task.ID, map[string]int{"failed": 2})
	wantOutcomes(t, a, off.ID, map[string]int{"disabled": 2})
	runs, _, _, err := a.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, a.alice.Principal)
	if err != nil || len(runs) != 1 {
		t.Fatalf("%d runs: %v", len(runs), err)
	}
	want := "2 events did not start this agent: Marmot could not read whether tools are paused. Marmot kept trying for 15 minutes."
	if r := runs[0]; r.Status != StatusFailed || r.ErrorCode != CodeEventUndecided || r.Error != want || r.FinishedAt == nil || r.StartedAt != nil {
		t.Errorf("its page says why: %+v", r)
	}
	full, err := a.svc.GetRun(ctx, runs[0].ID, a.alice.Principal)
	if err != nil || strings.Contains(string(full.TriggerDetail), "Back-off") || strings.Contains(string(full.TriggerDetail), "api") {
		t.Errorf("what the events said is not shown: %s %v", full.TriggerDetail, err)
	}
	if len(a.report.runs) != 1 || a.report.runs[0].ID != runs[0].ID {
		t.Errorf("its owner is told once: %+v", a.report.runs)
	}
	if claimed, err := a.svc.store.claimRun(ctx, "r", 10); claimed != nil || err != nil {
		t.Errorf("it never runs: %+v %v", claimed, err)
	}
	a.retry(t, eventRetryEvery)
	if len(a.report.runs) != 1 {
		t.Error("and that is the end of it")
	}
}

// Whatever a decision reads, failing to read it is no decision. What the trigger matches on comes back with a catalogue event.
func TestAnEventWaitsWhateverCouldNotBeRead(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.Name = "tables"
	in.Trigger = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated}, Filter: Filters{AssetTypes: []string{"Table"}, Providers: []string{"PostgreSQL"}}}}
	task := a.mustCreate(t, in)
	acts := a.mustCreate(t, everyTime("acts"))

	for _, table := range []string{"task_runs", "task_action_proposals", "task_action_bindings"} {
		back := a.away(t, table)
		id, taskID := "", acts.ID
		if table == "task_runs" {
			taskID = task.ID
			mrn, name := "mrn://table/postgresql/orders", "orders"
			a.svc.events.record(ctx, assetCandidate(EventAssetCreated, &asset.Asset{ID: id, MRN: &mrn, Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}}, a.clock))
		} else {
			a.exec(t, `UPDATE tasks SET actions_paused = $1 WHERE id = $2`, table == "task_action_bindings", acts.ID)
			if err := a.svc.HandleTriggerEvent(ctx, runnerEvent(table, "crash_looping", a.clock)); err != nil {
				t.Fatal(err)
			}
		}
		if got := a.outcomes(t, taskID); got["waiting"] != 1 {
			t.Errorf("without %s: %v", table, got)
		}
		back()
		a.exec(t, `UPDATE tasks SET actions_paused = false`)
		a.retry(t, eventRetryEvery)
		if got := a.outcomes(t, taskID); got["waiting"] != 0 || got["started"]+got["coalesced"] == 0 {
			t.Errorf("with %s back: %v", table, got)
		}
	}
}

// The decision takes one connection: one that waits for a second while holding the first fails under load, and stalls when every connection is held that way.
func TestAnEventIsDecidedWithOneConnection(t *testing.T) {
	a := newActionHarness(t)
	task := a.mustCreate(t, everyTime("one"))
	cfg := a.svc.store.db.Config()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	all := a.svc.store.db
	a.svc.store.db = one
	a.rebuild(a.hub, fakeBox{})
	a.svc.store.db = one
	t.Cleanup(func() { a.svc.store.db = all })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := a.svc.HandleTriggerEvent(ctx, runnerEvent("api", "crash_looping", a.clock)); err != nil {
		t.Fatal(err)
	}
	wantOutcomes(t, a, task.ID, map[string]int{"started": 1})
}

// A request is accepted once what it says is recorded, and may be sent again as it is until then.
func TestAWebhookIsAcceptedOnceItIsRecorded(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	src, ep := a.webhook(t, "deploys")
	in := webhookTask("on deploys")
	in.Actions = []ActionBinding{scaleBinding()}
	task := a.mustCreate(t, in)
	body := []byte("deployed")
	h := signWebhook(src.Secret, a.clock, body)

	for _, table := range []string{"task_webhook_signatures", "task_trigger_events", "task_trigger_matches", "tasks"} {
		back := a.away(t, table)
		n, err := a.svc.HandleWebhook(ctx, ep, h, body)
		back()
		if n != 0 || err == nil || errors.Is(err, ErrWebhookReplayed) || errors.Is(err, ErrWebhookUnauthorised) || errors.As(err, new(*ValidationError)) {
			t.Errorf("without %s its sender is told to try again: %d %v", table, n, err)
		}
	}
	// Recorded, though nobody can decide it yet, so it is accepted and its sender need not send it again
	back := a.away(t, "task_action_settings")
	if n, err := a.svc.HandleWebhook(ctx, ep, h, body); n != 1 || err != nil {
		t.Errorf("sent again: %d %v", n, err)
	}
	back()
	if _, err := a.svc.HandleWebhook(ctx, ep, h, body); !errors.Is(err, ErrWebhookReplayed) {
		t.Errorf("and once more: %v", err)
	}
	wantOutcomes(t, a, task.ID, map[string]int{"waiting": 1})
	a.retry(t, eventRetryEvery)
	wantOutcomes(t, a, task.ID, map[string]int{"started": 1})
	run := &Run{TriggerDetail: []byte(a.text(t, `SELECT trigger_detail::text FROM task_runs WHERE task_id = $1`, task.ID))}
	if !fromWebhook(run.TriggerDetail) {
		t.Error("a run started late still knows a webhook started it")
	}
}

func (a *actionHarness) text(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := a.svc.store.db.QueryRow(t.Context(), sql, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// unsureAccess cannot tell who anyone is while err is set.
type unsureAccess struct {
	Access
	err error
}

func (u *unsureAccess) Resolve(ctx context.Context, r RunAs) (Identity, error) {
	if u.err != nil {
		return nil, u.err
	}
	return u.Access.Resolve(ctx, r)
}

// unsureReports cannot read what a source serves while err is set.
type unsureReports struct {
	*fakeGrafana
	source string
	err    error
}

func (u *unsureReports) ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	if u.err != nil && source == u.source {
		return nil, false, u.err
	}
	return u.fakeGrafana.ServedTools(ctx, source)
}

// An alert that fires while Marmot cannot tell who may hear it, record it or look its source up is heard at the next read that can.
func TestAWatchedAlertIsNotMissedForAFailedRead(t *testing.T) {
	a, g := newWatchHarness(t)
	ctx := t.Context()
	reports := &unsureReports{fakeGrafana: g, source: grafanaSource}
	a.rebuild(reports, fakeBox{})
	access := &unsureAccess{Access: a.svc.access}
	a.svc.access = access
	in := ordersTask()
	in.Name = "on grafana"
	in.Trigger = Trigger{Type: TriggerEvent, Repeat: RepeatEveryTime, On: &EventTrigger{SourceKind: SourceAlert, Plugin: ProviderGrafana, Events: []string{EventAlertFiring}}}
	task := a.mustCreate(t, in)
	g.set(false)
	a.poll(t)
	tick := func() error {
		a.clock = a.clock.Add(alertWatchInterval)
		return a.svc.watchAlerts(ctx)
	}

	g.set(false, firingAlert("one", "One"))
	access.err = errors.New("the database is down")
	if err := tick(); err == nil {
		t.Error("a failed read is said")
	}
	access.err = nil
	a.poll(t)
	if n := a.firedEvents(t, task.ID)[EventAlertFiring]; n != 1 {
		t.Errorf("who listens could not be read: %d heard", n)
	}

	g.set(false, firingAlert("one", "One"), firingAlert("two", "Two"))
	back := a.away(t, "task_trigger_matches")
	_ = tick()
	back()
	a.poll(t)
	if n := a.firedEvents(t, task.ID)[EventAlertFiring]; n != 2 {
		t.Errorf("it could not be recorded: %d heard", n)
	}

	reports.err = errors.New("the database is down")
	g.set(false, firingAlert("one", "One"), firingAlert("two", "Two"), firingAlert("three", "Three"))
	if err := tick(); err == nil {
		t.Error("a source nobody could look up is said")
	}
	reports.err = nil
	a.poll(t)
	if n := a.firedEvents(t, task.ID)[EventAlertFiring]; n != 3 {
		t.Errorf("its source could not be looked up: %d heard", n)
	}
}

// Without its tools a run would answer as if it had looked, so one that cannot read what it may use does nothing.
func TestARunThatCannotReadItsToolsDoesNothing(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, writeTask(scaleBinding()))
	a.model.replies = []func(llm.Turn) *llm.Reply{done("All is well.")}
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	claimed := claimable(t, a.harness)
	back := a.away(t, "task_action_settings")
	if r, err := a.svc.store.claimRun(ctx, a.svc.replica, 5); r != nil || err == nil {
		t.Errorf("another starts with nobody knowing whether every agent is stopped: %+v %v", r, err)
	}
	a.svc.execute(ctx, claimed)
	back()
	run, err := a.svc.GetRun(ctx, claimed.ID, reader)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusFailed || run.ErrorCode != CodeInternal || !strings.Contains(run.Error, "whether they are paused") || len(a.model.turns) != 0 {
		t.Errorf("%s %s %q after %d turns", run.Status, run.ErrorCode, run.Error, len(a.model.turns))
	}
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if run := a.runOne(t); run.Status != StatusSucceeded {
		t.Errorf("run again: %s %s", run.Status, run.Error)
	}
}

// A tool whose report cannot be read is not one the runner took away: the run stops at its start, and a call later on fails without being called a refusal.
func TestAReportThatCannotBeReadIsNoRefusal(t *testing.T) {
	a, g := newWatchHarness(t)
	ctx := t.Context()
	reports := &unsureReports{fakeGrafana: g, source: servedSource}
	a.rebuild(reports, fakeBox{})
	task := a.mustCreate(t, writeTask(scaleBinding()))
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	reports.err = errors.New("host=db.internal is down")
	if run := a.runOne(t); run.Status != StatusFailed || run.ErrorCode != CodeInternal || strings.Contains(run.Error, "db.internal") || len(a.model.turns) != 0 {
		t.Errorf("%s %s %q", run.Status, run.ErrorCode, run.Error)
	}
	gov := &governed{svc: a.svc, runAs: task.RunAs, owner: task.Owner, taskID: task.ID}
	check := func(when string) {
		t.Helper()
		_, _, _, _, err := gov.actionContext(ctx, servedSource, scaleBinding().Action, true)
		var te *agent.ToolError
		if !errors.As(err, &te) || te.Denied || !strings.HasPrefix(te.Message, "Marmot could not read ") || strings.Contains(te.Message, "db.internal") || strings.Contains(te.Message, "SQLSTATE") {
			t.Errorf("%s: %#v", when, err)
		}
	}
	check("the report")
	reports.err = nil
	back := a.away(t, "task_action_settings")
	check("the pause setting")
	back()
	back = a.away(t, "task_action_bindings")
	check("the task")
	back()
}

// An event can be on its way, or wait to be decided, when someone switches its trigger off, and then it starts nothing.
func TestAnEventWhoseTriggerWasSwitchedOffStartsNothing(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, everyTime("acts"))
	a.exec(t, `UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL WHERE name = $1`, servedSource)
	id, err := a.svc.store.pipelineID(ctx, servedSource)
	if err != nil {
		t.Fatal(err)
	}
	const on, other = `{"workload_unhealthy": {}}`, `{"something_else": {}}`
	switchOn(t, a.harness, id, "{scale}", on)
	send := func(name string) string {
		t.Helper()
		ev := runnerEvent(name, "crash_looping", a.clock)
		if err := a.svc.HandleTriggerEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
		return ev.Fingerprint
	}
	send("api")
	wantOutcomes(t, a, task.ID, map[string]int{"started": 1})

	switchOn(t, a.harness, id, "{scale}", other)
	if n := a.recorded(t, send("web")); n != 0 {
		t.Errorf("one that arrives late is not kept: %d", n)
	}
	switchOn(t, a.harness, id, "{scale}", on)
	if n := a.recorded(t, send("web")); n != 1 {
		t.Errorf("so the same one counts once it is on again: %d", n)
	}

	back := a.away(t, "task_action_settings")
	send("late")
	back()
	switchOn(t, a.harness, id, "{scale}", other)
	started := a.outcomes(t, task.ID)
	a.retry(t, eventRetryEvery)
	got := a.outcomes(t, task.ID)
	if started["waiting"] != 1 || got["waiting"] != 0 || got["disabled"] != 1 || got["started"]+got["coalesced"] != started["started"]+started["coalesced"] {
		t.Errorf("one that waited is let go: %v, then %v", started, got)
	}

	a.exec(t, `DELETE FROM ingestion_schedules WHERE id::text = $1`, id)
	if n := a.recorded(t, send("gone")); n != 0 {
		t.Errorf("nor does one of a pipeline that is gone: %d", n)
	}
}
