package tasks

import (
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func only(ids ...string) []ApproverRef {
	out := make([]ApproverRef, 0, len(ids))
	for _, id := range ids {
		out = append(out, ApproverRef{Type: ApproverUser, ID: id})
	}
	return out
}

// team makes a team with members, returning its id.
func (a *actionHarness) team(t *testing.T, name string, members ...string) string {
	t.Helper()
	var id string
	if err := a.svc.store.db.QueryRow(t.Context(), `INSERT INTO teams (name) VALUES ($1) RETURNING id::text`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if _, err := a.svc.store.db.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, id, m); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// letScaleRunUnapproved makes scale bounded (risk 1, reversible), the only kind that may run with no approval, and the runner's policy let it.
func (a *actionHarness) letScaleRunUnapproved() {
	a.hub.mu.Lock()
	defer a.hub.mu.Unlock()
	served := *a.hub.served
	served.Manifest = slices.Clone(served.Manifest)
	for i := range served.Manifest {
		if served.Manifest[i].Name == "scale" {
			served.Manifest[i].Risk = pluginsdk.RiskBounded
		}
	}
	served.ManifestDigest = pluginsdk.ManifestDigest(served.Manifest)
	served.Policy.Tools = slices.Clone(served.Policy.Tools)
	for i := range served.Policy.Tools {
		if served.Policy.Tools[i].Name == "scale" {
			served.Policy.Tools[i].Approvals = 0
		}
	}
	a.hub.served = &served
	a.hub.unapproved = true
}

func TestEveryWriteNamesWhoApprovesAndEnoughOfThemCan(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	nobody := scaleBinding()
	nobody.Approvers = []ApproverRef{}
	db := a.svc.store.db
	a.ownedBy(t, servedSource, nil)
	if _, err := db.Exec(ctx, `UPDATE users SET active = false WHERE username = 'admin'`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.svc.Create(ctx, a.alice, writeTask(nobody)); err == nil || !strings.Contains(err.Error(), "nobody could approve Scale") {
		t.Errorf("a write naming nobody is refused while the pipeline has no owner and there is no administrator: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE users SET active = true WHERE username = 'admin'`); err != nil {
		t.Fatal(err)
	}
	open := writeTask(nobody)
	open.Name = "whoever may"
	if _, err := a.svc.Create(ctx, a.alice, open); err != nil {
		t.Errorf("naming nobody leaves it to the pipeline's owner and the administrators: %v", err)
	}
	a.ownedBy(t, servedSource, a.aliceU)
	stranger := scaleBinding()
	stranger.Approvers = only("6f1c1c1e-0000-4000-8000-0000000000ff")
	if _, err := a.svc.Create(ctx, a.alice, writeTask(stranger)); err == nil || !strings.Contains(err.Error(), "no person here") {
		t.Errorf("a person who is not here is refused: %v", err)
	}
	two := scaleBinding()
	two.Approvals, two.Approvers = 2, only(a.bob.ID)
	if _, err := a.svc.Create(ctx, a.alice, writeTask(two)); err == nil || !strings.Contains(err.Error(), "needs 2 approvals and 1 of the people") {
		t.Errorf("two approvals from one person is refused: %v", err)
	}
	// Alice runs the task, so she cannot approve its destructive writes: alice and bob are one approver short of two.
	del := ActionBinding{Source: servedSource, Action: "delete_deployment", Approvers: only(a.aliceU.ID, a.bob.ID)}
	if _, err := a.svc.Create(ctx, a.alice, writeTask(del)); err == nil || !strings.Contains(err.Error(), "needs 2 approvals and 1 of the people") {
		t.Errorf("the person the task acts as does not count for a destructive write: %v", err)
	}
	devex := a.team(t, "DevEx", a.bob.ID, a.carol.ID)
	byTeam := scaleBinding()
	byTeam.Approvals, byTeam.Approvers = 2, []ApproverRef{{Type: ApproverTeam, ID: devex}}
	task, err := a.svc.Create(ctx, a.alice, writeTask(byTeam))
	if err != nil {
		t.Fatalf("two approvals from a team of two: %v", err)
	}
	got, _ := a.svc.Get(ctx, task.ID)
	if b := got.Actions[0]; len(b.Approvers) != 1 || b.Approvers[0].Name != "DevEx" || b.Approvers[0].Type != ApproverTeam {
		t.Errorf("the approvers read back by name: %+v", b.Approvers)
	}
	read := ActionBinding{Source: servedSource, Action: "workload_status", Approvers: only(a.bob.ID)}
	if _, err := a.svc.Create(ctx, a.alice, writeTask(read)); err == nil {
		t.Error("a read names no approvers")
	}
}

func TestANoApprovalWriteRunsAtOnceWhenTheRunReadNothingSensitive(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.letScaleRunUnapproved()
	b := scaleBinding()
	b.Approvals, b.Approvers = 0, only(a.bob.ID)
	task, err := a.svc.Create(ctx, a.alice, writeTask(b))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := a.svc.Get(ctx, task.ID); got.Actions[0].Approvals != 0 {
		t.Fatalf("no approval is kept where it is allowed: %+v", got.Actions[0])
	}
	a.catalog.assets = map[string]*asset.Asset{"mrn://table/postgresql/orders": {Name: ptr("orders"),
		Schema: map[string]string{"columns": `[{"column_name":"id","data_type":"int"},{"column_name":"total","data_type":"int"}]`}}}
	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "total"}}, Rows: [][]any{{1}},
		ReferencedMRNs: []string{"mrn://table/postgresql/orders"}}
	g := a.gov(t, task, nil)
	if _, err := g.Query(ctx, "warehouse", "SELECT sum(total) AS total FROM orders", 10); err != nil {
		t.Fatal(err)
	}
	ack, err := g.ProposeAction(ctx, scaleCall("api", 4))
	if err != nil {
		t.Fatal(err)
	}
	if ack.State != agent.ChangeSucceeded {
		t.Fatalf("it ran at once: %+v", ack)
	}
	p := a.change(t, ack.ID)
	if p.ApprovalsRequired != 0 || len(p.Approvals) != 0 || !p.Undoable {
		t.Errorf("it is recorded, with no approvals, and can be undone: %+v", p)
	}
	if len(a.told.waiting) != 0 {
		t.Errorf("nobody is asked to approve it: %+v", a.told.waiting)
	}
	last := a.hub.executes[len(a.hub.executes)-1]
	if last.Approval != nil {
		t.Error("it is sent with no approval for the runner's policy to judge")
	}
	events, err := a.actions.Events(ctx, auth.NewUserPrincipal(a.adminU), ack.ID)
	if err != nil || !slices.ContainsFunc(events, func(e actions.Event) bool { return e.Kind == actions.EventRanWithoutApproval }) {
		t.Errorf("the log says it ran without approval: %+v %v", events, err)
	}
}

func TestANoApprovalWriteWaitsWhenTheRunReadSomethingSensitive(t *testing.T) {
	for name, tc := range map[string]struct {
		read func(t *testing.T, a *actionHarness, g *governed)
		why  string
		// reads is how many of the runner's own reads the run made.
		reads int
	}{
		"a sensitive column": {func(t *testing.T, a *actionHarness, g *governed) {
			a.catalog.assets = map[string]*asset.Asset{"mrn://table/postgresql/customers": {Name: ptr("customers"),
				Schema: map[string]string{"columns": `[{"column_name":"id","data_type":"int"},{"column_name":"email","data_type":"text"}]`}}}
			a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "email"}}, Rows: [][]any{{"x@example.com"}},
				ReferencedMRNs: []string{"mrn://table/postgresql/customers"}}
			if _, err := g.Query(t.Context(), "warehouse", "SELECT email FROM customers", 10); err != nil {
				t.Fatal(err)
			}
		}, "Read customers.email", 0},
		"a query that cannot be traced": {func(t *testing.T, a *actionHarness, g *governed) {
			a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "n"}}, ReferencedMRNs: []string{dataquery.SourceMRN("warehouse")}}
			if _, err := g.Query(t.Context(), "warehouse", "SELECT n FROM somewhere", 10); err != nil {
				t.Fatal(err)
			}
		}, "Ran a query on warehouse that could not be traced to catalogued tables", 0},
		"a table not in the catalogue": {func(t *testing.T, a *actionHarness, g *governed) {
			a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "n"}}, ReferencedMRNs: []string{"mrn://table/postgresql/ghost"}}
			if _, err := g.Query(t.Context(), "warehouse", "SELECT n FROM ghost", 10); err != nil {
				t.Fatal(err)
			}
		}, "Read mrn://table/postgresql/ghost, which is not in the catalogue", 0},
		"a tool's output": {func(t *testing.T, a *actionHarness, g *governed) {
			if _, err := g.Observe(t.Context(), agent.ObserveCall{Source: servedSource, Action: "workload_status",
				Params: map[string]any{"namespace": "payments", "name": "api"}}); err != nil {
				t.Fatal(err)
			}
		}, "Used what Status on k8s returned", 1},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			ctx := t.Context()
			a.letScaleRunUnapproved()
			b := scaleBinding()
			b.Approvals, b.Approvers = 0, only(a.bob.ID)
			task, err := a.svc.Create(ctx, a.alice, writeTask(b, ActionBinding{Source: servedSource, Action: "workload_status"}))
			if err != nil {
				t.Fatal(err)
			}
			g := a.gov(t, task, nil)
			tc.read(t, a, g)
			ack, err := g.ProposeAction(ctx, scaleCall("api", 4))
			if err != nil {
				t.Fatal(err)
			}
			if ack.State != agent.ChangeWaiting || ack.Approvals != 1 || ack.Because != tc.why {
				t.Fatalf("it waits for one approval: %+v", ack)
			}
			p := a.change(t, ack.ID)
			if p.Status != actions.StatusPending || p.ApprovalReason != tc.why || len(p.Approvers) != 1 || p.Approvers[0].Name != "bob" {
				t.Fatalf("it waits on bob, saying why: %q %q %+v", p.Status, p.ApprovalReason, p.Approvers)
			}
			if len(a.told.waiting) != 1 || !slices.Equal(a.told.waiting[0].to, []string{a.bob.ID}) || len(a.hub.executes) != tc.reads {
				t.Errorf("bob is told, and nothing ran: %+v", a.told.waiting)
			}
			done, err := a.approve(t, a.bob, p.ID)
			if err != nil || done.Status != actions.StatusSucceeded {
				t.Fatalf("bob approves it: %v %+v", err, done)
			}
		})
	}
}

