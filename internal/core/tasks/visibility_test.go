package tasks

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
)

const (
	bobID   = "6f1c1c1e-0000-4000-8000-000000000002"
	robotID = "6f1c1c1e-0000-4000-8000-0000000000aa"
	otherID = "6f1c1c1e-0000-4000-8000-0000000000ab"
)

// Managing tasks lets anyone save anyone's task, which makes it theirs. What it answered before used someone else's access, so it does not come with it.
func TestSavingSomeonesTaskDoesNotOpenItsOldResults(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	bob := person(bobID)
	h.addUser(t, bob)
	asBob, asAlice := asUser(bob), h.alice.Principal
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if task.Owner == nil || *task.Owner != (TaskOwner{Type: RunAsUser, ID: asAlice.ID(), Name: "alice"}) {
		t.Errorf("owner: %+v", task.Owner)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{done("Alice's answer."), done("Bob's answer.")}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	old := h.runOne(t)

	reads := func(p auth.Principal, id string) bool {
		t.Helper()
		run, err := h.svc.GetRun(ctx, id, p)
		if err != nil {
			t.Fatal(err)
		}
		if (run.Result == nil) != (run.Steps == nil) {
			t.Errorf("a result without its steps, or the other way round: %+v", run)
		}
		return run.Result != nil
	}
	if !reads(asAlice, old.ID) || !reads(reader, old.ID) || reads(asBob, old.ID) || reads(nil, old.ID) {
		t.Error("a result is for its owner and holders of tasks:read")
	}

	// Bob takes it over as an administrator, and is an ordinary member again afterwards
	if _, err := h.svc.Update(ctx, Actor{Principal: asUser(admin(bobID))}, task.ID, ordersTask()); err != nil {
		t.Fatal(err)
	}
	if reads(asBob, old.ID) || !reads(asAlice, old.ID) {
		t.Error("the old result follows the access it was read with")
	}
	if _, err := h.svc.RunNow(ctx, Actor{Principal: asBob}, task.ID); err != nil {
		t.Fatal(err)
	}
	fresh := h.runOne(t)
	if !reads(asBob, fresh.ID) || reads(asAlice, fresh.ID) {
		t.Error("the new result is bob's")
	}

	// Lists decide run by run
	excerpts := func(p auth.Principal) map[string]string {
		t.Helper()
		runs, _, _, err := h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, p)
		if err != nil {
			t.Fatal(err)
		}
		feed, _, err := h.svc.ListResults(ctx, ResultFilter{}, p)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range runs {
			out[r.ID] = r.Excerpt
		}
		for _, r := range feed {
			if out[r.ID] != r.Excerpt {
				t.Errorf("the feed and the task's list disagree on %s: %q %q", r.ID, r.Excerpt, out[r.ID])
			}
		}
		return out
	}
	if got := excerpts(asBob); got[old.ID] != "" || got[fresh.ID] != "Bob's answer." {
		t.Errorf("bob's list: %v", got)
	}
	if got := excerpts(asAlice); got[old.ID] != "Alice's answer." || got[fresh.ID] != "" {
		t.Errorf("alice's list: %v", got)
	}
	if got, _ := h.svc.GetWithResult(ctx, task.ID, asAlice); got.LatestResult != nil {
		t.Error("alice reads bob's latest result")
	}
	list, _, _, err := h.svc.List(ctx, ListFilter{Viewer: asBob})
	if err != nil || list[0].LatestResult == nil || list[0].LatestResult.Excerpt != "Bob's answer." {
		t.Errorf("bob's task list: %+v %v", list, err)
	}
}

func TestWhoMayRunATaskAsAServiceAccount(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	bob := person(bobID)
	h.addUser(t, bob)
	boss := admin("6f1c1c1e-0000-4000-8000-00000000000c")
	h.addUser(t, boss)
	h.addAccount(t, account(robotID, h.alice.Principal.ID()))
	h.robots.byID[otherID] = account(otherID, bobID)
	h.robots.byID[systemAccountID] = account(systemAccountID, h.alice.Principal.ID())
	asBob, asBoss := Actor{Principal: asUser(bob)}, Actor{Principal: asUser(boss)}
	asRobot := Actor{Principal: serviceAccountPrincipal(h.robots.byID[robotID])}
	n := 0
	create := func(a Actor, sa string) (*Task, error) {
		n++
		in := ordersTask()
		in.Name, in.RunAsServiceAccountID = fmt.Sprintf("task %d", n), sa
		return h.svc.Create(ctx, a, in)
	}

	task, err := create(h.alice, robotID)
	if err != nil || task.RunAs.ID != robotID || !task.Owner.is(RunAsUser, h.alice.Principal.ID()) {
		t.Fatalf("alice made the account: %+v %v", task, err)
	}
	// Someone who may not use an account cannot tell whether it exists
	for _, id := range []string{otherID, systemAccountID, uuid.NewString(), "not-a-uuid"} {
		if _, err := create(h.alice, id); !errors.Is(err, ErrServiceAccountForbidden) {
			t.Errorf("alice names %s: %v", id, err)
		}
	}
	if _, err := create(asBoss, otherID); err != nil {
		t.Errorf("an administrator may use any: %v", err)
	}
	_, err = create(asBoss, uuid.NewString())
	wantInvalid(t, err, "run_as_service_account_id")
	own, err := create(asRobot, "")
	if err != nil || own.RunAs.ID != robotID || !own.Owner.is(RunAsServiceAccount, robotID) {
		t.Errorf("a service account's task runs as itself and is its own: %+v %v", own, err)
	}
	if _, err := create(asRobot, otherID); !errors.Is(err, ErrServiceAccountForbidden) {
		t.Errorf("an account names another: %v", err)
	}

	if _, err := h.svc.RunNow(ctx, asBob, task.ID); !errors.Is(err, ErrNotOwner) {
		t.Errorf("bob runs it: %v", err)
	}
	for name, a := range map[string]Actor{"its maker": h.alice, "an administrator": asBoss} {
		if _, err := h.svc.RunNow(ctx, a, task.ID); err != nil {
			t.Errorf("%s runs it: %v", name, err)
		}
	}
	if _, err := h.svc.RunNow(ctx, asRobot, task.ID); !errors.Is(err, ErrNotOwner) {
		t.Errorf("the account runs a task that is alice's: %v", err)
	}
	h.robots.byID[robotID].Active = false
	_, err = create(h.alice, robotID)
	wantInvalid(t, err, "run_as_service_account_id")
	h.robots.byID = map[string]*serviceaccount.ServiceAccount{}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); !errors.Is(err, ErrNotRunAs) {
		t.Errorf("the account is gone: %v", err)
	}
}

