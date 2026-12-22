package tasks

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// --- checking a proposal, no database ---

func testCatalogue(t *testing.T) *draftCatalogue {
	t.Helper()
	m := testManifest()
	digest := pluginsdk.ManifestDigest(m)
	report := pluginsdk.ToolSpec{Name: "post_report", Title: "Post a report", Risk: pluginsdk.RiskBounded,
		Reversibility: pluginsdk.ReversibilityIrreversible, Targets: []pluginsdk.TargetKind{"discord/channel"},
		Params: []pluginsdk.ToolParam{{Name: "channel", Description: "Channel", Type: pluginsdk.ParamString, Required: true, MaxLength: 100}}}
	cat := &draftCatalogue{
		loc: time.UTC, now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		tools: map[string]draftTool{
			toolKey(servedSource, "workload_status"):   {spec: m[3], digest: digest},
			toolKey(servedSource, "scale"):             {spec: m[0], digest: digest, least: 1},
			toolKey(servedSource, "delete_deployment"): {spec: m[2], digest: digest, least: 2},
			toolKey("chat", "post_report"):             {spec: report, digest: "sha256:chat", least: 1, allowed: map[string][]string{"channel": {"homelab", "alerts"}}},
		},
		Events: []draftEventSource{
			{Kind: SourcePlugin, Plugin: "kubernetes", Sources: []string{servedSource}, Events: []draftEventInfo{{Name: "workload_unhealthy", Conditions: []string{"crash_looping"}}}},
			{Kind: SourcePipelines, Events: []draftEventInfo{{Name: EventIngestionFinished}}},
		},
	}
	return cat
}

func TestDraftCheckDropsWhatThePersonCannotGrant(t *testing.T) {
	cat := testCatalogue(t)
	d := cat.check(proposedTask{
		Name: "Watch payments", Instructions: "Check the payments api and report.",
		Tools: []proposedTool{
			{Source: servedSource, Action: "workload_status", Reason: "to see its health"},
			{Source: servedSource, Action: "drop_database", Reason: "made up"},
			{Source: "another-tenant", Action: "workload_status", Reason: "not theirs"},
			{Source: servedSource, Action: "scale", Reason: "to add replicas"},
			{Source: servedSource, Action: "workload_status", Reason: "twice"},
		},
	}, "the description")
	if len(d.Reads) != 1 || d.Reads[0].Binding.Action != "workload_status" || d.Reads[0].Binding.Approvals != 0 {
		t.Fatalf("the one known read is kept once: %+v", d.Reads)
	}
	if len(d.Writes) != 1 || d.Writes[0].Binding.Action != "scale" || d.Writes[0].Binding.Risk != int(pluginsdk.RiskCostly) {
		t.Fatalf("the known write is kept with the manifest's risk: %+v", d.Writes)
	}
	if len(d.Dropped) != 2 || !strings.Contains(d.Dropped[0], "drop_database") || !strings.Contains(d.Dropped[1], "another-tenant") {
		t.Fatalf("an unknown tool and a source outside the catalogue are dropped with a note: %q", d.Dropped)
	}
	if d.Trigger.Type != TriggerManual || d.Name != "Watch payments" {
		t.Errorf("no timing runs when asked: %+v", d)
	}
}

func TestDraftCheckKeepsTheSummaryPlain(t *testing.T) {
	cat := testCatalogue(t)
	d := cat.check(proposedTask{
		Instructions: "x",
		Summary:      "Every morning at 08:00, checks the cluster and posts a report to #homelab.\u202e",
		Steps: []string{
			"Check which workloads are unhealthy",
			"Call workload_status on each deployment",
			"Count restarts with `kube_pod_container_status_restarts_total{namespace=\"pa\"}`",
			"",
			"Check which workloads are unhealthy",
			"Read recent events for anything failing",
			"Post a short report to #homelab",
			"Say when everything is healthy",
			"Note what changed since yesterday",
			"One step too many",
		},
		Questions: []proposedQuestion{
			{Question: "Which channel should it post to?", Options: []string{"#homelab", "#alerts", "#homelab", "", "#a", "#b", "#c"}},
			{Question: "Anything to leave out?", Options: []string{"Nothing"}},
			{Question: " "},
			{Question: "Which channel should it post to?"},
			{Question: "Weekdays only?"},
			{Question: "A fourth question"},
		},
	}, "x")
	if d.Summary != "Every morning at 08:00, checks the cluster and posts a report to #homelab." {
		t.Errorf("the summary is one clean line: %q", d.Summary)
	}
	want := []string{"Check which workloads are unhealthy", "Read recent events for anything failing", "Post a short report to #homelab",
		"Say when everything is healthy", "Note what changed since yesterday"}
	if strings.Join(d.Steps, "|") != strings.Join(want, "|") {
		t.Errorf("steps that name a tool or quote a query are left out, and at most %d are kept: %q", maxDraftSteps, d.Steps)
	}
	if len(d.Questions) != maxDraftQuestions || d.Questions[0].Question != "Which channel should it post to?" ||
		strings.Join(d.Questions[0].Options, ",") != "#homelab,#alerts,#a,#b" || len(d.Questions[1].Options) != 0 || d.Questions[2].Question != "Weekdays only?" {
		t.Errorf("a few short questions, each with up to %d distinct options and none when there is no choice: %+v", maxDraftOptions, d.Questions)
	}
}

