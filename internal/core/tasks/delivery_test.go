package tasks

import (
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// postSpec is a chat plugin's report: bounded, undone by deleting it, and posted to a channel by name.
func postSpec() pluginsdk.ToolSpec {
	return pluginsdk.ToolSpec{Name: "post_report", Version: 1, Title: "Post a report", Description: "Posts a report",
		Targets: []pluginsdk.TargetKind{"discord/message"},
		Params: []pluginsdk.ToolParam{
			{Name: "channel", Description: "Channel", Type: pluginsdk.ParamString, Required: true, MaxLength: 101, Pattern: `#[a-z-]{1,100}`},
			{Name: "title", Description: "Title", Type: pluginsdk.ParamString, Required: true, MaxLength: 200},
		},
		Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: "post_report"}
}

// servePost adds post_report to the runner's manifest, with approvals as the runner's policy asks for it, and lets an execute carry no approval where that is 0.
func (a *actionHarness) servePost(approvals int) {
	a.hub.mu.Lock()
	defer a.hub.mu.Unlock()
	served := *a.hub.served
	served.Manifest = append(slices.Clone(served.Manifest), postSpec())
	served.ManifestDigest = pluginsdk.ManifestDigest(served.Manifest)
	served.Policy.Tools = append(slices.Clone(served.Policy.Tools), pluginserve.ToolSummary{Name: "post_report", Approvals: approvals})
	a.hub.served = &served
	a.hub.unapproved = approvals == 0
}

func postBinding(channels ...string) ActionBinding {
	return ActionBinding{Source: servedSource, Action: "post_report", Params: map[string]ParamNarrowing{"channel": {Values: channels}}}
}

func postCall(channel string) agent.ProposeCall {
	return agent.ProposeCall{Source: servedSource, Action: "post_report", Reason: "to tell the team",
		Params: map[string]any{"channel": channel, "title": "High error rate on checkout"}}
}

// readStatus makes the run read a workload's status through a bound read.
func readStatus(t *testing.T, g *governed) {
	t.Helper()
	if _, err := g.Observe(t.Context(), agent.ObserveCall{Source: servedSource, Action: "workload_status",
		Params: map[string]any{"namespace": "payments", "name": "api"}}); err != nil {
		t.Fatal(err)
	}
}

func TestIsDelivery(t *testing.T) {
	post := postSpec()
	irreversible := postSpec()
	irreversible.Reversibility = pluginsdk.ReversibilityIrreversible
	costly := postSpec()
	costly.Risk = pluginsdk.RiskCostly
	for name, tc := range map[string]struct {
		spec pluginsdk.ToolSpec
		b    ActionBinding
		want bool
	}{
		"a post to one pinned channel":      {post, postBinding("#ops"), true},
		"a post the model may aim anywhere": {post, ActionBinding{}, false},
		"a post to a choice of channels":    {post, postBinding("#ops", "#alerts"), false},
		"a post that cannot be undone":      {irreversible, postBinding("#ops"), false},
		"a costly post":                     {costly, postBinding("#ops"), false},
		"a write with no channel":           {testManifest()[0], ActionBinding{Params: map[string]ParamNarrowing{"channel": {Values: []string{"#ops"}}}}, false},
	} {
		if got := isDelivery(tc.spec, tc.b); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestADeliveryPostsWithoutAskingAfterReadingMetricsAndLogs(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.servePost(0)
	b := postBinding("#ops")
	b.Approvals, b.Approvers = 0, only(a.bob.ID)
	task, err := a.svc.Create(ctx, a.alice, writeTask(b, ActionBinding{Source: servedSource, Action: "workload_status"}))
	if err != nil {
		t.Fatal(err)
	}
	g := a.gov(t, task, nil)
	readStatus(t, g)
	ack, err := g.ProposeAction(ctx, postCall("#ops"))
	if err != nil {
		t.Fatal(err)
	}
	if ack.State != agent.ChangeSucceeded || ack.Approvals != 0 {
		t.Fatalf("what a bound read returned does not hold a delivery back: %+v", ack)
	}
	if len(a.told.waiting) != 0 {
		t.Errorf("nobody is asked: %+v", a.told.waiting)
	}
}

func TestADeliveryWaitsWhenTheRunReadSensitiveCatalogueData(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.servePost(0)
	b := postBinding("#ops")
	b.Approvals, b.Approvers = 0, only(a.bob.ID)
	task, err := a.svc.Create(ctx, a.alice, writeTask(b))
	if err != nil {
		t.Fatal(err)
	}
	a.catalog.assets = map[string]*asset.Asset{"mrn://table/postgresql/customers": {Name: ptr("customers"),
		Schema: map[string]string{"columns": `[{"column_name":"id","data_type":"int"},{"column_name":"email","data_type":"text"}]`}}}
	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "email"}}, Rows: [][]any{{"x@example.com"}},
		ReferencedMRNs: []string{"mrn://table/postgresql/customers"}}
	g := a.gov(t, task, nil)
	if _, err := g.Query(ctx, "warehouse", "SELECT email FROM customers", 10); err != nil {
		t.Fatal(err)
	}
	ack, err := g.ProposeAction(ctx, postCall("#ops"))
	if err != nil {
		t.Fatal(err)
	}
	if ack.State != agent.ChangeWaiting || ack.Approvals != 1 {
		t.Fatalf("it waits for one approval: %+v", ack)
	}
	p := a.change(t, ack.ID)
	if p.ApprovalReason != "Read customers.email" || len(p.Approvers) != 1 || p.Approvers[0].Name != "bob" {
		t.Errorf("it waits on bob, saying why: %q %+v", p.ApprovalReason, p.Approvers)
	}
}

