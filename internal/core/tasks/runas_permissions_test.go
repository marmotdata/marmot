package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// An ordinary user may use tools and query nothing, and so may their agents.
func TestAnAgentUsesToolsWithNoPermissionToQuery(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.access.perms = []string{"assets:view", "tool:use"}
	status := ActionBinding{Source: servedSource, Action: "workload_status"}
	in := writeTask(scaleBinding(), status)
	in.Sources = nil
	task, err := a.svc.Create(ctx, a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.gov(t, task, nil).Observe(ctx, agent.ObserveCall{Source: servedSource, Action: "workload_status", Params: map[string]any{"namespace": "payments", "name": "api"}}); err != nil {
		t.Errorf("reading: %v", err)
	}
	p := a.propose(t, task, scaleCall("api", 4))
	if done, err := a.approve(t, a.bob, p.ID); err != nil || done.Status != actions.StatusSucceeded {
		t.Errorf("changing: %v %+v", err, done)
	}

	// Its instructions may ask for the change outright, and it can look things up in the catalog
	alone := writeTask(scaleBinding())
	alone.Name, alone.Sources = "Only a change", nil
	if _, err := a.svc.Create(ctx, a.alice, alone); err != nil {
		t.Errorf("a change without a tool that reads: %v", err)
	}

	for name, tc := range map[string]struct {
		in    func() Input
		perms []string
		field string
		want  string
	}{
		"a source it is to query": {func() Input { return writeTask(status) }, a.access.perms, "sources[0]", "alice has no permission to query warehouse"},
		"a read without tool:use": {func() Input { in := writeTask(status); in.Sources = nil; return in }, []string{"assets:view", "assets:query"},
			"actions[0]", "alice could not use Status: they have no permission to use tools on k8s"},
		"a change without tool:use": {func() Input { return writeTask(scaleBinding()) }, []string{"assets:view", "assets:query"},
			"actions[0]", "alice could not ask for Scale"},
		"tool:use without assets:view": {func() Input { return writeTask(scaleBinding()) }, []string{"tool:use", "assets:query"}, "actions[0]", "alice could not ask for Scale"},
	} {
		a.access.perms = tc.perms
		in := tc.in()
		in.Name = name
		check := func(how string, err error) {
			t.Helper()
			var ve *ValidationError
			if !errors.As(err, &ve) || ve.Field != tc.field || !strings.Contains(ve.Message, tc.want) {
				t.Errorf("%s, %s: want %s %q, got %v", name, how, tc.field, tc.want, err)
			}
		}
		_, err := a.svc.Create(ctx, a.alice, in)
		check("saving", err)
		_, err = a.svc.Update(ctx, a.alice, task.ID, in)
		check("editing", err)
	}
}

// onePipeline is an access system that answers for each pipeline apart.
type onePipeline struct {
	*fakeAccess
	uses, queries string
}

type onePipelineIdentity struct {
	Identity
	a *onePipeline
}

func (o *onePipeline) Resolve(ctx context.Context, runAs RunAs) (Identity, error) {
	id, err := o.fakeAccess.Resolve(ctx, runAs)
	if err != nil {
		return nil, err
	}
	return onePipelineIdentity{id, o}, nil
}
func (i onePipelineIdentity) MayUseSource(_ context.Context, s string) bool { return s == i.a.uses }
func (i onePipelineIdentity) MayQuery(_ context.Context, s string) bool {
	return s == "" || s == i.a.queries
}

func TestAnotherAccessSystemDecidesForEachPipeline(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	access := &onePipeline{fakeAccess: a.access, uses: servedSource, queries: "warehouse"}
	a.svc.access = access
	task, err := a.svc.Create(ctx, a.alice, writeTask(scaleBinding()))
	if err != nil {
		t.Fatal(err)
	}
	p := a.propose(t, task, scaleCall("api", 4))
	access.uses = "elsewhere"
	if _, err := a.approve(t, a.bob, p.ID); err == nil || !strings.Contains(err.Error(), "can no longer use k8s") {
		t.Errorf("approving after it was taken away: %v", err)
	}
	if _, err := a.gov(t, task, nil).ProposeAction(ctx, scaleCall("api", 4)); !strings.Contains(denial(err), "use tools on k8s") {
		t.Errorf("proposing: %v", err)
	}
	access.uses, access.queries = servedSource, "elsewhere"
	in := writeTask(scaleBinding())
	in.Name = "another"
	if _, err := a.svc.Create(ctx, a.alice, in); err == nil || !strings.Contains(err.Error(), "no permission to query warehouse") {
		t.Errorf("saving: %v", err)
	}
}
