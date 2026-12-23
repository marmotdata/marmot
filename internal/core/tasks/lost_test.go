package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// The answer to a change was lost: the result says that it is not known, and which change to look at.
func TestAChangeWhoseAnswerWasLostIsNamedInTheResult(t *testing.T) {
	a := newActionHarness(t)
	m, in := a.tPoster(&tWordy{})
	a.svc.actions = losesTheAnswer{a.svc.actions}
	in.ModelConnectionID = tInsideID
	m.inside.Answer = llmtest.Script(append(tPost(), tHands("Nothing was posted."))...)
	r := a.tRun(t, in)
	var id string
	if err := a.svc.store.db.QueryRow(t.Context(), `SELECT id::text FROM task_action_proposals`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if r.Result == nil || !strings.HasPrefix(r.Result.Summary, "Marmot lost the answer to a change this run asked for. When the run ended, its record said: A change was made.\n\n") {
		t.Fatalf("%s %+v", r.Error, r.Result)
	}
	if u := r.Result.UnknownChanges; len(u) != 1 || u[0].ID != id || u[0].Source != servedSource {
		t.Errorf("%+v, not %s", u, id)
	}
}

// losesTheAnswer saves the change as the real service does, and then the database cannot be read, as it can be when the change is read back.
type losesTheAnswer struct{ Actions }

func (l losesTheAnswer) Propose(ctx context.Context, r actions.Request) (*actions.Outcome, error) {
	if _, err := l.Actions.Propose(ctx, r); err != nil {
		return nil, err
	}
	return nil, errors.New("reading the change: connection reset by peer")
}

func TestAChangeThatWaitsIsNotCalledRefused(t *testing.T) {
	a := newActionHarness(t)
	m := a.outsideDefault()
	a.svc.actions = losesTheAnswer{a.svc.actions}
	in := writeTask(scaleBinding())
	in.ModelConnectionID = tInsideID
	propose := tCalls(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "scale", "reason": "it is overloaded",
		"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "replicas": 3}}))
	m.inside.Answer = llmtest.Script(propose, tHands("I asked for more replicas."))
	r := a.tRun(t, in)
	var waiting int
	if err := a.svc.store.db.QueryRow(t.Context(), `SELECT count(*) FROM task_action_proposals WHERE status = 'pending'`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if r.Result == nil || waiting != 1 {
		t.Fatalf("this shows nothing: %d wait, %s %s", waiting, r.Status, r.Error)
	}
	if strings.Contains(r.Result.Summary, "nobody will be asked") || !strings.Contains(r.Result.Summary, "its record said: A change waits for approval.") {
		t.Errorf("%d change waits for approval, and the result says: %q", waiting, r.Result.Summary)
	}
}

// The change needs no approval and was made; only the answer to the run was lost. A summary that says so is true.
func TestT2R4AChangeThatWasMadeIsNotDenied(t *testing.T) {
	a := newActionHarness(t)
	m, in := a.tPoster(&tWordy{})
	a.svc.actions = losesTheAnswer{a.svc.actions}
	in.ModelConnectionID = tInsideID
	claim := tHands("I have posted the report.")
	m.inside.Answer = llmtest.Script(append(tPost(), claim, claim)...)
	r := a.tRun(t, in)
	var status string
	if err := a.svc.store.db.QueryRow(t.Context(), `SELECT string_agg(status, ',') FROM task_action_proposals`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if r.Result == nil || status != "succeeded" {
		t.Fatalf("this shows nothing: %s, %s %s", status, r.Status, r.Error)
	}
	if strings.Contains(r.Result.Summary, "changed nothing") {
		t.Errorf("the change is %s, and the result says: %q", status, r.Result.Summary)
	}
}

// cannotList fails before anything is asked for.
type cannotList struct{ Actions }

func (cannotList) List(context.Context, auth.Principal, actions.Filter) ([]*actions.Proposal, int, error) {
	return nil, 0, errors.New("connection reset by peer")
}

func TestAnErrorBeforeAChangeWasAskedForIsNoLostAnswer(t *testing.T) {
	a := newActionHarness(t)
	m, in := a.tPoster(&tWordy{})
	a.svc.actions = cannotList{a.svc.actions}
	in.ModelConnectionID = tInsideID
	m.inside.Answer = llmtest.Script(append(tPost(), tHands("Nothing was posted."))...)
	r := a.tRun(t, in)
	if r.Result == nil || strings.Contains(r.Result.Summary, "lost the answer") || len(r.Result.UnknownChanges) > 0 {
		t.Errorf("Marmot knows that it sent nothing: %q %+v", r.Error, r.Result)
	}
}