func TestDraftCheckNeverGoesBelowThePolicyFloor(t *testing.T) {
	cat := testCatalogue(t)
	for asked, want := range map[int]int{0: 2, 1: 2, 3: 3, 99: maxApprovals} {
		d := cat.check(proposedTask{Instructions: "x", Tools: []proposedTool{{Source: servedSource, Action: "delete_deployment", Approvals: asked}}}, "x")
		if len(d.Writes) != 1 || d.Writes[0].Binding.Approvals != want {
			t.Errorf("asked for %d approvals on a destructive tool, want %d: %+v", asked, want, d.Writes)
		}
	}
}

func TestDraftCheckLimitsToValuesThePolicyAllows(t *testing.T) {
	cat := testCatalogue(t)
	d := cat.check(proposedTask{Instructions: "x", Tools: []proposedTool{{
		Source: "chat", Action: "post_report", DeliversResults: true,
		Limit: map[string][]string{"channel": {"homelab", "general"}, "colour": {"red"}},
	}}}, "x")
	if len(d.Writes) != 1 || !d.Writes[0].DeliversResults {
		t.Fatalf("the report is a write that delivers results: %+v", d.Writes)
	}
	got := d.Writes[0].Binding.Params
	if len(got) != 1 || strings.Join(got["channel"].Values, ",") != "homelab" {
		t.Fatalf("only the allowed channel is kept: %+v", got)
	}
	if len(d.Dropped) != 2 {
		t.Errorf("the channel the policy does not allow and the unknown parameter are noted: %q", d.Dropped)
	}
}

func TestDraftCheckTriggers(t *testing.T) {
	cat := testCatalogue(t)
	cat.loc, _ = time.LoadLocation("Europe/Berlin")
	d := cat.check(proposedTask{Instructions: "x", When: proposedWhen{Type: TriggerSchedule, Cron: "0 8 * * *", Summary: "Every morning at 08:00"}}, "x")
	if d.Trigger.Type != TriggerSchedule || d.Trigger.Cron != "0 7 * * *" || d.When != "Every morning at 08:00" {
		t.Errorf("a morning in Berlin in December is 07:00 UTC: %+v %q", d.Trigger, d.When)
	}
	d = cat.check(proposedTask{Instructions: "x", When: proposedWhen{Type: TriggerEvent, Event: &EventTrigger{
		SourceKind: SourcePlugin, Plugin: "kubernetes", Events: []string{"workload_unhealthy/crash_looping"}, Sources: []string{servedSource},
	}}}, "x")
	if d.Trigger.Type != TriggerEvent || d.Trigger.On.Plugin != "kubernetes" || d.Trigger.Repeat != RepeatAfterCooldown {
		t.Errorf("a cluster trigger from the catalogue is kept with its rate controls: %+v", d.Trigger)
	}
	for name, w := range map[string]proposedWhen{
		"a plugin nobody serves": {Type: TriggerEvent, Event: &EventTrigger{SourceKind: SourcePlugin, Plugin: "flux", Events: []string{"resource_not_ready"}}},
		"a condition not sent":   {Type: TriggerEvent, Event: &EventTrigger{SourceKind: SourcePlugin, Plugin: "kubernetes", Events: []string{"workload_unhealthy/oom"}}},
		"a source not its own":   {Type: TriggerEvent, Event: &EventTrigger{SourceKind: SourcePlugin, Plugin: "kubernetes", Events: []string{"workload_unhealthy"}, Sources: []string{"prod"}}},
		"every minute":           {Type: TriggerSchedule, Cron: "* * * * *"},
		"a time gone by":         {Type: TriggerOnce, RunAt: "2020-01-01T09:00"},
		"no such type":           {Type: "sometimes"},
	} {
		d := cat.check(proposedTask{Instructions: "x", When: w}, "x")
		if d.Trigger.Type != TriggerManual || len(d.Dropped) != 1 || d.When != "" {
			t.Errorf("%s falls back to running when asked, with a note: %+v %q", name, d.Trigger, d.Dropped)
		}
	}
}

