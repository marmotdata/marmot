package tasks

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/plugin"
)

// keptBack reports whether anything keeps a run's result out of its channel.
func keptBack(ctx context.Context, s *Service, runID string) (bool, error) {
	why, err := s.KeptBack(ctx, runID)
	return why != "", err
}

// posting is an instance with two channels and a webhook, and a model that may have everything.
type posting struct {
	*actionHarness
	m        tTwo
	ops, all string
	send     func(t *testing.T, text string)
}

func newPosting(t *testing.T) *posting {
	t.Helper()
	a := newActionHarness(t)
	p := &posting{actionHarness: a, m: a.outsideDefault()}
	var team string
	team, p.ops = a.addChannel(t, "ops")
	a.join(t, team, a.alice.Principal.ID())
	team, p.all = a.addChannel(t, "all")
	a.join(t, team, a.alice.Principal.ID())
	src, ep := a.webhook(t, "deploys")
	p.send = func(t *testing.T, text string) {
		t.Helper()
		body := []byte(text)
		if n, err := a.svc.HandleWebhook(t.Context(), ep, signWebhook(src.Secret, a.clock, body), body); err != nil || n != 1 {
			t.Fatalf("the webhook started %d: %v", n, err)
		}
	}
	return p
}

func (p *posting) task(said *bool, channel string) Input {
	in := webhookTask("on deploys", "deploys")
	in.ModelConnectionID, in.ReportsTo, in.PostsReceived = tInsideID, &ReportsTo{Type: ReportsToChannel, ID: channel}, said
	return in
}

// run sends text to the webhook and returns what keeps the result of the run it starts.
func (p *posting) run(t *testing.T, text string, replies ...*llm.Reply) (*Run, Kept) {
	t.Helper()
	script := make([]any, 0, len(replies)+1)
	for _, r := range replies {
		script = append(script, r)
	}
	p.m.inside.Answer = llmtest.Script(append(script, tHands("The deploy says so."))...)
	p.send(t, text)
	return p.kept(t, p.runOne(t))
}

func (p *posting) kept(t *testing.T, r *Run) (*Run, Kept) {
	t.Helper()
	if r.Status != StatusSucceeded {
		t.Fatalf("the run: %s %s %s", r.Status, r.ErrorCode, r.Error)
	}
	why, err := p.svc.KeptBack(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r, why
}

func TestWhatAWebhookSaidIsPostedOnlyWhenThePersonChoseIt(t *testing.T) {
	for name, tc := range map[string]struct {
		said *bool
		want Kept
	}{"nothing said": {nil, KeptReceived}, "said no": {new(false), KeptReceived}, "chosen": {new(true), ""}} {
		t.Run(name, func(t *testing.T) {
			p := newPosting(t)
			task := p.mustCreate(t, p.task(tc.said, p.ops))
			if task.PostsReceived != (tc.want == "") {
				t.Errorf("saved as %v", task.PostsReceived)
			}
			if _, got := p.run(t, "the deploy of api failed"); got != tc.want {
				t.Errorf("kept %q, want %q", got, tc.want)
			}
			told := 0
			for _, title := range p.report.titles {
				if strings.Contains(title, "was not posted") {
					told++
				}
			}
			if told != map[bool]int{true: 1}[tc.want != ""] {
				t.Errorf("the owner was told %d times: %q", told, p.report.titles)
			}
			if said := strings.Contains(strings.Join(p.report.messages, "|"), "save it again"); said != (tc.want != "") {
				t.Errorf("how to have it posted is said: %v, in %q", said, p.report.messages)
			}
		})
	}
}

func TestTheChoiceToPostHoldsForWhatItWasMadeFor(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(p *posting, in *Input)
		by     func(p *posting) Actor
		want   bool
	}{
		"nothing of it changed": {func(_ *posting, in *Input) { in.Description = "Another" }, nil, true},
		"another channel":       {func(p *posting, in *Input) { in.ReportsTo.ID = p.all }, nil, false},
		"another webhook":       {func(_ *posting, in *Input) { in.Trigger.On.Sources = nil }, nil, false},
		"a person instead":      {func(_ *posting, in *Input) { in.ReportsTo = nil }, nil, false},
		"another owner":         {func(*posting, *Input) {}, func(p *posting) Actor { p.addUser(t, p.adminU); return p.admin }, false},
		"said no":               {func(_ *posting, in *Input) { in.PostsReceived = new(false) }, nil, false},
		"chosen again":          {func(p *posting, in *Input) { in.ReportsTo.ID, in.PostsReceived = p.all, new(true) }, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPosting(t)
			task := p.mustCreate(t, p.task(new(true), p.ops))
			in, by := p.task(nil, p.ops), p.alice
			tc.change(p, &in)
			if tc.by != nil {
				by = tc.by(p)
			}
			got, err := p.svc.Update(t.Context(), by, task.ID, in)
			if err != nil || got.PostsReceived != tc.want {
				t.Fatalf("%+v %v", got, err)
			}
			if read, err := p.svc.store.getTask(t.Context(), task.ID); err != nil || read.PostsReceived != tc.want {
				t.Errorf("stored as %+v %v", read, err)
			}
		})
	}
}

