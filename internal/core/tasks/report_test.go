package tasks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/core/user"
)

const (
	reportOwner = "6f1c1c1e-0000-4000-8000-000000000001"
	reportTeam  = "6f1c1c1e-0000-4000-8000-0000000000aa"
)

// newReport is a reporter on an instance with alice, who owns the task, bob, who may only see tasks, and carol, who may read every result.
func newReport() (*NotificationReporter, *fakeNotifier, map[string]*user.User) {
	people := map[string]*user.User{
		reportOwner: person(reportOwner, [2]string{"tasks", "view"}),
		bobID:       person(bobID, [2]string{"tasks", "view"}),
		"carol":     person("carol", [2]string{"tasks", "read"}),
		"dave":      person("dave"),
	}
	sent := &fakeNotifier{}
	return NewNotificationReporter(NewFlatAccess(&fakeUsers{byID: people}, nil, isSystem), sent), sent, people
}

func reportedRun(status string) (*Task, *Run) {
	runAs := RunAs{Type: RunAsUser, ID: reportOwner}
	t := &Task{ID: "t1", Name: "Orders", Enabled: true, Owner: userOwner(reportOwner), RunAs: runAs}
	r := &Run{ID: "r1", TaskID: "t1", Status: status, RunAs: runAs}
	if status == StatusSucceeded {
		r.Outcome = agent.OutcomeCompleted
		r.Result = &agent.Result{Outcome: r.Outcome, Summary: "canary: 1,284 orders.", Template: "canary: 1,284 orders."}
	} else {
		r.Error = "The step limit was reached."
	}
	return t, r
}

func to(kind, id string) *ReportsTo { return &ReportsTo{Type: kind, ID: id} }

func TestOnlyThoseWhoMayReadAResultAreToldWhatItSays(t *testing.T) {
	for name, c := range map[string]struct {
		to    *ReportsTo
		want  notification.Recipient
		reads bool
	}{
		"its owner":                        {nil, notification.Recipient{Type: "user", ID: reportOwner}, true},
		"someone who may only see tasks":   {to(ApproverUser, bobID), notification.Recipient{Type: "user", ID: bobID}, false},
		"someone with no access to tasks":  {to(ApproverUser, "dave"), notification.Recipient{Type: "user", ID: "dave"}, false},
		"someone who may read any result":  {to(ApproverUser, "carol"), notification.Recipient{Type: "user", ID: "carol"}, true},
		"a team, whatever its members may": {to(ApproverTeam, reportTeam), notification.Recipient{Type: "team", ID: reportTeam}, false},
	} {
		n, sent, _ := newReport()
		task, run := reportedRun(StatusSucceeded)
		task.ReportsTo = c.to
		n.RunFinished(t.Context(), task, run)
		if len(sent.sent) != 1 || !slices.Equal(sent.sent[0].Recipients, []notification.Recipient{c.want}) {
			t.Errorf("%s: sent %+v", name, sent.sent)
			continue
		}
		got := sent.sent[0]
		if reads := strings.Contains(got.Message, "canary"); reads != c.reads {
			t.Errorf("%s: message %q", name, got.Message)
		}
		if got.Type != notification.TypeAgentResult || got.Title != "Orders has a new result" || got.Message == "" || got.Data["link"] != "/agents/t1/runs/r1" {
			t.Errorf("%s: %+v", name, got)
		}
		for k, v := range got.Data {
			if s, ok := v.(string); ok && strings.Contains(s, "canary") {
				t.Errorf("%s: %s carries the result", name, k)
			}
		}
	}
}

// A task saved to run as someone else reads nothing out of an older run to its new owner.
func TestARunIsReportedByTheAccessItHad(t *testing.T) {
	n, sent, _ := newReport()
	task, run := reportedRun(StatusSucceeded)
	task.Owner, task.RunAs.ID = userOwner(bobID), bobID
	n.RunFinished(t.Context(), task, run)
	if len(sent.sent) != 1 || sent.sent[0].Recipients[0].ID != bobID || strings.Contains(sent.sent[0].Message, "canary") {
		t.Errorf("sent %+v", sent.sent)
	}
}