func TestDraftCheckKeepsTheDescriptionWhenTheInstructionsAreUnusable(t *testing.T) {
	d := testCatalogue(t).check(proposedTask{Name: "bad\u202ename", Instructions: "  "}, "How many orders came in yesterday?")
	if d.Prompt != "How many orders came in yesterday?" || d.Name != "How many orders came in yesterday?" {
		t.Errorf("the person's words stand in: %q %q", d.Prompt, d.Name)
	}
}

func TestCronToUTC(t *testing.T) {
	winter := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct{ zone, in, want string }{
		{"UTC", "0 8 * * *", "0 8 * * *"},
		{"Europe/London", "0 8 * * *", "0 8 * * *"},
		{"Europe/Berlin", "0 8 * * 1-5", "0 7 * * 1-5"},
		{"America/New_York", "30 20 * * 1-5", "30 1 * * 2,3,4,5,6"},
		{"Asia/Kolkata", "0 8 * * *", "30 2 * * *"},
		{"Pacific/Auckland", "0 8 * * 1", "0 19 * * 0"},
		{"Europe/Berlin", "0 * * * *", "0 * * * *"},
		{"Europe/Berlin", "0 8,20 * * *", "0 7,19 * * *"},
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		got, err := cronToUTC(c.in, loc, winter)
		if err != nil || got != c.want {
			t.Errorf("%s %q: got %q, %v; want %q", c.zone, c.in, got, err, c.want)
		}
	}
	auckland, _ := time.LoadLocation("Pacific/Auckland")
	kolkata, _ := time.LoadLocation("Asia/Kolkata")
	for name, c := range map[string]struct {
		loc *time.Location
		in  string
	}{
		"a day of the month that moves": {auckland, "0 8 1 * *"},
		"hours on different days":       {auckland, "0 8,15 * * *"},
		"a step in the hours":           {auckland, "0 */2 * * *"},
		"hourly by part of an hour":     {kolkata, "0 * * * *"},
		"not cron":                      {auckland, "every day"},
	} {
		if got, err := cronToUTC(c.in, c.loc, winter); err == nil {
			t.Errorf("%s is refused rather than guessed: %q", name, got)
		}
	}
}

func TestCronFromUTCReversesCronToUTC(t *testing.T) {
	winter := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct{ zone, in string }{
		{"UTC", "0 8 * * *"},
		{"Europe/Berlin", "0 8 * * 1-5"},
		{"Asia/Kolkata", "0 8 * * *"},
		{"Pacific/Auckland", "0 8 * * 1"},
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		utc, err := cronToUTC(c.in, loc, winter)
		if err != nil {
			t.Fatal(err)
		}
		back, err := cronFromUTC(utc, loc, winter)
		if err != nil {
			t.Fatalf("%s %q: %v", c.zone, utc, err)
		}
		again, _ := cronToUTC(back, loc, winter)
		if again != utc {
			t.Errorf("%s: %q in their time is %q, which is %q in UTC again", c.zone, utc, back, again)
		}
	}
}

