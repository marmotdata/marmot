package tasks

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// --- reading loose proposals, no database ---

func TestProposedTaskReadsLooseShapes(t *testing.T) {
	var p proposedTask
	raw := `{
		"name": 42, "summary": ["Checks the cluster", "every morning"],
		"steps": "- Check the workloads\n2. Post a report\n",
		"instructions": ["Check every workload.", "Report what is broken."],
		"when": "0 9 * * 1-5",
		"tools": {"action": "chat/post_report", "reason": "to post", "approvals": "2", "no_approval": "yes",
			"approvers": ["DevEx", {"type": "robot", "name": "sam"}, {"type": "user", "username": "bob"}, 7],
			"limit": {"channel": "homelab", "replicas": 3, "kind": ["deployment"], "broken": {"x": 1}},
			"delivers_results": "true"},
		"assumptions": "All namespaces",
		"questions": "Which channel?"
	}`
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	if p.Name != "42" || p.Summary != "Checks the cluster every morning" || p.Instructions != "Check every workload.\nReport what is broken." {
		t.Errorf("text fields are read from numbers and lists: %+v", p)
	}
	if strings.Join(p.Steps, "|") != "Check the workloads|Post a report" || strings.Join(p.Assumptions, "|") != "All namespaces" {
		t.Errorf("a list written as lines loses its bullets: %q %q", p.Steps, p.Assumptions)
	}
	if p.When.Type != TriggerSchedule || p.When.Cron != "0 9 * * 1-5" {
		t.Errorf("a bare cron expression is a schedule: %+v", p.When)
	}
	if len(p.Tools) != 1 {
		t.Fatalf("one tool where a list was asked for is a list of one: %+v", p.Tools)
	}
	tool := p.Tools[0]
	if tool.Source != "chat" || tool.Action != "post_report" || tool.Approvals != 2 || !tool.NoApproval || !tool.DeliversResults {
		t.Errorf("source/action as one, and numbers and booleans as text, are read: %+v", tool)
	}
	want := []proposedApprover{{Name: "DevEx"}, {Name: "sam"}, {Type: ApproverUser, Name: "bob"}}
	if !slices.Equal(tool.Approvers, want) {
		t.Errorf("approvers by name alone, with a made up type ignored: %+v", tool.Approvers)
	}
	if !maps.EqualFunc(tool.Limit, map[string][]string{"channel": {"homelab"}, "replicas": {"3"}, "kind": {"deployment"}}, slices.Equal) {
		t.Errorf("a limit's single values are lists of one, and one that cannot be read is left out: %v", tool.Limit)
	}
	if len(p.Questions) != 1 || p.Questions[0].Question != "Which channel?" {
		t.Errorf("one question as text: %+v", p.Questions)
	}
}

func TestProposedTaskKeepsADraftWhenOptionalFieldsAreMalformed(t *testing.T) {
	for name, raw := range map[string]string{
		"wrong types":       `{"name": "Busy tables", "instructions": "List them.", "steps": 7, "when": 3, "tools": "none", "assumptions": {"a": 1}, "questions": 5}`,
		"bad tool items":    `{"name": "Busy tables", "instructions": "List them.", "tools": [1, "x", null, {"source": "k8s", "action": "workload_status", "approvals": "many", "limit": "all"}]}`,
		"a broken event":    `{"name": "Busy tables", "instructions": "List them.", "when": {"type": "event", "event": {"source_kind": "plugin", "plugin": "kubernetes", "events": "workload_unhealthy", "filter": "x"}}}`,
		"options as text":   `{"name": "Busy tables", "instructions": "List them.", "questions": [{"question": "Which?", "options": "a\nb"}]}`,
		"input as a string": `"{\"name\": \"Busy tables\", \"instructions\": \"List them.\"}"`,
	} {
		var p proposedTask
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Errorf("%s: the draft is lost: %v", name, err)
			continue
		}
		if p.Name != "Busy tables" || p.Instructions != "List them." {
			t.Errorf("%s: the fields that are fine are kept: %+v", name, p)
		}
		switch name {
		case "bad tool items":
			if len(p.Tools) != 1 || p.Tools[0].Approvals != 0 || p.Tools[0].Limit != nil {
				t.Errorf("only the tool that reads is kept, without what does not: %+v", p.Tools)
			}
		case "a broken event":
			if p.When.Event == nil || strings.Join(p.When.Event.Events, ",") != "workload_unhealthy" {
				t.Errorf("an event with one bad field keeps the rest: %+v", p.When.Event)
			}
		case "options as text":
			if len(p.Questions) != 1 || strings.Join(p.Questions[0].Options, ",") != "a,b" {
				t.Errorf("options written as lines: %+v", p.Questions)
			}
		}
	}
	var p proposedTask
	if err := json.Unmarshal([]byte(`["not", "a", "task"]`), &p); err == nil {
		t.Error("something that is not a proposal at all is refused")
	}
}

