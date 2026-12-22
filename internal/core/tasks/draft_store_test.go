package tasks

import (
	"errors"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

func TestADraftIsKeptForItsPersonAndTakenOnce(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	team := a.team(t, "Platform")
	a.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", draftToolName, map[string]any{
		"name": "Workload check", "instructions": "Check every workload and say which are unhealthy.",
		"when":            map[string]any{"type": "schedule", "cron": "0 8 * * *"},
		"tools":           []map[string]any{{"source": servedSource, "action": "workload_status", "reason": "to see their health"}},
		"reports_to_team": "platform",
	}))}
	alice := Actor{Principal: asUser(person(a.aliceU.ID, [2]string{"teams", "view"}))}
	d, err := a.svc.Draft(ctx, alice, DraftInput{Description: "Check the workloads every day at 08:00 and tell the Platform team"})
	if err != nil {
		t.Fatal(err)
	}
	if d.ReportsTo == nil || d.ReportsTo.ID != team || d.ModelWarning != "" || d.NeedsSwitchingOn == nil || len(d.NeedsSwitchingOn) != 0 {
		t.Errorf("draft: %+v", d)
	}
	asBob := Actor{Principal: asUser(a.bob)}
	if _, err := a.svc.GetDraft(ctx, asBob, d.ID); !errors.Is(err, ErrDraftNotFound) {
		t.Errorf("bob reads it: %v", err)
	}
	if _, err := a.svc.TakeDraft(ctx, asBob, d.ID); !errors.Is(err, ErrDraftNotFound) {
		t.Errorf("bob takes it: %v", err)
	}
	if _, err := a.svc.GetDraft(ctx, alice, "x"); !errors.Is(err, ErrDraftNotFound) {
		t.Errorf("not an id: %v", err)
	}
	kept, err := a.svc.GetDraft(ctx, alice, d.ID)
	if err != nil || kept.Name != d.Name || kept.Prompt != d.Prompt || len(kept.Reads) != len(d.Reads) {
		t.Fatalf("kept: %+v %v", kept, err)
	}
	taken, err := a.svc.TakeDraft(ctx, alice, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.svc.TakeDraft(ctx, alice, d.ID); !errors.Is(err, ErrDraftNotFound) {
		t.Errorf("taken twice: %v", err)
	}
	if n := len(a.model.turns); n != 1 {
		t.Errorf("reading a draft asked the model: %d", n)
	}
	task, err := a.svc.Create(ctx, alice, taken.Input())
	if err != nil || len(task.Actions) != len(d.Reads)+len(d.Writes) || task.ReportsTo == nil {
		t.Errorf("created as drafted: %+v %v", task, err)
	}
}

func TestADraftLapses(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.model.replies = []func(llm.Turn) *llm.Reply{draftProposal("0 8 * * *")}
	d, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Check the workloads every day at 08:00"})
	if err != nil {
		t.Fatal(err)
	}
	a.clock = a.clock.Add(draftTTL)
	if _, err := a.svc.GetDraft(ctx, a.alice, d.ID); !errors.Is(err, ErrDraftNotFound) {
		t.Errorf("read after it lapsed: %v", err)
	}
	if err := a.svc.store.pruneDrafts(ctx, a.clock); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.svc.store.db.QueryRow(ctx, `SELECT COUNT(*) FROM task_drafts`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d left: %v", n, err)
	}
}

// The draft says so when the model the task would run on, which need not be the one that drafted it, is too small.
func TestADraftWarnsOfAModelTooSmallToRunIt(t *testing.T) {
	a := newActionHarness(t)
	a.models.contextTokens = 9000
	d := &Draft{Name: "x", Prompt: "Count orders."}
	if err := a.svc.completeDraft(t.Context(), d); err != nil || !strings.Contains(d.ModelWarning, "context window") {
		t.Errorf("warning %q: %v", d.ModelWarning, err)
	}
	a.models.err = modelconn.ErrNoModel
	if err := a.svc.completeDraft(t.Context(), d); err != nil || d.ModelWarning != "" {
		t.Errorf("no model to warn about: %q %v", d.ModelWarning, err)
	}
}

func TestADraftsUnknownTeamLeavesThePerson(t *testing.T) {
	cat := testCatalogue(t)
	d := cat.check(proposedTask{Instructions: "x", ReportsTo: "Nobody"}, "x")
	if d.ReportsTo != nil || len(d.Dropped) != 1 || !strings.Contains(d.Dropped[0], "Nobody") {
		t.Errorf("draft: %+v", d)
	}
}
