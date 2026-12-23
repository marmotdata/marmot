package tasks

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// The drafter once said that nothing here could count orders, of a database every agent of that person could query.
func TestADraftKnowsWhatItsAgentCanQuery(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", draftToolName, map[string]any{
		"name": "Count orders", "instructions": "Count the orders.", "when": map[string]any{"type": "manual"}, "tools": []any{},
	}))}
	if _, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Count the orders"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := between(a.model.turns[0].Text, "<catalogue>\n", "\n</catalogue>")
	var cat draftCatalogue
	if err := json.Unmarshal([]byte(raw), &cat); err != nil || len(cat.CanQuery) == 0 {
		t.Fatalf("no source to query in the catalogue: %v %s", err, raw)
	}
}

func TestAProposalIsReadHoweverItsTriggerIsWritten(t *testing.T) {
	cat := testCatalogue(t)
	cat.Events = append(cat.Events, draftEventSource{Kind: SourceAlert, Plugin: "generic", Sources: []string{"loader"}, Events: []draftEventInfo{{Name: "webhook.received"}}})
	for name, when := range map[string]string{
		"events as objects":           `{"type":"event","event":{"source_kind":"alert","plugin":"generic","events":[{"name":"webhook.received"}],"sources":[{"name":"loader"}]}}`,
		"as the catalogue lists them": `{"event":{"kind":"alert","plugin":"generic","sources":["loader"],"events":[{"name":"webhook.received","title":"Webhook received"}]}}`,
		"the wrong kind":              `{"event":{"kind":"plugin","plugin":"generic","sources":["loader"],"events":["webhook.received"]}}`,
		"flat":                        `{"plugin":"generic","source_kind":"plugin","source_name":"loader","event_name":"webhook.received"}`,
		"the event's name alone":      `{"type":"event","event":"webhook.received"}`,
		"with its plugin in front":    `{"type":"webhook","event":"generic/webhook.received"}`,
	} {
		var p proposedTask
		if err := json.Unmarshal([]byte(`{"name":"x","instructions":"y","when":`+when+`}`), &p); err != nil {
			t.Fatal(err)
		}
		d := cat.check(p, "y")
		if on := d.Trigger.On; d.Trigger.Type != TriggerEvent || on.SourceKind != SourceAlert || on.Plugin != "generic" || !slices.Equal(on.Events, []string{"webhook.received"}) {
			t.Errorf("%s: %+v %v", name, d.Trigger, d.Dropped)
		}
	}
	for name, when := range map[string]string{
		"a schedule in an object": `{"schedule":{"cron":"*/5 * * * *"}}`,
		"a made-up type":          `{"type":"interval","cron":"*/5 * * * *"}`,
		"a cron alone":            `"*/5 * * * *"`,
	} {
		var p proposedTask
		if err := json.Unmarshal([]byte(`{"name":"x","instructions":"y","when":`+when+`}`), &p); err != nil {
			t.Fatal(err)
		}
		if d := cat.check(p, "y"); d.Trigger.Cron != "*/5 * * * *" {
			t.Errorf("%s: %+v %v", name, d.Trigger, d.Dropped)
		}
	}
}

func TestWordsThatSayWhen(t *testing.T) {
	for _, s := range []string{"every 5 minutes, count", "every two hours", "once an hour", "on the first of every month", "twice a day", "on mondays", "each night", "every quarter"} {
		if !scheduleWords.MatchString(s) {
			t.Errorf("%q says when", s)
		}
	}
	for _, s := range []string{"when our loader calls the webhook with a table", "when a new table turns up in the catalog", "if a column changes in a table"} {
		if !eventWords.MatchString(s) {
			t.Errorf("%q says what starts it", s)
		}
	}
	for _, s := range []string{"when i run it, pause the dag", "count the orders of the last 5 days", "list each order", "say so if a count changes nothing"} {
		if scheduleWords.MatchString(s) || eventWords.MatchString(s) {
			t.Errorf("%q does not say when", s)
		}
	}
}