func TestOtherWritesStillWaitAfterReadingToolOutput(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.servePost(0)
	// A post the model may aim at either channel is not a delivery.
	b := postBinding("#ops", "#alerts")
	b.Approvals, b.Approvers = 0, only(a.bob.ID)
	task, err := a.svc.Create(ctx, a.alice, writeTask(b, ActionBinding{Source: servedSource, Action: "workload_status"}))
	if err != nil {
		t.Fatal(err)
	}
	g := a.gov(t, task, nil)
	readStatus(t, g)
	ack, err := g.ProposeAction(ctx, postCall("#ops"))
	if err != nil {
		t.Fatal(err)
	}
	if ack.State != agent.ChangeWaiting || ack.Approvals != 1 {
		t.Fatalf("an unpinned post waits as before: %+v", ack)
	}
	p := a.change(t, ack.ID)
	if p.ApprovalReason != "Used what Status on k8s returned" {
		t.Errorf("with the same reason as before: %q", p.ApprovalReason)
	}
}

func TestAPolicyThatRequiresApprovalWinsOverADelivery(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.servePost(1)
	b := postBinding("#ops")
	b.Approvals, b.Approvers = 0, only(a.bob.ID)
	task, err := a.svc.Create(ctx, a.alice, writeTask(b))
	if err != nil {
		t.Fatal(err)
	}
	if task.Actions[0].Approvals != 1 {
		t.Fatalf("the policy's one approval stands: %+v", task.Actions[0])
	}
	ack, err := a.gov(t, task, nil).ProposeAction(ctx, postCall("#ops"))
	if err != nil {
		t.Fatal(err)
	}
	if ack.State != agent.ChangeWaiting || ack.Approvals != 1 {
		t.Errorf("it waits for approval: %+v", ack)
	}
}

func TestDraftLetsADeliveryPostWithoutAskingWhereThePolicyAllows(t *testing.T) {
	cat := testCatalogue(t)
	spec := postSpec()
	cat.tools[toolKey("chat", "post_report")] = draftTool{spec: spec, digest: "sha256:chat", least: 0,
		allowed: map[string][]string{"channel": {"#homelab", "#alerts"}}}
	approvals := func(limit []string, asked int) int {
		d := cat.check(proposedTask{Instructions: "x", Tools: []proposedTool{{
			Source: "chat", Action: "post_report", Approvals: asked, Limit: map[string][]string{"channel": limit},
		}}}, "x")
		if len(d.Writes) != 1 {
			t.Fatalf("one write: %+v", d)
		}
		return d.Writes[0].Binding.Approvals
	}
	if got := approvals([]string{"#homelab"}, 0); got != 0 {
		t.Errorf("a post to one channel needs no approval: %d", got)
	}
	if got := approvals([]string{"#homelab"}, 1); got != 1 {
		t.Errorf("unless approval was asked for: %d", got)
	}
	if got := approvals([]string{"#homelab", "#alerts"}, 0); got != 1 {
		t.Errorf("a post to a choice of channels keeps one approval: %d", got)
	}
	cat.tools[toolKey("chat", "post_report")] = draftTool{spec: spec, digest: "sha256:chat", least: 1,
		allowed: map[string][]string{"channel": {"#homelab"}}}
	if got := approvals([]string{"#homelab"}, 0); got != 1 {
		t.Errorf("a policy that requires approval wins: %d", got)
	}
}
