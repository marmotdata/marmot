package tasks

import (
	"errors"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// What Rights says someone may do is what the methods then let them do, in every state an agent can be in.
func TestRightsAgreeWithTheMethods(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	in := writeTask(scaleBinding())
	in.Name = "watched"
	task, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	actors := map[string]Actor{"owner": a.alice, "other": {Principal: asUser(a.bob)}, "admin": a.admin, "nobody": {}}
	want := map[string]map[string]Rights{
		"ready": {
			"owner": {}, "admin": {Run: ErrNotRunAs, Resume: ErrNotRunAs},
			"other":  {Change: ErrNotOwner, Run: ErrNotOwner, Resume: ErrNotOwner, Read: ErrNotReader},
			"nobody": {Change: ErrNotOwner, Run: ErrNotOwner, Resume: ErrNotOwner, Read: ErrNotReader},
		},
		"no model":     {"owner": {Run: ErrNoModel}},
		"no default":   {"owner": {Run: ErrNoDefaultModel}},
		"tool is off":  {"owner": {Run: ErrNeedsSwitchingOn, Resume: ErrNeedsSwitchingOn}},
		"ready as was": {"owner": {}},
	}
	for _, state := range []struct {
		name string
		make func()
	}{
		{"ready", func() {}},
		{"no model", func() { a.models.err = modelconn.ErrNoModel }},
		{"no default", func() { a.models.err = modelconn.ErrNoDefault }},
		{"tool is off", func() {
			// Served here with nothing switched on, not by a runner elsewhere
			a.models.err = nil
			a.exec(t, `UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL WHERE name = $1`, servedSource)
		}},
		{"ready as was", func() {
			a.exec(t, `UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = $2 WHERE name = $1`, servedSource, a.aliceU.ID)
		}},
	} {
		state.make()
		now, err := a.svc.Get(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		for who, actor := range actors {
			got, err := a.svc.Rights(ctx, actor, now)
			if err != nil {
				t.Fatal(err)
			}
			expected, named := want[state.name][who]
			if named {
				for what, pair := range map[string][2]error{
					"change": {got[0].Change, expected.Change}, "run": {got[0].Run, expected.Run}, "resume": {got[0].Resume, expected.Resume}, "read": {got[0].Read, expected.Read},
				} {
					if (pair[0] == nil) != (pair[1] == nil) || !errors.Is(pair[0], pair[1]) {
						t.Errorf("%s, %s may %s: %v, want %v", state.name, who, what, pair[0], pair[1])
					}
				}
			}
			_, resumed := a.svc.Resume(ctx, actor, task.ID)
			run, ran := a.svc.RunNow(ctx, actor, task.ID)
			_, renamed := a.svc.Rename(ctx, actor, task.ID, "watched")
			for what, pair := range map[string][2]error{"resume": {got[0].Resume, resumed}, "run": {got[0].Run, ran}, "change": {got[0].Change, renamed}} {
				if (pair[0] == nil) != (pair[1] == nil) || !errors.Is(pair[1], pair[0]) {
					t.Errorf("%s: %s was told %v about %s and got %v", state.name, who, pair[0], what, pair[1])
				}
			}
			if run != nil {
				rights, err := a.svc.RunRights(ctx, actor, run)
				if err != nil || rights[0].Cancel != nil {
					t.Fatalf("a run of one's own that waits: %+v %v", rights, err)
				}
				if run, err = a.svc.CancelRun(ctx, actor, run.ID); err != nil {
					t.Fatal(err)
				}
				if rights, err = a.svc.RunRights(ctx, actor, run); err != nil || !errors.Is(rights[0].Cancel, ErrRunFinished) {
					t.Fatalf("one that is over: %+v %v", rights, err)
				}
			}
		}
	}
}

func TestTakeoverSaysWhatASaveDoes(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	in := writeTask(scaleBinding())
	task, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	for who, actor := range map[string]Actor{"its owner": a.alice, "someone who may not save it": {Principal: asUser(a.bob)}, "nobody": {}} {
		if got, err := a.svc.Takeover(ctx, actor, task); got != nil || err != nil {
			t.Errorf("%s: %+v %v", who, got, err)
		}
	}
	root := a.rootAdmin(t)
	said, err := a.svc.Takeover(ctx, root, task)
	if err != nil || said == nil {
		t.Fatalf("an admin: %+v %v", said, err)
	}
	saved, err := a.svc.Update(ctx, root, task.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Owner.is(said.Owner.Type, said.Owner.ID) || saved.RunAs != said.RunAs || said.Owner.ID == a.aliceU.ID {
		t.Errorf("said %+v and did %+v %+v", said, saved.Owner, saved.RunAs)
	}
	if again, err := a.svc.Takeover(ctx, root, saved); again != nil || err != nil {
		t.Errorf("it is theirs now: %+v %v", again, err)
	}
}

// Running held events uses them up, so a run that is sure to fail leaves them.
func TestHeldEventsWaitForAModel(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task, err := a.svc.Create(ctx, a.alice, alertTask("held"))
	if err != nil {
		t.Fatal(err)
	}
	holdEvent(t, a, task.ID, webhookEvent(a.clock), a.clock)
	a.models.err = modelconn.ErrNoModel
	if _, err := a.svc.RunHeldEvents(ctx, a.alice, task.ID); !errors.Is(err, ErrNoModel) {
		t.Errorf("without a model: %v", err)
	}
	if now, err := a.svc.Get(ctx, task.ID); err != nil || now.HeldEvents != 1 {
		t.Fatalf("the event is still held: %+v %v", now, err)
	}
	a.models.err = nil
	if _, err := a.svc.RunHeldEvents(ctx, a.alice, task.ID); err != nil {
		t.Errorf("with one: %v", err)
	}
}

func TestSavingADraftUsesItUp(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.model.replies = []func(llm.Turn) *llm.Reply{draftProposal("0 8 * * *")}
	d, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Check the workloads every day at 08:00"})
	if err != nil {
		t.Fatal(err)
	}
	in := d.Input()
	in.DraftID, in.Name = d.ID, "bob's"
	in.Actions, in.Sources = nil, nil
	if _, err := a.svc.Create(ctx, Actor{Principal: asUser(a.bob)}, in); err != nil {
		t.Fatal(err)
	}
	if _, err := a.svc.GetDraft(ctx, a.alice, d.ID); err != nil {
		t.Errorf("someone else naming it leaves it alone: %v", err)
	}
	in.Name, in.Prompt = "alice's", ""
	if _, err := a.svc.Create(ctx, a.alice, in); err == nil {
		t.Fatal("an agent needs instructions")
	}
	if _, err := a.svc.GetDraft(ctx, a.alice, d.ID); err != nil {
		t.Errorf("a save that failed leaves it to try again: %v", err)
	}
	in.Prompt = d.Prompt
	if _, err := a.svc.Create(ctx, a.alice, in); err != nil {
		t.Fatal(err)
	}
	if _, err := a.svc.GetDraft(ctx, a.alice, d.ID); !errors.Is(err, ErrDraftNotFound) {
		t.Errorf("saved, so gone: %v", err)
	}
}