func TestADraftIsSentBackForWhatItsAgentCanDoWithout(t *testing.T) {
	const said = "Count the orders in the payments-db and tell me."
	cat := reviewCatalogue(t, said)
	cat.CanQuery = []string{"payments-db", servedSource}
	key := toolKey(servedSource, "workload_status")
	off := cat.tools[key]
	off.off = true
	cat.tools[key] = off
	post := proposedTool{Source: "chat", Action: "post_report", DeliversResults: true, Limit: map[string][]string{"channel": {"homelab"}}}
	for _, c := range []struct {
		name string
		p    proposedTask
		want []string
	}{
		{"nothing but its own abilities", proposedTask{Instructions: "Query payments-db for the number of orders."}, []string{}},
		{"a read that is off", proposedTask{Instructions: "Count.", Tools: []proposedTool{{Source: servedSource, Action: "workload_status"}}}, []string{"read_switched_off"}},
		{"a post nobody asked for", proposedTask{Instructions: "Count.", Tools: []proposedTool{post}}, []string{"delivery_unasked"}},
		{"giving up", proposedTask{Instructions: "Say clearly that the number of orders cannot be determined."}, []string{"settles"}},
		{"what to do if it turns out so", proposedTask{Instructions: "Count the orders. If the table cannot be read, say so."}, []string{}},
	} {
		d := cat.check(c.p, said)
		fix, notes := issueCodes(append(slices.Clone(d.issues), cat.consistency(c.p, d, d.issues)...))
		if !slices.Equal(fix, c.want) || len(notes) > 0 {
			t.Errorf("%s: fix %v notes %v, want %v", c.name, fix, notes, c.want)
		}
	}
}

// Changing one word of an agent's instructions once took its schedule away and gave it a tool that was switched off.
func TestChangingInstructionsKeepsTheRest(t *testing.T) {
	a := newActionHarness(t)
	const was = "Look at the api every morning and scale it when it is slow."
	most := int64(5)
	current := &DraftCurrent{Name: "Watch the api", Prompt: was, Trigger: Trigger{Type: TriggerSchedule, Cron: "0 8 * * *"}, Actions: []ActionBinding{
		{Source: servedSource, Action: "scale", Approvals: 2, AnyTarget: true, Params: map[string]ParamNarrowing{"namespace": {Values: []string{"payments"}}, "replicas": {Max: &most}}},
	}}
	model := map[string]any{
		"name": "Something else", "instructions": "Rewritten by the model.", "when": map[string]any{"type": "manual"},
		"tools": []map[string]any{{"source": servedSource, "action": "workload_status", "reason": "to look"}, {"source": servedSource, "action": "scale", "limit": map[string]any{"namespace": []string{"kube-system"}}}},
	}
	draft := func(now string) *Draft {
		t.Helper()
		a.clock = a.clock.Add(time.Hour)
		a.model.turns = nil
		a.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", draftToolName, model)), reply(toolCall("c2", draftToolName, model)), reply(toolCall("c3", draftToolName, model))}
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: now, Current: current})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	now := was + " Name the busiest hour."
	d := draft(now)
	if d.Name != "Watch the api" || d.Prompt != now || d.Trigger.Cron != "0 8 * * *" || len(d.Reads) != 0 || len(d.Writes) != 1 {
		t.Fatalf("more changed than the words: %+v", d)
	}
	if b := d.Writes[0].Binding; b.Approvals != 2 || !b.AnyTarget || !slices.Equal(b.Params["namespace"].Values, []string{"payments"}) || b.Params["replicas"].Max == nil {
		t.Errorf("the limits changed: %+v", b)
	}

	if d = draft("Look at the api when I run it and scale it when it is slow."); d.Trigger.Type != TriggerManual {
		t.Errorf("the words about when changed, and the trigger did not: %+v", d.Trigger)
	}
	if d = draft(was + " Read the workload's status first."); len(d.Reads) != 1 {
		t.Errorf("a tool the new words are about is left out: %+v", d)
	}
	model["tools"] = []map[string]any{}
	if d = draft("Look at the api every morning."); len(d.Writes) != 0 {
		t.Errorf("scaling was taken out of the words and stays: %+v", d.Writes)
	}
}

func TestADraftSaysWhyTheModelDidNotAnswer(t *testing.T) {
	a := newActionHarness(t)
	a.addUser(t, a.adminU)
	a.model.err = errors.New("dial tcp 10.0.0.7:11434: connect: connection refused")
	for _, c := range []struct {
		actor   Actor
		manages bool
	}{{a.alice, false}, {a.admin, true}} {
		_, err := a.svc.Draft(t.Context(), c.actor, DraftInput{Description: "Count orders"})
		if !errors.Is(err, ErrDraftModel) {
			t.Fatalf("err = %v", err)
		}
		if want := modelconn.Explain(modelconn.Connection{}, a.model.err, c.manages); err.Error() != want {
			t.Errorf("manages %v: %q, want %q", c.manages, err, want)
		}
	}
}

