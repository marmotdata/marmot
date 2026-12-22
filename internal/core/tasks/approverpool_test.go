package tasks

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/user"
)

func scaleApprovedBy(refs ...ApproverRef) Input {
	b := scaleBinding()
	b.Approvers = refs
	return writeTask(b)
}

func teamRef(id string) ApproverRef { return ApproverRef{Type: ApproverTeam, ID: id} }

// rootAdmin adds a second administrator, who can sign in and owns nothing.
func (a *actionHarness) rootAdmin(t *testing.T) Actor {
	t.Helper()
	a.addUser(t, a.adminU)
	return Actor{Principal: auth.NewUserPrincipal(a.adminU)}
}

// waitsOn is who a change waits on, by id.
func waitsOn(p *actions.Proposal) []string {
	out := []string{}
	for _, r := range p.Approvers {
		out = append(out, r.Type+":"+r.ID)
	}
	return out
}

func TestOnlySomeoneWhoMayApproveCanNameOthers(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	bob := Actor{Principal: auth.NewUserPrincipal(a.bob)}
	root := a.rootAdmin(t)
	owners := a.team(t, "Owners", a.aliceU.ID, a.adminU.ID)
	mixed := a.team(t, "Mixed", a.aliceU.ID, a.carol.ID)
	empty := a.team(t, "Empty")
	person := func(u *user.User) ApproverRef { return ApproverRef{Type: ApproverUser, ID: u.ID} }
	n := 0
	for name, tc := range map[string]struct {
		saver Actor
		refs  []ApproverRef
		want  string
	}{
		"themselves, on a pipeline that is not theirs": {bob, []ApproverRef{person(a.bob)}, "bob may not approve changes to k8s"},
		"a friend":                          {bob, []ApproverRef{person(a.carol)}, "carol may not approve"},
		"themselves beside the owner":       {bob, []ApproverRef{person(a.aliceU), person(a.bob)}, "bob may not approve"},
		"a team with someone who may not":   {bob, []ApproverRef{teamRef(mixed)}, "not everyone in Mixed may approve"},
		"the owner alone":                   {bob, []ApproverRef{person(a.aliceU)}, ""},
		"a team of people who all may":      {bob, []ApproverRef{teamRef(owners)}, ""},
		"the owner and a team nobody is in": {bob, []ApproverRef{person(a.aliceU), teamRef(empty)}, ""},
		"nobody":                            {bob, []ApproverRef{}, ""},
		"the owner naming a friend":         {a.alice, []ApproverRef{person(a.carol)}, ""},
		"the owner naming a mixed team":     {a.alice, []ApproverRef{teamRef(mixed)}, ""},
		"an administrator naming someone":   {root, []ApproverRef{person(a.carol)}, ""},
	} {
		in := scaleApprovedBy(tc.refs...)
		n++
		in.Name = fmt.Sprint("agent ", n)
		_, err := a.svc.Create(ctx, tc.saver, in)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		var ve *ValidationError
		if !errors.As(err, &ve) || !strings.HasPrefix(ve.Field, "actions[0].approvers[") || !strings.Contains(ve.Message, tc.want) || !strings.Contains(ve.Message, "admin, alice or root can name them") {
			t.Errorf("%s: want %q and who can, got %v", name, tc.want, err)
		}
	}

	// A team that owns the pipeline speaks for it through each of its members.
	platform := a.team(t, "Platform", a.bob.ID)
	a.exec(t, `UPDATE ingestion_schedules SET owner_user_id = NULL, owner_team_id = $2 WHERE name = $1`, servedSource, platform)
	in := scaleApprovedBy(person(a.carol))
	in.Name = "by the team"
	if _, err := a.svc.Create(ctx, bob, in); err != nil {
		t.Errorf("a member of the team that owns it: %v", err)
	}
	in.Name = "by nobody in it"
	if _, err := a.svc.Create(ctx, a.alice, in); err == nil || !strings.Contains(err.Error(), "admin, bob or root can name them") {
		t.Errorf("the one who owned it before: %v", err)
	}
	// Owning a pipeline is no say in it for someone who may not approve at all.
	a.exec(t, `DELETE FROM role_permissions WHERE permission_id = (SELECT id FROM permissions WHERE name = 'approve_tools') AND role_id = (SELECT id FROM roles WHERE name = 'user')`)
	in.Name = "by one who may not approve"
	if _, err := a.svc.Create(ctx, bob, in); err == nil || !strings.Contains(err.Error(), "carol may not approve") {
		t.Errorf("an owner without tool:approve: %v", err)
	}
}