func TestAChoiceToPostNeverCoversSensitiveData(t *testing.T) {
	p := newPosting(t)
	p.mustCreate(t, p.task(new(true), p.ops))
	p.queries.result = tRows([]string{tPII}, "region")
	if _, got := p.run(t, "hello", tAsks("SELECT region FROM customers")); got != KeptSensitive {
		t.Errorf("kept %q", got)
	}
}

// A request that came in before the agent was changed is not what the person was told of, and neither is a result from then.
func TestAChoiceToPostDoesNotReachBack(t *testing.T) {
	p := newPosting(t)
	task := p.mustCreate(t, p.task(nil, p.ops))
	p.send(t, "from before")
	other, ep := p.webhook(t, "other")
	in := p.task(new(true), p.ops)
	in.Trigger.On.Sources = []string{"other"}
	if _, err := p.svc.Update(t.Context(), p.alice, task.ID, in); err != nil {
		t.Fatal(err)
	}
	p.m.inside.Answer = llmtest.Script(tHands("It says BLUE."), tHands("It says GREEN."))
	if _, got := p.kept(t, p.runOne(t)); got != KeptReceived {
		t.Errorf("a request from before: kept %q", got)
	}
	body := []byte("now")
	if n, err := p.svc.HandleWebhook(t.Context(), ep, signWebhook(other.Secret, p.clock, body), body); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, got := p.kept(t, p.runOne(t)); got != "" {
		t.Errorf("a request from after: kept %q", got)
	}
	if at := p.m.inside.Find("BLUE"); len(at) > 0 {
		t.Errorf("the result kept from the channel was shown to a run that posts there: %v", at)
	}
}

// What was posted to one channel does not reach another through the next run.
func TestALastResultFollowsTheChannelItMayGoTo(t *testing.T) {
	p := newPosting(t)
	task := p.mustCreate(t, p.task(new(true), p.ops))
	if r, got := p.run(t, "one"); got != "" || r.Result == nil {
		t.Fatalf("kept %q", got)
	}
	p.m.inside.Answer = nil
	if _, got := p.run(t, "two"); got != "" {
		t.Errorf("kept %q", got)
	}
	if len(p.m.inside.Find("Your last result")) == 0 {
		t.Fatal("it was not shown its last result, so this shows nothing")
	}
	shown := len(p.m.inside.Find("Your last result"))
	if _, err := p.svc.Update(t.Context(), p.alice, task.ID, p.task(new(true), p.all)); err != nil {
		t.Fatal(err)
	}
	if _, got := p.run(t, "three"); got != "" {
		t.Errorf("kept %q", got)
	}
	if n := len(p.m.inside.Find("Your last result")); n != shown {
		t.Errorf("a result for one channel was shown to a run that posts to another: %d, then %d", shown, n)
	}
}

func TestWhyAPipelineFailedIsPostedOnlyWhenChosen(t *testing.T) {
	failed := func(pipelines ...string) Trigger {
		return Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Pipelines: pipelines, Result: ResultFailed}}}
	}
	for name, tc := range map[string]struct {
		trigger Trigger
		said    *bool
		want    Kept
	}{
		"its own pipeline, chosen":     {failed("shop"), new(true), ""},
		"any pipeline, chosen":         {failed(), new(true), ""},
		"its own pipeline, not chosen": {failed("shop"), nil, KeptReceived},
		"another pipeline":             {failed("stock"), new(true), KeptReceived},
		"on a schedule":                {Trigger{Type: TriggerSchedule, Cron: "0 6 * * *"}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			h.access.perms = append(h.access.perms, "ingestion:view", "ingestion:manage")
			h.svc.runs = &fakeRuns{runs: []*plugin.Run{{PipelineName: "shop", Status: plugin.StatusFailed, StartedAt: time.Now().Add(-time.Minute), ErrorMessage: "bad row"}, {PipelineName: "stock", Status: plugin.StatusFailed, StartedAt: time.Now().Add(-2 * time.Minute)}}}
			team, channel := h.addChannel(t, "ops")
			h.join(t, team, h.alice.Principal.ID())
			in := ordersTask()
			in.Trigger, in.PostsReceived = tc.trigger, tc.said
			in.ModelConnectionID, in.ReportsTo = tInsideID, &ReportsTo{Type: ReportsToChannel, ID: channel}
			m.inside.Answer = llmtest.Script(tCalls(toolCall("c1", "recent_pipeline_runs", map[string]any{})), tHands("It failed."))
			r := h.tRun(t, in)
			if got, err := h.svc.KeptBack(t.Context(), r.ID); err != nil || got != tc.want || r.Status != StatusSucceeded {
				t.Errorf("%s, kept %q %v, want %q", r.Status, got, err, tc.want)
			}
		})
	}
}