func TestDraftUserTurnStartsFromTheCurrentTask(t *testing.T) {
	cat := testCatalogue(t)
	berlin, _ := time.LoadLocation("Europe/Berlin")
	cat.loc = berlin
	user, err := draftUserTurn(cat, DraftInput{Description: "Morning report", Current: &DraftCurrent{
		Name:    "Morning report",
		Trigger: Trigger{Type: TriggerSchedule, Cron: "0 7 * * *"},
		Actions: []ActionBinding{
			{Source: servedSource, Action: "workload_status"},
			{Source: "chat", Action: "post_report", Approvals: 0, Params: map[string]ParamNarrowing{"channel": {Values: []string{"homelab"}}}},
			{Source: "gone", Action: "workload_status"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := between(user, "<current_task>\n", "\n</current_task>")
	if !ok {
		t.Fatalf("the current task is in the turn: %s", user)
	}
	var v draftCurrentView
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	if v.Name != "Morning report" || v.When.Type != TriggerSchedule || v.When.Cron != "0 8 * * *" {
		t.Errorf("the name and the schedule in their time: %+v", v)
	}
	if len(v.Tools) != 2 || v.Tools[0].NoApproval || !v.Tools[1].NoApproval || v.Tools[1].Limit["channel"][0] != "homelab" {
		t.Errorf("only the tools still offered, a write saying it needs no approval: %+v", v.Tools)
	}
}

// --- drafting end to end, with a fake model and a database ---

func TestDraftWithAFakeModel(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	var sent []llm.Turn
	a.model.replies = []func(llm.Turn) *llm.Reply{func(turn llm.Turn) *llm.Reply {
		sent = append(sent, turn)
		return reply(toolCall("c1", draftToolName, map[string]any{
			"name": "Restart crash looping pods", "instructions": "When a deployment crash loops, look at it and propose a restart.",
			"summary": "When a deployment crash loops, looks at it and proposes a restart.",
			"steps":   []string{"Look at the deployment's pods", "Propose a restart"},
			"when": map[string]any{"type": "event", "summary": "When a deployment crash loops", "event": map[string]any{
				"source_kind": "plugin", "plugin": "kubernetes", "events": []string{"workload_unhealthy"}}},
			"tools": []map[string]any{
				{"source": servedSource, "action": "workload_status", "reason": "to look first"},
				{"source": servedSource, "action": "rollout_restart", "reason": "to restart it", "approvals": 0},
				{"source": "prod-eu", "action": "rollout_restart", "reason": "not served"},
			},
			"assumptions": []string{"Any namespace"}, "questions": []map[string]any{{"question": "Which namespaces?", "options": []string{"All", "Only pa"}}},
		}))(turn)
	}}
	d, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Restart crash looping pods", TimeZone: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Trigger.Type != TriggerEvent || len(d.Reads) != 1 || len(d.Writes) != 1 || d.Writes[0].Binding.Approvals != 1 || len(d.Dropped) != 1 {
		t.Fatalf("the draft is checked against what alice may grant: %+v", d)
	}
	if d.Summary == "" || len(d.Steps) != 2 || len(d.Questions) != 1 || len(d.Questions[0].Options) != 2 || d.Writes[0].Plugin != "kubernetes" {
		t.Errorf("the summary, steps, questions and each tool's plugin come through: %+v", d)
	}
	if d.Model != "scripted" || d.ID == "" {
		t.Errorf("the draft names its model and has an id: %+v", d)
	}
	// The tool on prod-eu is sent back once; the script has no fix, so the first draft stands with its note
	if len(a.model.turns) != 2 || len(a.model.turns[1].Results) != 1 {
		t.Fatalf("the unknown tool is sent back to the model: %+v", a.model.turns)
	}
	if len(sent) != 1 || !strings.Contains(sent[0].Text, "<description>\nRestart crash looping pods\n</description>") ||
		!strings.Contains(sent[0].Text, `"action":"rollout_restart"`) || !strings.Contains(sent[0].Text, `"time_zone":"Europe/London"`) {
		t.Fatalf("one call, with the description and the catalogue: %+v", sent)
	}

	var body string
	if err := a.svc.store.db.QueryRow(ctx, `SELECT body FROM task_action_events WHERE kind = $1`, EventTaskDrafted).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Actor  string         `json:"actor"`
		Detail map[string]any `json:"detail"`
	}
	if err := json.Unmarshal([]byte(body), &entry); err != nil {
		t.Fatal(err)
	}
	logged := entry.Detail
	if entry.Actor != a.alice.name() || logged["draft_id"] != d.ID || logged["model"] != "scripted" || len(logged["prompt_sha256"].(string)) != 64 ||
		len(logged["tools"].([]any)) != 2 {
		t.Fatalf("the draft is in the action log with its prompt hash and tools: %v", logged)
	}

	in := Input{Name: d.Name, Prompt: d.Prompt, Trigger: d.Trigger, DraftID: d.ID}
	for _, x := range append(d.Reads, d.Writes...) {
		in.Actions = append(in.Actions, x.Binding)
	}
	task, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatalf("the draft saves as it stands: %v", err)
	}
	taskEvents, err := a.svc.ListActionEvents(ctx, "", task.ID, 10)
	if err != nil || len(taskEvents) != 1 || taskEvents[0].Kind != EventTaskCreatedFromDraft || !strings.Contains(string(taskEvents[0].Detail), d.ID) {
		t.Fatalf("the task's log names the draft: %+v %v", taskEvents, err)
	}
}

func TestDraftOffersNothingOnSourcesThePersonCannotActOn(t *testing.T) {
	a := newActionHarness(t)
	a.access.perms = []string{"assets:view"}
	a.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", draftToolName, map[string]any{
		"name": "x", "instructions": "Look at the payments api.", "when": map[string]any{"type": "manual"},
		"tools": []map[string]any{{"source": servedSource, "action": "workload_status", "reason": "x"}},
	}))}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Look at the payments api"})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Reads) != 0 || len(d.Dropped) != 1 {
		t.Fatalf("without assets:query on the source its tools are not grantable: %+v", d)
	}
	if strings.Contains(a.model.turns[0].Text, `"workload_status"`) {
		t.Error("the model is not even told about the source")
	}
}