func TestReportsToIsAPersonOrTeamTheSaverMaySee(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	alice := person(h.alice.Principal.ID(), [2]string{"teams", "view"})
	seesTeams := Actor{Principal: asUser(alice)}
	h.addUser(t, person(bobID))
	var team string
	if err := h.svc.store.db.QueryRow(ctx, `INSERT INTO teams (name) VALUES ('Platform') RETURNING id::text`).Scan(&team); err != nil {
		t.Fatal(err)
	}
	in := ordersTask()
	for name, to := range map[string]*ReportsTo{
		"no directory access": {Type: ApproverUser, ID: bobID}, "no such team": {Type: ApproverTeam, ID: uuid.NewString()},
		"not an id": {Type: ApproverTeam, ID: "x"}, "not a kind": {Type: "channel", ID: team},
	} {
		in.ReportsTo = to
		if _, err := h.svc.Create(ctx, seesTeams, in); err == nil {
			t.Errorf("%s was accepted", name)
		} else if !strings.HasPrefix(err.Error(), "reports_to") {
			t.Errorf("%s: %v", name, err)
		}
	}
	in.ReportsTo = &ReportsTo{Type: ApproverTeam, ID: team, Name: "ignored"}
	_, err := h.svc.Create(ctx, h.alice, in)
	wantInvalid(t, err, "reports_to")

	task, err := h.svc.Create(ctx, seesTeams, in)
	if err != nil {
		t.Fatal(err)
	}
	want := ReportsTo{Type: ApproverTeam, ID: team, Name: "Platform"}
	if task.ReportsTo == nil || *task.ReportsTo != want {
		t.Errorf("created: %+v", task.ReportsTo)
	}
	if list, _, _, err := h.svc.List(ctx, ListFilter{}); err != nil || list[0].ReportsTo == nil || *list[0].ReportsTo != want {
		t.Errorf("listed: %+v %v", list, err)
	}
	// An edit by someone who may not look the team up keeps it
	if task, err = h.svc.Update(ctx, h.alice, task.ID, in); err != nil || task.ReportsTo == nil || *task.ReportsTo != want {
		t.Errorf("kept: %+v %v", task, err)
	}
	// Everyone may name themselves, and those with the directory anyone
	in.ReportsTo = &ReportsTo{Type: ApproverUser, ID: alice.ID}
	if task, err = h.svc.Update(ctx, h.alice, task.ID, in); err != nil || task.ReportsTo == nil || *task.ReportsTo != (ReportsTo{Type: ApproverUser, ID: alice.ID, Name: "alice"}) {
		t.Errorf("myself: %+v %v", task, err)
	}
	in.ReportsTo.ID = bobID
	directory := Actor{Principal: asUser(person(alice.ID, [2]string{"users", "view"}))}
	if task, err = h.svc.Update(ctx, directory, task.ID, in); err != nil || task.ReportsTo == nil || task.ReportsTo.ID != bobID {
		t.Errorf("bob: %+v %v", task, err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE users SET active = false WHERE id = $1`, bobID); err != nil {
		t.Fatal(err)
	}
	_, err = h.svc.Update(ctx, directory, task.ID, in)
	wantInvalid(t, err, "reports_to")
	in.ReportsTo = &ReportsTo{Type: ApproverTeam, ID: team}
	if _, err = h.svc.Update(ctx, seesTeams, task.ID, in); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `DELETE FROM teams WHERE id = $1`, team); err != nil {
		t.Fatal(err)
	}
	if task, err = h.svc.Get(ctx, task.ID); err != nil || task.ReportsTo != nil {
		t.Errorf("a team that is gone leaves the owner: %+v %v", task, err)
	}
}