func TestProposedWhenWithoutAType(t *testing.T) {
	for raw, want := range map[string]string{
		`{"cron": "0 9 * * 1-5"}`:        TriggerSchedule,
		`{"run_at": "2027-01-04T09:00"}`: TriggerOnce,
		`{"event": {"source_kind": "pipelines", "events": ["ingestion.finished"]}}`: TriggerEvent,
		`{"summary": "When asked"}`:               "",
		`{"schedule": "30 18 * * *"}`:             TriggerSchedule,
		`{"type": "cron", "cron": "30 18 * * *"}`: TriggerSchedule,
		`{"source_kind": "plugin", "plugin": "kubernetes", "events": ["workload_unhealthy"]}`: TriggerEvent,
	} {
		if got := looseWhen(json.RawMessage(raw)); got.Type != want {
			t.Errorf("%s: type %q, want %q", raw, got.Type, want)
		}
	}
	var q proposedQuestion
	if err := json.Unmarshal([]byte(`{"text": "Which channel?", "options": ["a", "b"]}`), &q); err != nil || q.Question != "Which channel?" {
		t.Errorf("a question under text: %+v %v", q, err)
	}
}

func TestProposalInText(t *testing.T) {
	for text, want := range map[string]bool{
		`{"name": "x", "instructions": "y"}`:             true,
		"```json\n{\"name\": \"x\", \"tools\": []}\n```": true,
		`Here is the plan: {"instructions": "y"}`:        false,
		`{"answer": 42}`:        false,
		`Sure! Here is a task.`: false,
	} {
		if _, ok := proposalInText(text); ok != want {
			t.Errorf("%q: %v, want %v", text, ok, want)
		}
	}
}

// --- checks against the person's words, no database ---

func reviewCatalogue(t *testing.T, said string) *draftCatalogue {
	t.Helper()
	cat := testCatalogue(t)
	cat.said = strings.ToLower(said)
	cat.Sources = []draftSource{{Name: "payments-db", Plugin: "postgres"}}
	cat.tools[toolKey("payments-db", "run_query")] = draftTool{spec: testManifest()[3], plugin: "postgres"}
	return cat
}

func issueCodes(issues []draftIssue) (fix, notes []string) {
	fix, notes = []string{}, []string{}
	for _, i := range issues {
		if i.Fix != "" {
			fix = append(fix, i.Code)
		} else {
			notes = append(notes, i.Code)
		}
	}
	return fix, notes
}