func TestToolsAreFoundHoweverTheyAreNamed(t *testing.T) {
	cat := testCatalogue(t)
	for name, tools := range map[string]string{
		"with a dot":          `[{"name":"` + servedSource + `.workload_status"}]`,
		"with a slash":        `[{"tool":"` + servedSource + `/workload_status"}]`,
		"as text":             `["` + servedSource + `/workload_status"]`,
		"without its source":  `[{"action":"workload_status"}]`,
		"in the instructions": `[]`,
	} {
		p := proposedTask{}
		if err := json.Unmarshal([]byte(`{"instructions":"Use workload_status on the api.","tools":`+tools+`}`), &p); err != nil {
			t.Fatal(err)
		}
		if d := cat.check(p, "x"); len(d.Reads) != 1 || d.Reads[0].Binding.Source != servedSource || len(d.Dropped) > 0 {
			t.Errorf("%s: %+v", name, d)
		}
	}
	// Instructions never bind a change
	if d := cat.check(proposedTask{Instructions: "Use rollout_restart."}, "x"); len(d.Writes) != 0 {
		t.Errorf("bound by the instructions alone: %+v", d.Writes)
	}
}

func TestAScheduleMayNameItsDays(t *testing.T) {
	got, err := cronToUTC("0 1 * * mon-fri", time.FixedZone("x", 2*3600), time.Now())
	if err != nil || got != "0 23 * * 0,1,2,3,4" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestARunThatAPersonAsksForWaitsForNoEvent(t *testing.T) {
	for said, missing := range map[string]bool{
		"Restart the api whenever I ask for it":                                 false,
		"Restart the api each time someone says so":                             false,
		"Restart the api whenever I ask, and whenever a pipeline fails as well": true,
		"Restart the api whenever a pipeline fails":                             true,
	} {
		cat := testCatalogue(t)
		cat.said = strings.ToLower(said)
		p := proposedTask{Name: "Restart", Instructions: "Restart the api."}
		d := cat.check(p, "x")
		issues := cat.consistency(p, d, nil)
		got := slices.ContainsFunc(issues, func(i draftIssue) bool { return strings.HasPrefix(i.Code, "event_") })
		if got != missing {
			t.Errorf("%q: %+v", said, issues)
		}
	}
}

func TestADraftCountsUnlessAnEstimateIsAskedFor(t *testing.T) {
	for _, c := range []struct {
		said, prompt string
		back         bool
	}{
		{"Count the rows of each table", "Get the estimated number of rows of each table.", true},
		{"Count the rows of each table", "Count the rows of each table with a query.", false},
		{"Estimate the rows of each table", "Get the estimated number of rows of each table.", false},
	} {
		cat := testCatalogue(t)
		cat.said, cat.CanQuery = strings.ToLower(c.said), []string{"warehouse"}
		p := proposedTask{Name: "Rows", Instructions: c.prompt}
		fix, _ := issueCodes(cat.consistency(p, cat.check(p, "x"), nil))
		if slices.Contains(fix, "estimates") != c.back {
			t.Errorf("%q for %q: %v", c.prompt, c.said, fix)
		}
	}
}

func TestWhatStartsATaskIsNoRequestToDoIt(t *testing.T) {
	for said, back := range map[string]bool{
		"As soon as a deployment is deleted, tell me who owns it": false,
		"When someone deletes a deployment, say who owns it":       false,
		"List the deployments that were deleted today":            false,
		"When a deployment is unhealthy, delete it":                true,
		"Delete the api when it crashes":                           true,
	} {
		cat := testCatalogue(t)
		cat.said = strings.ToLower(said)
		p := proposedTask{Name: "Deployments", Instructions: "Look at the deployments."}
		fix, _ := issueCodes(cat.consistency(p, cat.check(p, "x"), nil))
		if slices.Contains(fix, "write_unbound") != back {
			t.Errorf("%q: %v", said, fix)
		}
	}
}
