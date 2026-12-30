package tasks

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/actions"
)

func switchOn(t *testing.T, h *harness, pipelineID, tools, triggers string) {
	t.Helper()
	if _, err := h.svc.store.db.Exec(t.Context(), `
		INSERT INTO pipeline_tools (schedule_id, tools, triggers) VALUES ($1, $2::text[], $3::jsonb)
		ON CONFLICT (schedule_id) DO UPDATE SET tools = EXCLUDED.tools, triggers = EXCLUDED.triggers`, pipelineID, tools, triggers); err != nil {
		t.Fatal(err)
	}
}

func TestNeedsSwitchingOn(t *testing.T) {
	pipelines := []*pipelineSwitches{
		{id: "1", name: "eu", plugin: "kubernetes", tools: []string{"scale"}},
		{id: "2", name: "us", plugin: "kubernetes", triggers: []string{"workload_unhealthy"}},
		{id: "3", name: "far", plugin: "kubernetes-remote", remote: true},
	}
	trigger := func(plugin string, sources ...string) Trigger {
		return Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePlugin, Plugin: plugin, Sources: sources,
			Events: []string{"workload_unhealthy/crash_looping", "workload_unhealthy/oom_killed"}}}
	}
	for name, tc := range map[string]struct {
		actions []ActionBinding
		trigger Trigger
		want    []string
	}{
		"on":                        {actions: []ActionBinding{{Source: "eu", Action: "scale"}}},
		"off":                       {actions: []ActionBinding{{Source: "us", Action: "scale"}}, want: []string{"us/tool/scale"}},
		"a runner's own policy":     {actions: []ActionBinding{{Source: "far", Action: "scale"}}},
		"a pipeline that is gone":   {actions: []ActionBinding{{Source: "old", Action: "scale"}}},
		"a trigger, once":           {trigger: trigger("kubernetes", "eu"), want: []string{"eu/trigger/workload_unhealthy"}},
		"each source named":         {trigger: trigger("kubernetes", "eu", "us"), want: []string{"eu/trigger/workload_unhealthy"}},
		"any source, one has it on": {trigger: trigger("kubernetes")},
		"another plugin's":          {trigger: trigger("grafana")},
		"not a plugin's event":      {trigger: Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceAlert, Plugin: "kubernetes", Events: []string{"alert.firing"}}}},
	} {
		var got []string
		for _, n := range needsSwitchingOn(tc.actions, tc.trigger, pipelines) {
			got = append(got, n.Pipeline+"/"+n.Kind+"/"+n.Name)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	pipelines[1].triggers = nil
	if got := needsSwitchingOn(nil, trigger("kubernetes"), pipelines); len(got) != 2 {
		t.Errorf("with none on, each pipeline that could is listed: %+v", got)
	}
}

// A task saved while a tool it uses is off waits, and goes on waiting until a person resumes it: switching the tool on does not start it.
func TestATaskWaitsForItsToolsToBeSwitchedOn(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	// Served here, not by a runner elsewhere
	if _, err := a.svc.store.db.Exec(ctx, `UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL WHERE name = $1`, servedSource); err != nil {
		t.Fatal(err)
	}
	var pipeline string
	if err := a.svc.store.db.QueryRow(ctx, `SELECT id::text FROM ingestion_schedules WHERE name = $1`, servedSource).Scan(&pipeline); err != nil {
		t.Fatal(err)
	}
	in := writeTask(scaleBinding())
	in.Trigger = Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1"}
	task, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	want := []SwitchOn{{Pipeline: servedSource, PipelineID: pipeline, Kind: SwitchTool, Name: "scale", Title: "Scale"}}
	if task.Enabled || task.DisabledReason != reasonSwitchedOff || !slices.Equal(task.NeedsSwitchingOn, want) {
		t.Fatalf("saved paused with why: enabled=%v %q %+v", task.Enabled, task.DisabledReason, task.NeedsSwitchingOn)
	}
	if on, err := a.svc.store.switches(ctx, []string{servedSource}, nil); err != nil || len(on[0].tools) != 0 {
		t.Fatalf("saving switched something on: %+v %v", on, err)
	}
	if _, err := a.svc.Resume(ctx, a.alice, task.ID); !errors.Is(err, ErrNeedsSwitchingOn) {
		t.Errorf("resume: %v", err)
	}
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); !errors.Is(err, ErrNeedsSwitchingOn) {
		t.Errorf("run now: %v", err)
	}
	in.Enabled = nil
	if task, err = a.svc.Update(ctx, a.alice, task.ID, in); err != nil || task.Enabled || task.DisabledReason != reasonSwitchedOff {
		t.Errorf("an edit that changes nothing keeps why: %+v %v", task, err)
	}
	served, err := a.svc.SourceActions(ctx, servedSource)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range served.Report.Manifest {
		if s.SwitchedOn {
			t.Errorf("%s reads as switched on", s.Name)
		}
	}

	switchOn(t, a.harness, pipeline, "{scale}", "{}")
	if task, err = a.svc.Get(ctx, task.ID); err != nil || len(task.NeedsSwitchingOn) != 0 || task.Enabled {
		t.Errorf("nothing left to switch on, and still paused: %+v %v", task, err)
	}
	if served, err = a.svc.SourceActions(ctx, servedSource); err != nil {
		t.Fatal(err)
	}
	for _, s := range served.Report.Manifest {
		if s.SwitchedOn != (s.Name == "scale") {
			t.Errorf("%s switched on = %v", s.Name, s.SwitchedOn)
		}
	}
	// It is still paused, and says for what, that it is on now and what to do
	on := []PausedFor{{SwitchOn: want[0], On: true}}
	named := "Scale (" + servedSource + ")"
	says := func(when string, got *Task) {
		t.Helper()
		if !slices.Equal(got.PausedFor, on) || !strings.Contains(got.DisabledReason, named) || !strings.Contains(got.DisabledReason, "on now") {
			t.Errorf("%s: paused for %+v, because %q", when, got.PausedFor, got.DisabledReason)
		}
		rights, err := a.svc.Rights(ctx, a.alice, got)
		if err != nil || !errors.Is(rights[0].Run, ErrPaused) || !strings.Contains(rights[0].Run.Error(), named) || !strings.Contains(rights[0].Run.Error(), "resume the agent") || rights[0].Resume != nil {
			t.Errorf("%s: what may be done: %+v %v", when, rights, err)
		}
		if _, err := a.svc.RunNow(ctx, a.alice, got.ID); !errors.Is(err, ErrPaused) || !strings.Contains(err.Error(), named) {
			t.Errorf("%s: run now: %v", when, err)
		}
	}
	says("switched on", task)
	if task, err = a.svc.Update(ctx, a.alice, task.ID, in); err != nil {
		t.Fatal(err)
	}
	says("edited", task)
	switchOn(t, a.harness, pipeline, "{}", "{}")
	if task, err = a.svc.Get(ctx, task.ID); err != nil || len(task.PausedFor) != 1 || task.PausedFor[0].On || task.DisabledReason != reasonSwitchedOff {
		t.Errorf("off again: %+v %v", task, err)
	}
	switchOn(t, a.harness, pipeline, "{scale}", "{}")
	if task, err = a.svc.Resume(ctx, a.alice, task.ID); err != nil || !task.Enabled || task.DisabledReason != "" || len(task.PausedFor) != 0 {
		t.Errorf("resumed: %+v %v", task, err)
	}
	if task, err = a.svc.Pause(ctx, a.alice, task.ID); err != nil || len(task.PausedFor) != 0 || task.DisabledReason != "" || task.paused() != ErrPaused {
		t.Errorf("paused by a person: %+v %v", task, err)
	}
}