func TestDraftConsistency(t *testing.T) {
	status := proposedTool{Source: servedSource, Action: "workload_status", Reason: "x"}
	post := proposedTool{Source: "chat", Action: "post_report", Reason: "x", DeliversResults: true, Limit: map[string][]string{"channel": {"homelab"}}}
	daily := func(cron string) proposedWhen { return proposedWhen{Type: TriggerSchedule, Cron: cron} }
	for _, c := range []struct {
		name, said  string
		p           proposedTask
		fix, notes  []string
		fixContains string
	}{
		{name: "a draft that matches", said: "Every weekday at 9am, check the workloads and post to #homelab.",
			p: proposedTask{Instructions: "Use workload_status, then post_report.", When: daily("0 9 * * 1-5"), Tools: []proposedTool{status, post}}},
		{name: "another time", said: "Check the workloads every day at 09:00.",
			p:   proposedTask{Instructions: "x", When: daily("0 8 * * *"), Tools: []proposedTool{status}},
			fix: []string{"schedule_mismatch"}, fixContains: "09:00"},
		{name: "every day for weekdays", said: "Check the workloads on weekdays at 18:30.",
			p:   proposedTask{Instructions: "x", When: daily("30 18 * * *"), Tools: []proposedTool{status}},
			fix: []string{"schedule_mismatch"}, fixContains: "Monday"},
		{name: "no schedule", said: "Check the workloads every morning.",
			p:   proposedTask{Instructions: "x", Tools: []proposedTool{status}},
			fix: []string{"schedule_missing"}},
		{name: "no event", said: "Whenever a deployment crash loops, look at it.",
			p:   proposedTask{Instructions: "x", Tools: []proposedTool{status}},
			fix: []string{"event_missing"}},
		{name: "a channel not posted to", said: "Check the workloads and post to #alerts.",
			p:   proposedTask{Instructions: "x", Tools: []proposedTool{status, post}},
			fix: []string{"channel_unbound"}, fixContains: "alerts"},
		{name: "a channel no write may use", said: "Check the workloads and post to #general.",
			p:     proposedTask{Instructions: "x", Tools: []proposedTool{status, post}},
			notes: []string{"channel_unavailable"}},
		{name: "a chat that is not connected", said: "Check the workloads and send the result to Discord.",
			p:     proposedTask{Instructions: "x", Tools: []proposedTool{status}},
			notes: []string{"destination_unavailable"}},
		{name: "a source left out", said: "Check the workloads and the payments-db.",
			p:   proposedTask{Instructions: "x", Tools: []proposedTool{status}},
			fix: []string{"source_unbound"}, fixContains: "payments-db"},
		{name: "a change with nothing to make it", said: "Check the workloads and scale up any that are slow.",
			p:   proposedTask{Instructions: "x", Tools: []proposedTool{status}},
			fix: []string{"write_unbound"}, fixContains: "k8s/scale"},
		{name: "a change the person rules out", said: "Check the workloads, but never delete or restart anything.",
			p: proposedTask{Instructions: "x", Tools: []proposedTool{status}}},
		{name: "instructions that use a tool not given", said: "Check the workloads.",
			p:   proposedTask{Instructions: "Use workload_status, then delete_deployment on what is stuck.", Tools: []proposedTool{status}},
			fix: []string{"tool_unbound"}, fixContains: "delete_deployment"},
		{name: "an approver the person named", said: "Scale it up; Sam approves.",
			p:     proposedTask{Instructions: "x", Tools: []proposedTool{{Source: servedSource, Action: "scale", Approvers: []proposedApprover{{Name: "Sam"}}}}},
			notes: []string{"approver_unknown"}},
		{name: "an approver the model made up", said: "Scale it up.",
			p:   proposedTask{Instructions: "x", Tools: []proposedTool{{Source: servedSource, Action: "scale", Approvers: []proposedApprover{{Name: "Sam"}}}}},
			fix: []string{"approver_unknown"}},
		{name: "no approval where it is needed", said: "Scale it up, no approval needed.",
			p:     proposedTask{Instructions: "x", Tools: []proposedTool{{Source: servedSource, Action: "scale", NoApproval: true}}},
			notes: []string{"no_approval_not_allowed"}},
		{name: "a channel the person named that the policy refuses", said: "Post to #general.",
			p: proposedTask{Instructions: "x", Tools: []proposedTool{{Source: "chat", Action: "post_report", DeliversResults: true,
				Limit: map[string][]string{"channel": {"general"}}}}},
			notes: []string{"limit_value_not_allowed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cat := reviewCatalogue(t, c.said)
			d := cat.check(c.p, c.said)
			issues := append(slices.Clone(d.issues), cat.consistency(c.p, d, d.issues)...)
			fix, notes := issueCodes(issues)
			if !slices.Equal(fix, cmpOr(c.fix)) || !slices.Equal(notes, cmpOr(c.notes)) {
				t.Fatalf("got fix %v notes %v, want fix %v notes %v: %+v", fix, notes, c.fix, c.notes, issues)
			}
			if c.fixContains != "" && !strings.Contains(issues[0].Fix, c.fixContains) {
				t.Errorf("the fix says what to change: %q", issues[0].Fix)
			}
		})
	}
}

func cmpOr(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func TestDraftTimesAndDays(t *testing.T) {
	if got := clockTimes("at 9am, 21:30 and 8.15 pm, or noon"); !slices.Equal(got, []int{9 * 60, 20*60 + 15, 21*60 + 30, 12 * 60}) {
		t.Errorf("times: %v", got)
	}
	if got := clockTimes("at half past 6 pm, quarter to 7pm and half 8 a.m., or from 6 to 9pm"); !slices.Equal(got, []int{21 * 60}) {
		t.Errorf("an hour that is only a part of the time: %v", got)
	}
	if got := clockTimes("version 1.20 of postgres, 3 pods"); len(got) != 0 {
		t.Errorf("numbers are not times: %v", got)
	}
	if got := weekdays("on mondays and every friday"); !slices.Equal(got, []int{1, 5}) {
		t.Errorf("days: %v", got)
	}
	if !containsWord("check payments-db now", "payments-db") || containsWord("check payments-db-replica", "payments-db") {
		t.Error("a name is matched whole")
	}
	if !mentions("restarting it", "restart") || mentions("do not restart it", "restart") || mentions("restartable", "restart") {
		t.Error("a verb is matched in its forms, and not when ruled out")
	}
}

// --- the repair loop, with a scripted model and a database ---

func draftProposal(cron string, extra ...map[string]any) func(llm.Turn) *llm.Reply {
	tools := []map[string]any{{"source": servedSource, "action": "workload_status", "reason": "to see their health"}}
	tools = append(tools, extra...)
	return reply(toolCall("c1", draftToolName, map[string]any{
		"name": "Workload check", "instructions": "Check every workload and say which are unhealthy.",
		"when":  map[string]any{"type": "schedule", "cron": cron, "summary": "Every day"},
		"tools": tools,
	}))
}

func lastDraftLog(t *testing.T, a *actionHarness) map[string]any {
	t.Helper()
	var body string
	if err := a.svc.store.db.QueryRow(t.Context(), `SELECT body FROM task_action_events WHERE kind = $1 ORDER BY seq DESC LIMIT 1`, EventTaskDrafted).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Detail map[string]any `json:"detail"`
	}
	if err := json.Unmarshal([]byte(body), &entry); err != nil {
		t.Fatal(err)
	}
	return entry.Detail
}