// byHand runs an agent on d, as an event recorded before a change would.
func (h *harness) byHand(t *testing.T, task string, d triggerDetail) *Run {
	t.Helper()
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insertManualRun(t.Context(), h.svc.store.db, task, "alice", raw); err != nil {
		t.Fatal(err)
	}
	return h.runOne(t)
}

// An event that waited while the agent was changed is posted only when the agent as it is now would take it.
func TestAChoiceToPostCoversOnlyTheEventsItWasMadeFor(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(in *Input)
		want Kept
	}{
		"nothing else changed": {func(*Input) {}, ""},
		"another namespace":    {func(in *Input) { in.Trigger.On.Filter.Namespaces = []string{"web"} }, KeptReceived},
		"another condition":    {func(in *Input) { in.Trigger.On.Events = []string{"workload_unhealthy/image_pull"} }, KeptReceived},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPosting(t)
			in := func(said bool) Input {
				in := alertTask("x")
				in.Actions, in.ModelConnectionID, in.ReportsTo, in.PostsReceived = nil, tInsideID, &ReportsTo{Type: ReportsToChannel, ID: p.ops}, &said
				return in
			}
			task := p.mustCreate(t, in(false))
			if err := p.svc.HandleTriggerEvent(t.Context(), runnerEvent("api", "crash_looping", p.clock)); err != nil {
				t.Fatal(err)
			}
			if p.eventRuns(t, task.ID, StatusPending) != 1 {
				t.Fatal("nothing waits")
			}
			changed := in(true)
			tc.edit(&changed)
			if _, err := p.svc.Update(t.Context(), p.alice, task.ID, changed); err != nil {
				t.Fatal(err)
			}
			p.m.inside.Answer = llmtest.Script(tHands("It keeps crashing."))
			p.clock = p.clock.Add(time.Hour)
			if _, got := p.kept(t, p.runOne(t)); got != tc.want {
				t.Errorf("kept %q, want %q", got, tc.want)
			}
			said := strings.Join(p.report.messages, "|")
			if strings.Contains(said, "came from outside Marmot") != (tc.want != "") || strings.Contains(said, "save it again") {
				t.Errorf("the owner, who chose it already, is told %q", said)
			}
		})
	}
}

// One request the choice was not made for keeps the result of the whole run.
func TestAChoiceToPostCoversEveryRequestOfARun(t *testing.T) {
	p := newPosting(t)
	task := p.mustCreate(t, p.task(new(true), p.ops))
	from := func(source string) *AlertEvent {
		return &AlertEvent{Origin: AlertOriginWebhook, Plugin: ProviderGeneric, Source: source, Event: EventWebhookReceived, Payload: "text"}
	}
	for want, second := range map[Kept]string{"": "deploys", KeptReceived: "other"} {
		p.m.inside.Answer = llmtest.Script(tHands("It says so."))
		if _, got := p.kept(t, p.byHand(t, task.ID, triggerDetail{Alerts: []*AlertEvent{from("deploys"), from(second)}})); got != want {
			t.Errorf("with %s: kept %q, want %q", second, got, want)
		}
	}
}

// The owner hears once that results are not posted, and once more when it still is so after they saved the agent.
func TestTheOwnerIsToldOnceThatResultsAreNotPosted(t *testing.T) {
	p := newPosting(t)
	task := p.mustCreate(t, p.task(nil, p.ops))
	// Each request is an hour later, past what is taken for a repeat, and its run is due at once all the same
	send := p.send
	p.send = func(t *testing.T, text string) {
		t.Helper()
		p.clock = p.clock.Add(time.Hour)
		send(t, text)
		p.exec(t, `UPDATE task_runs SET scheduled_for = NOW() WHERE status = 'pending'`)
	}
	run := func() Kept {
		t.Helper()
		_, why := p.run(t, "the deploy of api failed")
		return why
	}
	told := func() int {
		n := 0
		for _, title := range p.report.titles {
			if strings.Contains(title, "was not posted") {
				n++
			}
		}
		return n
	}
	for i := range 3 {
		if why := run(); why != KeptReceived || told() != 1 {
			t.Fatalf("run %d: kept %q, told %d times", i+1, why, told())
		}
	}
	// Saved without the choice, the next one says so again
	if _, err := p.svc.Update(t.Context(), p.alice, task.ID, p.task(new(false), p.all)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if why := run(); why != KeptReceived || told() != 2 {
			t.Fatalf("after saving: kept %q, told %d times", why, told())
		}
	}
	// Posted for a while in between, by the choice, tells nobody
	if _, err := p.svc.Update(t.Context(), p.alice, task.ID, p.task(new(true), p.all)); err != nil {
		t.Fatal(err)
	}
	if why := run(); why != "" || told() != 2 {
		t.Fatalf("chosen: kept %q, told %d times", why, told())
	}
}