// Without the actions service nothing plans, approves or records a change, so no run is given one, whatever its task is bound to.
func TestNoRunIsGivenAnActionWithoutTheActionsService(t *testing.T) {
	a := newActionHarness(t)
	task, err := a.svc.Create(t.Context(), a.alice, writeTask(scaleBinding()))
	if err != nil {
		t.Fatal(err)
	}
	if a.svc.actionTools(t.Context(), task, "") == nil {
		t.Fatal("the fixture offers nothing even when it may act")
	}
	var none *actions.Service
	svc := NewService(a.svc.cfg, Deps{DB: a.svc.store.db, Access: a.access, ServiceAccounts: a.robots, Triggers: a.hub, Actions: none})
	if got := svc.actionTools(t.Context(), task, ""); got != nil {
		t.Errorf("a run was offered %+v", got)
	}
	g := &governed{svc: svc, runAs: task.RunAs, owner: task.Owner, taskID: task.ID}
	if _, err := g.ProposeAction(t.Context(), scaleCall("api", 4)); denial(err) != "Actions are not available to this task." {
		t.Errorf("proposing anyway: %v", err)
	}
	if svc.Capabilities(t.Context()).Actions {
		t.Error("the instance says its agents can act")
	}
}

// Nothing a run has can decide anything: its half of the actions service has no such method.
func TestARunCannotApproveUndoOrResume(t *testing.T) {
	typ := reflect.TypeFor[Actions]()
	for i := range typ.NumMethod() {
		if name := typ.Method(i).Name; !slices.Contains([]string{"Propose", "Get", "List", "Settings", "Reachable"}, name) {
			t.Errorf("tasks can reach %s", name)
		}
	}
}