func TestAServiceAccountCannotNameWhoApproves(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	sa := account(robotID, a.aliceU.ID, [2]string{"tasks", "manage"}, [2]string{"tool", "use"}, [2]string{"assets", "view"})
	a.addAccount(t, sa)
	robot := Actor{Principal: serviceAccountPrincipal(sa)}
	if _, err := a.svc.Create(ctx, robot, scaleApprovedBy(only(a.carol.ID)...)); err == nil || !strings.Contains(err.Error(), "carol may not approve") {
		t.Errorf("a service account approves nothing, so it has nobody to add: %v", err)
	}
	if _, err := a.svc.Create(ctx, robot, scaleApprovedBy(only(a.aliceU.ID)...)); err != nil {
		t.Errorf("it may narrow to the owner: %v", err)
	}
	// Alice runs an agent as it: the word is hers, who saved it, and not the account's.
	in := scaleApprovedBy(only(a.carol.ID)...)
	in.Name, in.RunAsServiceAccountID = "as the robot", robotID
	if _, err := a.svc.Create(ctx, a.alice, in); err != nil {
		t.Errorf("the owner, running as an account: %v", err)
	}
}

func TestWhoeverSavesAnAgentAnswersForWhoItNames(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	root := a.rootAdmin(t)
	a.ownedBy(t, servedSource, nil)
	in := scaleApprovedBy(only(a.carol.ID)...)
	if _, err := a.svc.Create(ctx, a.alice, in); err == nil {
		t.Fatal("alice may not approve there, so she may not name carol")
	}
	in.Actions[0].Approvers = []ApproverRef{}
	task, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	in = scaleApprovedBy(only(a.carol.ID)...)
	if _, err := a.svc.Update(ctx, a.alice, task.ID, in); err == nil || !strings.Contains(err.Error(), "carol may not approve") {
		t.Errorf("nor in an edit: %v", err)
	}
	// An administrator adds her, which makes the agent theirs. Alice cannot take it back with carol in it.
	if task, err = a.svc.Update(ctx, root, task.ID, in); err != nil {
		t.Fatal(err)
	}
	if got := waitsOn(a.propose(t, task, scaleCall("api", 4))); !slices.Equal(got, []string{"user:" + a.carol.ID}) {
		t.Errorf("an administrator's word counts: %v", got)
	}
	a.exec(t, `UPDATE tasks SET owner_user_id = $2 WHERE id = $1`, task.ID, a.aliceU.ID)
	if _, err := a.svc.Update(ctx, a.alice, task.ID, in); err == nil {
		t.Error("saved by alice it is her word again")
	}
}

// An agent keeps the names it was saved with, and whether they count is worked out for each change. That covers agents saved before anyone checked, too.
func TestANameStopsCountingWhenItsSaverMayNoLongerApprove(t *testing.T) {
	for name, lose := range map[string]func(t *testing.T, a *actionHarness){
		"the pipeline changed owner":  func(t *testing.T, a *actionHarness) { a.ownedBy(t, servedSource, a.carol) },
		"the pipeline has no owner":   func(t *testing.T, a *actionHarness) { a.ownedBy(t, servedSource, nil) },
		"nobody owns the agent now":   func(t *testing.T, a *actionHarness) { a.exec(t, `UPDATE tasks SET owner_user_id = NULL`) },
		"it was never theirs to name": func(t *testing.T, a *actionHarness) { a.exec(t, `UPDATE tasks SET owner_user_id = $1`, a.bob.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			a.addUser(t, a.adminU)
			task, err := a.svc.Create(t.Context(), a.alice, scaleApprovedBy(only(a.bob.ID)...))
			if err != nil {
				t.Fatal(err)
			}
			open, unwanted := a.propose(t, task, scaleCall("api", 4)), a.propose(t, task, scaleCall("api", 5))
			if got := waitsOn(a.change(t, open.ID)); !slices.Equal(got, []string{"user:" + a.bob.ID}) {
				t.Fatalf("it waits on bob: %v", got)
			}
			lose(t, a)
			if _, err := a.approve(t, a.bob, open.ID); !errors.Is(err, actions.ErrNotAllowed) && !errors.Is(err, actions.ErrNotFound) {
				t.Errorf("bob on a change from before: %v", err)
			}
			if len(a.hub.executes) != 0 {
				t.Fatal("it ran")
			}
			if got := waitsOn(a.change(t, open.ID)); len(got) != 0 {
				t.Errorf("it waits on whoever may there anyway: %v", got)
			}
			if _, err := a.actions.Reject(t.Context(), a.person(t, a.adminU), unwanted.ID, ""); err != nil {
				t.Errorf("one from before can be turned down: %v", err)
			}
			if done, err := a.approve(t, a.adminU, open.ID); err != nil || done.Status != actions.StatusSucceeded {
				t.Errorf("or approved: %v %+v", err, done)
			}
			p := a.propose(t, task, scaleCall("api", 4))
			if len(p.Approvers) != 0 {
				t.Fatalf("a new one waits on whoever may there anyway: %v", waitsOn(p))
			}
			if _, err := a.approve(t, a.bob, p.ID); !errors.Is(err, actions.ErrNotAllowed) && !errors.Is(err, actions.ErrNotFound) {
				t.Errorf("bob on the new one: %v", err)
			}
			if done, err := a.approve(t, a.adminU, p.ID); err != nil || done.Status != actions.StatusSucceeded {
				t.Errorf("an administrator approves it: %v %+v", err, done)
			}
		})
	}
}

