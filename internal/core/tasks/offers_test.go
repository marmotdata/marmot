package tasks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// binarySource is a plugin that is a binary of its own, which none of these tests start.
type binarySource struct{ plugin.Source }

func (binarySource) Binary() plugin.Binary { return plugin.Binary{Path: "/nowhere", SHA256: []byte{1}} }

// localPlugin has tools Marmot's own runner could serve, and builtinPlugin has the same ones it could not.
const (
	localPlugin   = "tasks-test-local"
	builtinPlugin = "tasks-test-builtin"
)

func init() {
	tools := testManifest()
	triggers := []pluginsdk.TriggerSpec{{Name: "workload_unhealthy", Version: 1, Title: "Unhealthy", Description: "x", Targets: []pluginsdk.TargetKind{"kubernetes/deployment"}, Conditions: []string{"crash_looping", "oom_killed"}}}
	for id, source := range map[string]plugin.Source{localPlugin: binarySource{}, builtinPlugin: nil} {
		if err := plugin.GetRegistry().Register(pluginsdk.Meta{ID: id, Name: id, SupportsTools: true, Tools: tools, SupportsTriggers: true, Triggers: triggers}, source); err != nil {
			panic(err)
		}
	}
}

// localPipeline adds a pipeline no runner elsewhere serves, with nothing switched on, and returns its id.
func (a *actionHarness) localPipeline(t *testing.T, name, pluginID string) string {
	t.Helper()
	var id string
	if err := a.svc.store.db.QueryRow(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ($1, $2, '') RETURNING id::text`, name, pluginID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func onSource(source string, in Input) Input {
	in.Name += " on " + source
	for i := range in.Actions {
		in.Actions[i].Source = source
	}
	return in
}

func listenTo(source string, in Input) Input {
	in.Trigger = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePlugin, Plugin: localPlugin, Sources: []string{source}, Events: []string{"workload_unhealthy/crash_looping"}}}
	return in
}

// A task can be written before anyone switches its tools and events on. It is offered them, saves with them and waits, and nothing about that switches or runs anything.
func TestATaskCanNameWhatIsStillSwitchedOff(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	id := a.localPipeline(t, "home", localPlugin)
	a.ownedBy(t, "home", a.aliceU)

	spec := func(name string) ActionSpec {
		t.Helper()
		has, err := a.svc.SourceActions(ctx, "home")
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(has.Report.Manifest, func(s ActionSpec) bool { return s.Name == name })
		if i < 0 {
			t.Fatalf("%s is not listed: %+v", name, has.Report.Manifest)
		}
		return has.Report.Manifest[i]
	}
	for name, approvals := range map[string]int{"scale": 1, "delete_deployment": 2, "workload_status": 0} {
		if s := spec(name); s.SwitchedOn || !s.Allowed || s.Approvals != approvals {
			t.Errorf("%s is offered, off, with what its risk needs: on=%v allowed=%v approvals=%d", name, s.SwitchedOn, s.Allowed, s.Approvals)
		}
	}
	events := func() EventSource {
		t.Helper()
		list, err := a.svc.ListEventSources(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(list.Sources, func(s EventSource) bool { return s.Plugin == localPlugin })
		if i < 0 {
			t.Fatalf("its events are not listed: %+v", list.Sources)
		}
		return list.Sources[i]
	}
	if es := events(); len(es.Instances) != 1 || es.Instances[0].Name != "home" || es.Instances[0].Connected || !slices.Equal(es.Instances[0].Off, []string{"workload_unhealthy"}) ||
		len(es.Events) != 1 || es.Events[0].SwitchedOn || !es.Events[0].Allowed || len(es.Events[0].Conditions) != 2 {
		t.Errorf("the event is offered, off: %+v", es)
	}

	who, err := a.access.Resolve(ctx, RunAs{Type: RunAsUser, ID: a.aliceU.ID})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := a.svc.draftCatalogue(ctx, who, false, "")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cat.Sources, func(s draftSource) bool { return s.Name == "home" })
	if i < 0 || !cat.Sources[i].Tools[0].SwitchedOff || cat.Sources[0].Name != servedSource || cat.Sources[0].Tools[0].SwitchedOff {
		t.Errorf("a draft may use them too, after what is ready: %+v", cat.Sources)
	}

	task, err := a.svc.Create(ctx, a.alice, listenTo("home", onSource("home", writeTask(scaleBinding()))))
	if err != nil {
		t.Fatal(err)
	}
	want := []SwitchOn{
		{Pipeline: "home", PipelineID: id, Kind: SwitchTool, Name: "scale", Title: "Scale"},
		{Pipeline: "home", PipelineID: id, Kind: SwitchTrigger, Name: "workload_unhealthy", Title: "Unhealthy"},
	}
	if task.Enabled || task.DisabledReason != reasonSwitchedOff || !slices.Equal(task.NeedsSwitchingOn, want) || task.Actions[0].Approvals != 1 {
		t.Fatalf("saved paused, saying what it waits for: enabled=%v %q %+v", task.Enabled, task.DisabledReason, task.NeedsSwitchingOn)
	}
	if on, err := a.svc.store.switches(ctx, []string{"home"}, nil); err != nil || len(on[0].tools)+len(on[0].triggers) != 0 {
		t.Errorf("saving switched something on: %+v %v", on, err)
	}
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); !errors.Is(err, ErrNeedsSwitchingOn) {
		t.Errorf("it does not run: %v", err)
	}
	if a.svc.actionTools(ctx, task, "") != nil {
		t.Error("and a run of it would be given nothing")
	}

	// Switched on, before the runner's first report.
	switchOn(t, a.harness, id, "{scale,delete_deployment}", `{"workload_unhealthy": {}}`)
	if s := spec("scale"); !s.SwitchedOn || !s.Allowed {
		t.Errorf("on: %+v", s)
	}
	if es := events(); !es.Events[0].SwitchedOn || len(es.Instances[0].Off) != 0 {
		t.Errorf("on: %+v", es)
	}
	if task, err = a.svc.Resume(ctx, a.alice, task.ID); err != nil || !task.Enabled {
		t.Errorf("it can be resumed: %v", err)
	}

	// Once the runner reports, its policy has the last word on what is on, and what is off is still offered.
	a.hub.mu.Lock()
	a.hub.extra = []string{"home"}
	served := *a.hub.served
	served.Policy.Tools = slices.DeleteFunc(slices.Clone(served.Policy.Tools), func(s pluginserve.ToolSummary) bool { return s.Name != "scale" })
	a.hub.served = &served
	a.hub.mu.Unlock()
	if s := spec("delete_deployment"); !s.SwitchedOn || s.Allowed {
		t.Errorf("the policy leaves it out: %+v", s)
	}
	if s := spec("workload_status"); s.SwitchedOn || !s.Allowed {
		t.Errorf("off, so still offered: %+v", s)
	}
	refused := onSource("home", writeTask(ActionBinding{Action: "delete_deployment"}))
	if _, err := a.svc.Create(ctx, a.alice, refused); err == nil || !strings.Contains(err.Error(), "does not allow delete_deployment") {
		t.Errorf("a tool the runner's policy leaves out does not save: %v", err)
	}
}

// Saving an agent and running it give the reason chat gives for a runner that allows no tools, and no name to someone who may not see pipelines.
func TestARunnerThatAllowsNoToolsSaysTheOneReason(t *testing.T) {
	a := newActionHarness(t)
	saved, err := a.svc.Create(t.Context(), a.alice, writeTask(scaleBinding()))
	if err != nil {
		t.Fatal(err)
	}
	a.hub.mu.Lock()
	served := *a.hub.served
	served.Policy.ToolsAllowed = false
	a.hub.served = &served
	a.hub.mu.Unlock()
	const reason, nothing = "does not allow tools to run. Whoever runs it can put that right", "that you can use. Check its name, or ask an administrator"
	if _, err := a.svc.lookupOffered(t.Context(), servedSource, "scale"); err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("the reason: %v", err)
	}
	// It is there, so nothing is waited for and no switch of Marmot's would help
	for want, by := range map[string]auth.Principal{nothing: auth.NewServiceAccountPrincipal("1", "x", nil, nil), reason: auth.NewServiceAccountPrincipal("1", "x", nil, []string{"ingestion:view"})} {
		if missing, err := a.svc.missingTool(t.Context(), saved, by); err != nil || missing == nil || missing.passing || !strings.Contains(missing.why, want) {
			t.Errorf("before a run: %+v, %v", missing, err)
		}
	}
	for _, may := range []bool{false, true} {
		want := nothing
		if may {
			want = reason
			a.access.perms = append(a.access.perms, "ingestion:view")
		}
		if _, err := a.svc.Create(t.Context(), a.alice, writeTask(scaleBinding())); err == nil || !strings.Contains(err.Error(), nothing) {
			t.Errorf("saving, as someone who may not see pipelines: %v", err)
		}
		if _, _, _, _, err := a.gov(t, saved, nil).actionContext(t.Context(), servedSource, "scale", true); !strings.Contains(denial(err), want) {
			t.Errorf("a run, seeing pipelines = %v: %v", may, err)
		}
	}
}

func TestWhatMarmotsRunnerCannotServeIsNotOffered(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.localPipeline(t, "inside", builtinPlugin)
	if _, err := a.svc.SourceActions(ctx, "inside"); !errors.Is(err, ErrSourceNotServed) {
		t.Errorf("its tools: %v", err)
	}
	if _, err := a.svc.Create(ctx, a.alice, onSource("inside", writeTask(scaleBinding()))); err == nil || !strings.Contains(err.Error(), `There is no pipeline "inside" that you can use`) {
		t.Errorf("saving with one, for someone who may not see pipelines: %v", err)
	}
	if _, err := a.svc.lookupOffered(ctx, "inside", "scale"); err == nil || !strings.Contains(err.Error(), `Tools cannot be switched on for pipeline "inside": its plugin `) {
		t.Errorf("why, for someone who may: %v", err)
	}
	in := listenTo("inside", writeTask())
	in.Trigger.On.Plugin = builtinPlugin
	if _, err := a.svc.Create(ctx, a.alice, in); err == nil || !strings.Contains(err.Error(), "trigger.on.events") {
		t.Errorf("listening to it: %v", err)
	}
	list, err := a.svc.ListEventSources(ctx, false)
	if err != nil || slices.ContainsFunc(list.Sources, func(s EventSource) bool { return s.Plugin == builtinPlugin }) {
		t.Errorf("its events are listed: %v", err)
	}
}

func TestASourceNothingServesSaysWhetherItsRunnerIsStarting(t *testing.T) {
	a := newActionHarness(t)
	for _, c := range []struct {
		on, starting bool
		err          error
		want         string
	}{
		{false, false, nil, `There is no pipeline "elsewhere" that you can use`},
		{true, true, nil, `The tools of pipeline "elsewhere" are still starting. Try again in a moment`},
		{true, false, nil, `The tools of pipeline "elsewhere" are not running. An administrator can see what they need in Settings > Plugins`},
		{false, false, errors.New("no database"), "no database"},
	} {
		a.svc.starting = func(context.Context, string) (bool, bool, error) { return c.on, c.starting, c.err }
		_, err := a.svc.lookupServed(t.Context(), "elsewhere", "scale")
		if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, errReportUnknown) != (c.err != nil) {
			t.Errorf("on %v, starting %v: %v", c.on, c.starting, err)
		}
	}
}

// partHub serves a pipeline of which only one tool is switched on.
type partHub struct {
	*fakeHub
	report *pluginserve.ServedTools
}

func (h *partHub) ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	if source == "home" {
		return h.report, true, nil
	}
	return h.fakeHub.ServedTools(ctx, source)
}

// With one tool of a pipeline on and another off, saving with the one that is off was refused by the policy of what runs now, beside a draft that said it would be saved paused.
func TestATaskSavesPausedForAToolThatIsOffBesideOneThatIsOn(t *testing.T) {
	a := newActionHarness(t)
	id := a.localPipeline(t, "home", localPlugin)
	a.ownedBy(t, "home", a.aliceU)
	switchOn(t, a.harness, id, "{workload_status}", "{}")
	m := testManifest()
	a.rebuild(&partHub{fakeHub: a.hub, report: &pluginserve.ServedTools{Manifest: m, ManifestDigest: pluginsdk.ManifestDigest(m),
		Policy: pluginserve.PolicySummary{ToolsAllowed: true, ApprovalTrust: "marmot", ApprovalMaxAge: "15m0s", Tools: []pluginserve.ToolSummary{{Name: "workload_status", Read: true}}}}}, fakeBox{})
	task, err := a.svc.Create(t.Context(), a.alice, onSource("home", writeTask(scaleBinding())))
	if err != nil {
		t.Fatal(err)
	}
	if task.Enabled || len(task.NeedsSwitchingOn) != 1 || task.NeedsSwitchingOn[0].Name != "scale" {
		t.Errorf("saved paused until it is on: %+v", task)
	}
}

// Saving one paused for a tool that is off says nothing yet of who could approve it, so that is settled before it can ask for anything.
func TestATaskSavedPausedCannotAskForWhatNobodyCouldApprove(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	db := a.svc.store.db
	id := a.localPipeline(t, "home", localPlugin)
	a.ownedBy(t, "home", a.aliceU)
	switchOn(t, a.harness, id, "{workload_status}", "{}")
	m := testManifest()
	serve := func(tools ...pluginserve.ToolSummary) {
		a.rebuild(&partHub{fakeHub: a.hub, report: &pluginserve.ServedTools{Manifest: m, ManifestDigest: pluginsdk.ManifestDigest(m),
			Policy: pluginserve.PolicySummary{ToolsAllowed: true, ApprovalTrust: "marmot", ApprovalMaxAge: "15m0s", Tools: append(tools, pluginserve.ToolSummary{Name: "workload_status", Read: true})}}}, fakeBox{})
	}
	serve()

	missing := scaleBinding()
	missing.Approvers = only("6f1c1c1e-0000-4000-8000-0000000000ff")
	if _, err := a.svc.Create(ctx, a.alice, onSource("home", writeTask(missing))); err == nil || !strings.Contains(err.Error(), "no person here") {
		t.Errorf("someone who is not here is refused though the tool is off: %v", err)
	}
	two := scaleBinding()
	two.Approvals, two.Approvers = 2, only(a.bob.ID)
	task, err := a.svc.Create(ctx, a.alice, onSource("home", writeTask(two)))
	if err != nil || task.Enabled {
		t.Fatalf("saved paused: %+v %v", task, err)
	}
	if _, err := a.svc.Resume(ctx, a.alice, task.ID); !errors.Is(err, ErrNeedsSwitchingOn) {
		t.Errorf("resumed while the tool is off: %v", err)
	}

	switchOn(t, a.harness, id, "{workload_status,scale}", "{}")
	serve(pluginserve.ToolSummary{Name: "scale", Approvals: 1})
	resumed := func(what string) {
		t.Helper()
		_, err := a.svc.Resume(ctx, a.alice, task.ID)
		var ve *ValidationError
		if !errors.As(err, &ve) || !strings.HasSuffix(ve.Message, "choose who approves its changes, then resume it") {
			t.Errorf("%s: resumed: %v", what, err)
		}
		if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err == nil {
			t.Errorf("%s: it ran", what)
		}
	}
	resumed("one approver for two approvals")
	call := scaleCall("api", 3)
	call.Source = "home"
	if _, err := a.gov(t, task, nil).ProposeAction(ctx, call); !strings.Contains(denial(err), "was paused") {
		t.Errorf("proposed while paused: %v", err)
	}
	// Were it resumed by a release that did not check, what it asks for is refused all the same
	if _, err := db.Exec(ctx, `UPDATE tasks SET enabled = true WHERE id = $1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.gov(t, task, nil).ProposeAction(ctx, call); !strings.Contains(denial(err), "nobody could approve it") {
		t.Errorf("proposed: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE tasks SET enabled = false WHERE id = $1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE users SET active = false WHERE id = $1`, a.bob.ID); err != nil {
		t.Fatal(err)
	}
	resumed("nobody left")
	var asked int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM task_action_proposals`).Scan(&asked); err != nil || asked != 0 || len(a.hub.executes) != 0 {
		t.Errorf("%d changes kept, %d carried out, %v", asked, len(a.hub.executes), err)
	}

	if _, err := db.Exec(ctx, `UPDATE users SET active = true WHERE id = $1`, a.bob.ID); err != nil {
		t.Fatal(err)
	}
	right := scaleBinding()
	right.Approvals, right.Approvers = 2, only(a.bob.ID, a.carol.ID)
	in := onSource("home", writeTask(right))
	if _, err := a.svc.Update(ctx, a.alice, task.ID, in); err != nil {
		t.Fatal(err)
	}
	if got, err := a.svc.Resume(ctx, a.alice, task.ID); err != nil || !got.Enabled {
		t.Errorf("with two people who may, it resumes: %v", err)
	}
}