func TestAFailedRunIsReportedToTheOwnerToo(t *testing.T) {
	n, sent, _ := newReport()
	task, run := reportedRun(StatusFailed)
	task.ReportsTo = to(ApproverTeam, reportTeam)
	task.Enabled, task.DisabledReason = false, "Its model was removed."
	n.RunFinished(t.Context(), task, run)
	if len(sent.sent) != 2 {
		t.Fatalf("sent %+v", sent.sent)
	}
	team, owner := sent.sent[0], sent.sent[1]
	if team.Recipients[0].Type != "team" || strings.Contains(team.Message, "step limit") || strings.Contains(team.Message, "model") {
		t.Errorf("the team: %+v", team)
	}
	if owner.Recipients[0].ID != reportOwner || owner.Title != "Orders failed" || owner.Message != "The step limit was reached. The agent is paused: Its model was removed." {
		t.Errorf("the owner: %+v", owner)
	}

	n, sent, _ = newReport()
	task.ReportsTo = to(ApproverUser, reportOwner)
	n.RunFinished(t.Context(), task, run)
	if len(sent.sent) != 1 {
		t.Errorf("an owner it reports to is told twice: %+v", sent.sent)
	}

	n, sent, _ = newReport()
	task.ReportsTo = to(ApproverUser, "dave")
	n.RunFinished(t.Context(), task, run)
	if len(sent.sent) != 2 || strings.Contains(sent.sent[0].Message, "step limit") {
		t.Errorf("someone who may not see tasks: %+v", sent.sent)
	}
}

func TestNobodyIsToldOfWhatIsNotNews(t *testing.T) {
	n, sent, people := newReport()
	task, run := reportedRun(StatusFailed)
	run.Status = StatusCancelled
	n.RunFinished(t.Context(), task, run)
	run.Status = StatusFailed
	people[reportOwner].Active = false
	n.RunFinished(t.Context(), task, run)
	delete(people, reportOwner)
	n.RunFinished(t.Context(), task, run)
	task.Owner = nil
	n.RunFinished(t.Context(), task, run)
	n.NeedsYou(t.Context(), task, "Task events held", "Many.", nil)
	if len(sent.sent) != 0 {
		t.Errorf("sent %+v", sent.sent)
	}
}

func TestADecisionIsAskedOfTheOwnerAndThenOfWhoItReportsTo(t *testing.T) {
	n, sent, _ := newReport()
	task, _ := reportedRun(StatusSucceeded)
	task.ReportsTo = to(ApproverTeam, reportTeam)
	n.NeedsYou(t.Context(), task, "Task events held", "Many.", map[string]any{"link": "/agents/t1"})
	task.Owner = nil
	n.NeedsYou(t.Context(), task, "Task events held", "Many.", map[string]any{"link": "/agents/t1"})
	if len(sent.sent) != 2 || sent.sent[0].Recipients[0].ID != reportOwner || sent.sent[1].Recipients[0].ID != reportTeam {
		t.Fatalf("sent %+v", sent.sent)
	}
	if sent.sent[0].Type != notification.TypeSystem || sent.sent[0].Data["link"] != "/agents/t1" {
		t.Errorf("sent %+v", sent.sent[0])
	}
}

type brokenAccess struct{ Access }

func (brokenAccess) Resolve(context.Context, RunAs) (Identity, error) {
	return nil, errors.New("the database is down")
}

func (brokenAccess) MayRead(_ context.Context, p auth.Principal, _ *Task) bool { return true }

func TestAReportWithoutKnowingWhoReadsItSaysNothingOfTheResult(t *testing.T) {
	sent := &fakeNotifier{}
	task, run := reportedRun(StatusSucceeded)
	NewNotificationReporter(brokenAccess{}, sent).RunFinished(t.Context(), task, run)
	if len(sent.sent) != 1 || strings.Contains(sent.sent[0].Message, "canary") {
		t.Errorf("sent %+v", sent.sent)
	}
}

func TestARunALimitOnAllAgentsStoppedIsNotReportedAsTheAgentsFailure(t *testing.T) {
	n, sent, _ := newReport()
	task, run := reportedRun(StatusFailed)
	run.ErrorCode, run.Error = CodeLimitExceeded, "This run did not start. "+monthUsedUp(run.CreatedAt)
	n.RunFinished(t.Context(), task, run)
	if len(sent.sent) != 1 || sent.sent[0].Title != "Orders was stopped by a limit on all agents" || !strings.Contains(sent.sent[0].Message, "agents.tokens_per_month") {
		t.Errorf("sent %+v", sent.sent)
	}
}