func TestNoApprovalIsOnlyKeptWhereTheWriteAndPolicyAllowIt(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	// The policy asks for one approval, so zero means the least: one.
	b := scaleBinding()
	b.Approvals = 0
	task, err := a.svc.Create(ctx, a.alice, writeTask(b))
	if err != nil {
		t.Fatal(err)
	}
	if task.Actions[0].Approvals != 1 {
		t.Errorf("zero is lifted to the least the policy needs: %d", task.Actions[0].Approvals)
	}
	// A self-healing write is not undone, so never runs unapproved.
	a.hub.mu.Lock()
	for i := range a.hub.served.Policy.Tools {
		a.hub.served.Policy.Tools[i].Approvals = 0
	}
	a.hub.mu.Unlock()
	restart := ActionBinding{Source: servedSource, Action: "rollout_restart"}
	in := writeTask(restart)
	in.Name = "restart payments"
	task, err = a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if task.Actions[0].Approvals != 1 {
		t.Errorf("a self-healing write needs approval: %d", task.Actions[0].Approvals)
	}
	if minApprovals(3, "reversible", 0) != 2 || minApprovals(1, "irreversible", 0) != 1 || minApprovals(1, "reversible", 1) != 1 ||
		minApprovals(1, "reversible", 0) != 0 || minApprovals(2, "reversible", 0) != 1 {
		t.Error("minApprovals")
	}
}

