package tasks

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/llm"
)

// A run that asked for a change and then lost its words did what it was asked, and what waits is what its owner has to hear.
func TestARunThatAskedForAChangeAndWroteNothingSaysWhatWaits(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, writeTask(scaleBinding()))
	propose := reply(toolCall("c1", "propose_action", map[string]any{"source": servedSource, "action": "scale", "reason": "asked to",
		"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "replicas": 3}}))
	silent := func(llm.Turn) *llm.Reply { return &llm.Reply{Text: "All done.", Stop: llm.StopEnd} }
	a.model.replies = []func(llm.Turn) *llm.Reply{propose, silent, silent, silent}
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := a.runOne(t)
	if run.Status != StatusSucceeded || run.Outcome != "partial" || run.Result == nil || !strings.Contains(run.Result.Summary, "waits for approval") {
		t.Fatalf("run: %s %s %s %+v", run.Status, run.Outcome, run.Error, run.Result)
	}
	if !run.WaitsForApproval || strings.Contains(run.Result.Summary, "scale on") {
		t.Errorf("waits %v: %q", run.WaitsForApproval, run.Result.Summary)
	}
	list, _, err := a.actions.ListForTask(ctx, task.ID, actions.Filter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %d", err, len(list))
	}
	if p := a.change(t, list[0].ID); !strings.Contains(p.Reason.Text, "looked nothing up") {
		t.Errorf("whoever approves is not told: %q", p.Reason.Text)
	}

	// A model that is gone is a failed run all the same, and says both
	a.clock = a.clock.Add(time.Minute)
	a.model.turns = nil
	a.model.replies = []func(llm.Turn) *llm.Reply{propose}
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if run = a.runOne(t); run.Status != StatusFailed || !strings.Contains(run.Error, "Ask an administrator to check the model in Settings.") || !strings.Contains(run.Error, "waits for approval") {
		t.Errorf("run: %s %q", run.Status, run.Error)
	}
}

// Some models call a job not completed because its change still waits, which is how it is meant to go.
func TestARunWhoseChangeWaitsHasNotFailed(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, writeTask(scaleBinding()))
	propose := reply(toolCall("c1", "propose_action", map[string]any{"source": servedSource, "action": "scale", "reason": "asked to",
		"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "replicas": 3}}))
	submit := func(summary string) func(llm.Turn) *llm.Reply {
		return reply(toolCall("c2", "submit_result", map[string]any{"outcome": "not_completed", "summary": summary, "figures": []any{}, "tables": []any{}}))
	}
	for want, replies := range map[string][]func(llm.Turn) *llm.Reply{
		StatusSucceeded: {propose, submit("The change is proposed and nothing has changed yet.")},
		StatusFailed:    {submit("Nothing could be read.")},
	} {
		a.clock = a.clock.Add(time.Minute)
		a.model.turns, a.model.replies = nil, replies
		if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
			t.Fatal(err)
		}
		if run := a.runOne(t); run.Status != want {
			t.Errorf("want %s: %s %s %q", want, run.Status, run.Outcome, run.Error)
		}
	}
}

func TestAgentsSeeWhoOwnsAnAsset(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	db := a.svc.store.db
	for _, name := range []string{"orders", "refunds"} {
		mrn := "mrn://asset/table/shop/" + name
		if _, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, $2, 'Table', '{shop}', 'test')`, name, mrn); err != nil {
			t.Fatal(err)
		}
		a.catalog.assets = map[string]*asset.Asset{mrn: {ID: name, MRN: &mrn, Name: &name, Type: "Table"}}
		want := []string{}
		if name == "orders" {
			want = []string{"alice"}
			if _, err := db.Exec(ctx, `INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, $2)`, name, a.aliceU.ID); err != nil {
				t.Fatal(err)
			}
		}
		got, err := (&governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}).GetAsset(ctx, mrn)
		if err != nil || !slices.Equal(got.Owners, want) || got.Owners == nil {
			t.Errorf("%s: %v %+v", name, err, got)
		}
	}
}

func TestAgentsAreNotSentToSomeoneWhoseAccountIsClosed(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	db := a.svc.store.db
	mrn, name := "mrn://asset/table/shop/orders", "orders"
	if _, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, $2, 'Table', '{shop}', 'test')`, name, mrn); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `WITH u AS (INSERT INTO users (username, name, active) VALUES ('gwen', 'Gwen', false) RETURNING id) INSERT INTO asset_owners (asset_id, user_id) SELECT $1, id FROM u`, name); err != nil {
		t.Fatal(err)
	}
	a.catalog.assets = map[string]*asset.Asset{mrn: {ID: name, MRN: &mrn, Name: &name, Type: "Table", Metadata: map[string]any{"owner": "gwen", "owner_email": "lea@x.io"}}}
	look := func(want ...string) {
		t.Helper()
		got, err := (&governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}).GetAsset(ctx, mrn)
		if err == nil && (got.Metadata["owner"] != "gwen" || got.Metadata["owner_email"] != "lea@x.io") {
			t.Errorf("the source names %v", got.Metadata)
		}
		if err != nil || !slices.Equal(got.Owners, want) {
			t.Errorf("%v %+v, want %v", err, got, want)
		}
	}
	look()
	if _, err := db.Exec(ctx, `INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, $2)`, name, a.aliceU.ID); err != nil {
		t.Fatal(err)
	}
	look("alice")

	entry := knowledgeSummary(knowledge.Summary{Owners: []knowledge.Owner{{Name: "Gwen", Type: "user", Closed: true}}})
	if len(entry.Owners) != 0 {
		t.Errorf("an entry's owners: %v", entry.Owners)
	}
}