func TestDraftRepairFixesTheDraftInOneRound(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = []func(llm.Turn) *llm.Reply{
		draftProposal("0 8 * * *", map[string]any{"source": servedSource, "action": "drop_database", "reason": "made up"}),
		draftProposal("0 9 * * *"),
	}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Check the workloads every day at 09:00"})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.model.turns) != 2 {
		t.Fatalf("one repair round: %d calls", len(a.model.turns))
	}
	r := a.model.turns[1].Results
	if len(r) != 1 || r[0].CallID != "c1" || !r[0].IsError || a.model.turns[1].Text != "" ||
		!strings.Contains(r[0].Content, "09:00") || !strings.Contains(r[0].Content, "drop_database") {
		t.Fatalf("the problems go back as the proposal's result: %+v", a.model.turns[1])
	}
	if d.Trigger.Cron != "0 9 * * *" || len(d.Dropped) != 0 || len(d.Reads) != 1 {
		t.Fatalf("the fixed draft comes back clean: %+v", d)
	}
	if logged := lastDraftLog(t, a); logged["repairs"] != float64(1) || len(logged["unresolved"].([]any)) != 0 {
		t.Errorf("the action log counts the round: %v", logged)
	}
}

func TestDraftRepairStopsAndKeepsTheDraftWithNotes(t *testing.T) {
	a := newActionHarness(t)
	wrong := draftProposal("0 8 * * *")
	a.model.replies = []func(llm.Turn) *llm.Reply{wrong, wrong, wrong, wrong}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Check the workloads every day at 09:00"})
	if err != nil {
		t.Fatalf("a draft that does not converge is still a draft: %v", err)
	}
	if len(a.model.turns) != 1+maxDraftRepairs {
		t.Fatalf("at most %d repair rounds: %d calls", maxDraftRepairs, len(a.model.turns))
	}
	if d.Trigger.Cron != "0 8 * * *" || len(d.Dropped) != 1 || !strings.Contains(d.Dropped[0], "09:00") {
		t.Fatalf("what is left is a note for the person: %+v", d.Dropped)
	}
	if logged := lastDraftLog(t, a); logged["repairs"] != float64(maxDraftRepairs) || len(logged["unresolved"].([]any)) != 1 {
		t.Errorf("the action log counts the rounds and what is left: %v", logged)
	}
}

func TestDraftRepairWhenTheModelWritesTheProposalAsText(t *testing.T) {
	a := newActionHarness(t)
	asText := func(cron string) func(llm.Turn) *llm.Reply {
		return func(llm.Turn) *llm.Reply {
			return &llm.Reply{Stop: llm.StopEnd, Text: "```json\n" + `{"name": "Workload check", "instructions": "Check every workload.",
				"when": {"cron": "` + cron + `"}, "tools": [{"source": "k8s", "action": "workload_status", "reason": "x"}]}` + "\n```"}
		}
	}
	a.model.replies = []func(llm.Turn) *llm.Reply{asText("0 8 * * *"), asText("0 9 * * *")}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Check the workloads every day at 09:00"})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.model.turns) != 2 || len(a.model.turns[1].Results) != 0 || !strings.Contains(a.model.turns[1].Text, "09:00") {
		t.Fatalf("a proposal written as text is read without a nudge, and its problems go back as text: %+v", a.model.turns)
	}
	if d.Trigger.Cron != "0 9 * * *" || len(d.Dropped) != 0 {
		t.Fatalf("and the fixed draft comes back clean: %+v", d)
	}
}