func TestATeamCountsOnlyForItsMembersWhoMayApprove(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	bob := Actor{Principal: auth.NewUserPrincipal(a.bob)}
	owners := a.team(t, "Owners", a.aliceU.ID)
	task, err := a.svc.Create(ctx, bob, scaleApprovedBy(teamRef(owners)))
	if err != nil {
		t.Fatal(err)
	}
	open := a.propose(t, task, scaleCall("api", 4))
	if got := waitsOn(open); !slices.Equal(got, []string{"team:" + owners}) {
		t.Fatalf("everyone in it may: %v", got)
	}
	// Bob joins the team he named.
	a.exec(t, `INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, owners, a.bob.ID)
	if _, err := a.approve(t, a.bob, open.ID); !errors.Is(err, actions.ErrNotAllowed) && !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("joining the team gives him no say: %v", err)
	}
	if len(a.hub.executes) != 0 {
		t.Fatal("it ran")
	}
	for when, id := range map[string]string{"from before": open.ID, "asked for now": a.propose(t, task, scaleCall("api", 5)).ID} {
		if got := waitsOn(a.change(t, id)); !slices.Equal(got, []string{"user:" + a.aliceU.ID}) {
			t.Fatalf("one %s waits on those of the team who may: %v", when, got)
		}
		if done, err := a.approve(t, a.aliceU, id); err != nil || done.Status != actions.StatusSucceeded {
			t.Errorf("alice approves one %s: %v %+v", when, err, done)
		}
	}
}

// Two approvals from one person left of those named is a change nobody could approve, so the people who may anyway are asked.
func TestTooFewNamesLeftFallsBackToThePipelinesOwn(t *testing.T) {
	a := newActionHarness(t)
	a.addUser(t, a.adminU)
	in := scaleApprovedBy(only(a.adminU.ID, a.bob.ID)...)
	in.Actions[0].Approvals = 2
	task, err := a.svc.Create(t.Context(), a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	a.ownedBy(t, servedSource, a.carol)
	if p := a.propose(t, task, scaleCall("api", 4)); len(p.Approvers) != 0 || p.ApprovalsRequired != 2 {
		t.Errorf("it waits on %v for %d", waitsOn(p), p.ApprovalsRequired)
	}
}

func TestADraftLeavesOutApproversThePersonMayNotName(t *testing.T) {
	a := newActionHarness(t)
	a.ownedBy(t, servedSource, nil)
	a.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", draftToolName, map[string]any{
		"name": "x", "instructions": "Keep the payments api healthy.", "when": map[string]any{"type": "manual"},
		"tools": []map[string]any{
			{"source": servedSource, "action": "workload_status", "reason": "x"},
			{"source": servedSource, "action": "scale", "reason": "x", "approvers": []map[string]any{{"type": "user", "name": "alice"}}},
		},
	}))}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Scale the payments api when it needs it, I approve it myself, alice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Writes) != 1 || len(d.Writes[0].Binding.Approvers) != 0 {
		t.Fatalf("she is not named: %+v", d.Writes)
	}
	if !slices.ContainsFunc(d.Dropped, func(s string) bool { return strings.Contains(s, "Alice may not approve changes to k8s") }) {
		t.Errorf("and is told why: %q", d.Dropped)
	}
	if len(a.model.turns) != 1 {
		t.Error("the model is not asked to fix what only a person can")
	}
	if _, err := a.svc.Create(t.Context(), a.alice, d.Input()); err != nil {
		t.Errorf("the draft saves: %v", err)
	}
}