func TestDraftNamesApproversFromTheDescription(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.team(t, "DevEx", a.bob.ID, a.carol.ID)
	a.letScaleRunUnapproved()
	var sent []llm.Turn
	a.model.replies = []func(llm.Turn) *llm.Reply{func(turn llm.Turn) *llm.Reply {
		sent = append(sent, turn)
		return reply(toolCall("c1", draftToolName, map[string]any{
			"name": "x", "instructions": "Keep the payments api healthy.", "when": map[string]any{"type": "manual"},
			"tools": []map[string]any{
				{"source": servedSource, "action": "scale", "reason": "x", "no_approval": true},
				{"source": servedSource, "action": "rollout_restart", "reason": "x", "no_approval": true,
					"approvers": []map[string]any{{"type": "team", "name": "devex"}, {"type": "user", "name": "Mallory"}}},
				{"source": servedSource, "action": "delete_deployment", "reason": "x"},
			},
		}))(turn)
	}}
	d, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Scale without asking; DevEx and Mallory approve restarts"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !strings.Contains(sent[0].Text, `"teams":["DevEx"]`) || !strings.Contains(sent[0].Text, `"username":"bob"`) {
		t.Fatalf("the model is told who may approve: %s", sent[0].Text)
	}
	byAction := map[string]ActionBinding{}
	for _, w := range d.Writes {
		byAction[w.Binding.Action] = w.Binding
	}
	if s := byAction["scale"]; s.Approvals != 0 || len(s.Approvers) != 0 {
		t.Errorf("no approval where allowed, and nobody named: %+v", s)
	}
	if r := byAction["rollout_restart"]; r.Approvals != 1 || len(r.Approvers) != 1 || r.Approvers[0].Name != "DevEx" {
		t.Errorf("a self-healing write keeps one approval, from DevEx: %+v", r)
	}
	if del := byAction["delete_deployment"]; del.Approvals != 2 || len(del.Approvers) != 0 {
		t.Errorf("nothing said means nobody is named, so the pipeline's owner and the administrators approve: %+v", del)
	}
	dropped := strings.Join(d.Dropped, "\n")
	if !strings.Contains(dropped, "Restart still needs approval") || !strings.Contains(dropped, "Nobody here is called Mallory") {
		t.Errorf("what could not be honoured is said: %v", d.Dropped)
	}
}