func TestDraftRepairKeepsTheBestDraftWhenTheModelStops(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = []func(llm.Turn) *llm.Reply{
		draftProposal("0 8 * * *"),
		func(llm.Turn) *llm.Reply {
			return &llm.Reply{Text: "I think the draft is fine.", Stop: llm.StopEnd}
		},
	}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Check the workloads every day at 09:00"})
	if err != nil || len(a.model.turns) != 2 || d.Trigger.Cron != "0 8 * * *" || len(d.Dropped) != 1 {
		t.Fatalf("a repair answered in prose keeps the first draft, with its note: %+v %v", d, err)
	}
}

func TestDraftDoesNotAskTheModelToFixWhatOnlyThePersonCan(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = []func(llm.Turn) *llm.Reply{draftProposal("0 9 * * *")}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Check the workloads every day at 09:00 and send the result to Discord"})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.model.turns) != 1 || len(d.Dropped) != 1 || !strings.Contains(d.Dropped[0], "Discord") {
		t.Fatalf("Discord is not connected here: a note on the first pass, not a repair: %d calls, %q", len(a.model.turns), d.Dropped)
	}
}

func TestDraftRepairUsesTheSaveCheck(t *testing.T) {
	a := newActionHarness(t)
	del := map[string]any{"source": servedSource, "action": "delete_deployment", "reason": "to delete it",
		"approvers": []map[string]any{{"type": "user", "name": "alice"}, {"type": "user", "name": "bob"}}}
	named := map[string]any{"source": servedSource, "action": "delete_deployment", "reason": "to delete it",
		"approvers": []map[string]any{{"type": "user", "name": "bob"}, {"type": "user", "name": "carol"}}}
	a.model.replies = []func(llm.Turn) *llm.Reply{draftProposal("0 9 * * *", del), draftProposal("0 9 * * *", named)}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Every day at 09:00, delete the deployments that are stuck"})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.model.turns) != 2 || !strings.Contains(a.model.turns[1].Results[0].Content, "does not save") {
		t.Fatalf("alice cannot approve her own delete, which only the save check knows: %+v", a.model.turns)
	}
	if len(d.Dropped) != 0 || len(d.Writes) != 1 || len(d.Writes[0].Binding.Approvers) != 2 {
		t.Fatalf("the repaired draft names two others: %+v", d)
	}
	in := Input{Name: d.Name, Prompt: d.Prompt, Trigger: d.Trigger, DraftID: d.ID}
	for _, x := range append(d.Reads, d.Writes...) {
		in.Actions = append(in.Actions, x.Binding)
	}
	if _, err := a.svc.Create(t.Context(), a.alice, in); err != nil {
		t.Fatalf("and it saves: %v", err)
	}
}

// --- the repair loop with the stand-in model ---

func withFakeDrafts(a *actionHarness) *Service {
	svc := NewService(a.svc.cfg, Deps{
		DB: a.svc.store.db, Models: &fakeModels{model: NewFakeDraftModel(), contextTokens: 200000}, Queries: a.queries, Catalog: a.catalog, Access: a.access,
		ServiceAccounts: a.robots, Actions: a.actions, Triggers: a.hub, Secrets: fakeBox{},
	})
	svc.now = func() time.Time { return a.clock }
	a.svc = svc
	return svc
}

func TestFakeDraftModelIsRepaired(t *testing.T) {
	a := newActionHarness(t)
	svc := withFakeDrafts(a)
	d, err := svc.Draft(t.Context(), a.alice, DraftInput{Description: "Check the workloads every day at 09:00"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Trigger.Cron != "0 9 * * *" || len(d.Dropped) != 0 {
		t.Fatalf("the stand-in proposes 08:00, is told, and comes back with 09:00: %+v %q", d.Trigger, d.Dropped)
	}
	if logged := lastDraftLog(t, a); logged["repairs"] != float64(1) {
		t.Errorf("in one round: %v", logged)
	}

	d, err = svc.Draft(t.Context(), a.alice, DraftInput{Description: "Check the workloads every day at 09:00 and restart any that crash loop"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Trigger.Cron != "0 9 * * *" || len(d.Dropped) != 1 || !strings.Contains(d.Dropped[0], "restart") {
		t.Fatalf("the stand-in never binds a restart, so that is left as a note: %+v %q", d.Trigger, d.Dropped)
	}
	if logged := lastDraftLog(t, a); logged["repairs"] != float64(maxDraftRepairs) {
		t.Errorf("after %d rounds: %v", maxDraftRepairs, logged)
	}
}