func TestADraftTheModelIsTooBusyForSaysSo(t *testing.T) {
	a := newActionHarness(t)
	a.model.err = &llm.RateLimitError{StatusCode: 429, RetryAfter: time.Hour, Err: errors.New("429")}
	_, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Count orders"})
	if !errors.Is(err, ErrDraftBusy) {
		t.Fatalf("err = %v, want ErrDraftBusy", err)
	}
	if wait, ok := llm.RetryAfter(err); !ok || wait != time.Hour {
		t.Errorf("the wait is lost: %s %v", wait, ok)
	}
	if len(a.model.turns) != 1 {
		t.Errorf("the model was asked %d times", len(a.model.turns))
	}
}

func TestDraftFailuresAndRateLimit(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	wrong := draftProposal("0 8 * * *")
	a.model.replies = []func(llm.Turn) *llm.Reply{
		func(llm.Turn) *llm.Reply { return &llm.Reply{Text: "Sure! Here is a task.", Stop: llm.StopEnd} },
		func(llm.Turn) *llm.Reply { return &llm.Reply{Stop: llm.StopRefusal} },
		wrong, wrong, wrong,
	}
	if _, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Count orders"}); !errors.Is(err, ErrDraftFailed) {
		t.Fatalf("a reply without a proposal fails so the person can set it up themselves: %v", err)
	}
	// A draft that never converges makes every repair round it may, on one token
	if d, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Check the workloads every day at 09:00"}); err != nil || len(d.Dropped) != 1 {
		t.Fatalf("it comes back with what is left as a note: %+v %v", d, err)
	}
	if _, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Count orders"}); !errors.Is(err, ErrDraftFailed) {
		t.Fatalf("a model that stops answering fails the draft: %v", err)
	}
	if _, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: " "}); err == nil {
		t.Error("an empty description is refused")
	}
	// The fake model has no more replies, so the drafts that reach it fail; the clock stands still, so no token comes back.
	var err error
	for range draftBurst {
		if _, err = a.svc.Draft(ctx, a.alice, DraftInput{Description: "Count orders"}); errors.Is(err, ErrDraftRateLimited) {
			break
		}
	}
	if !errors.Is(err, ErrDraftRateLimited) {
		t.Fatalf("drafting is rate limited per person: %v", err)
	}
	// The first draft's prose answer is asked once more, so it took two calls, and the second made 1+maxDraftRepairs; every other draft one.
	if got := len(a.model.turns); got != draftBurst+1+maxDraftRepairs {
		t.Errorf("a refused draft never reaches the model, and repairs take no token of their own: %d calls", got)
	}
}

func TestDraftAsksOnceMoreWhenTheModelAnswersInProse(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = []func(llm.Turn) *llm.Reply{
		func(llm.Turn) *llm.Reply { return &llm.Reply{Text: "Here is a plan: list the tables."} },
		reply(toolCall("c1", draftToolName, map[string]any{
			"name": "Busy tables", "instructions": "List the busiest tables.", "when": map[string]any{"type": "manual"},
		})),
	}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the busiest tables"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "Busy tables" || len(a.model.turns) != 2 || !strings.Contains(a.model.turns[1].Text, draftToolName) {
		t.Fatalf("a prose answer gets one nudge, then the draft: %+v turns=%d", d, len(a.model.turns))
	}
}

func TestProposedQuestionAcceptsText(t *testing.T) {
	var p struct {
		Questions []proposedQuestion `json:"questions"`
	}
	if err := json.Unmarshal([]byte(`{"questions":["Which channel?",{"question":"When?","options":["9am","5pm"]}]}`), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Questions) != 2 || p.Questions[0].Question != "Which channel?" || p.Questions[1].Options[1] != "5pm" {
		t.Fatalf("got %+v", p.Questions)
	}
}
