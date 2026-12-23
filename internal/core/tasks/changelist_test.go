package tasks

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
)

type queryCount struct{ n atomic.Int64 }

func (c *queryCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}
func (*queryCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The list is opened often and read again while it is open, so what it asks of the database must not go by how many changes wait.
func TestListingChangesAsksNoMoreForMoreOfThem(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	count := &queryCount{}
	conf := a.svc.store.db.Config().Copy()
	conf.ConnConfig.Tracer = count
	db, err := pgxpool.NewWithConfig(ctx, conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	a.svc.store.db = db
	a.rebuild(a.hub, fakeBox{})

	ask := func(from, to int) *Task {
		t.Helper()
		in := writeTask(scaleBinding())
		in.Name = fmt.Sprintf("agent %d", from)
		task, err := a.svc.Create(ctx, a.alice, in)
		if err != nil {
			t.Fatal(err)
		}
		for i := from; i < to; i++ {
			a.propose(t, task, scaleCall(fmt.Sprintf("api-%d", i), 4))
		}
		return task
	}
	who := a.signIn(t, a.aliceU)
	list := func(f actions.Filter) (shown, total int, asked int64) {
		t.Helper()
		before := count.n.Load()
		ps, total, err := a.actions.List(ctx, auth.NewUserPrincipal(a.aliceU), f)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, p := range ps {
			ids = append(ids, p.ID)
			if f.Ready && !p.CanApprove {
				t.Errorf("%s cannot be approved now", p.ID)
			}
		}
		if _, err := a.actions.Can(ctx, who, ids...); err != nil {
			t.Fatal(err)
		}
		return len(ps), total, count.n.Load() - before
	}
	ready, every := actions.Filter{Ready: true, Limit: 100}, actions.Filter{Limit: 100}

	first := ask(0, 2)
	_, _, few := list(ready)
	_, _, fewAll := list(every)
	held := ask(10, 14)
	ask(20, 24)
	if n, total, asked := list(ready); n != 10 || total != 10 || asked != few {
		t.Errorf("%d of %d changes with %d queries, and 2 took %d", n, total, asked, few)
	}
	if _, _, asked := list(every); asked != fewAll {
		t.Errorf("every change took %d queries, and 2 took %d", asked, fewAll)
	}

	if _, err := a.svc.Pause(ctx, a.alice, held.ID); err != nil {
		t.Fatal(err)
	}
	if n, total, _ := list(actions.Filter{Ready: true, Limit: 4}); n != 4 || total != 6 {
		t.Errorf("one of a paused agent is on hold, so 4 of 6 are shown: %d of %d", n, total)
	}
	if n, total, _ := list(actions.Filter{Ready: true, Limit: 4, Offset: 4}); n != 2 || total != 6 {
		t.Errorf("the page after it has the other 2: %d of %d", n, total)
	}
	if n, total, _ := list(actions.Filter{Waiting: true, Limit: 100}); n != 10 || total != 10 {
		t.Errorf("all of them still wait for her: %d of %d", n, total)
	}

	// Ten older ones on hold leave room for what she can approve
	if _, err := a.svc.Pause(ctx, a.alice, first.ID); err != nil {
		t.Fatal(err)
	}
	last := ask(30, 34)
	a.exec(t, `UPDATE task_action_proposals SET proposed_at = proposed_at - INTERVAL '1 hour' WHERE task_id = ANY($1)`, []string{first.ID, held.ID})
	a.exec(t, `UPDATE tasks SET enabled = false WHERE id <> ALL($1)`, []string{last.ID})
	reader := auth.NewUserPrincipal(a.aliceU)
	o, err := a.svc.Overview(ctx, OwnerOf(a.alice), reader, reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Waiting) != overviewWaiting {
		t.Fatalf("%d waiting", len(o.Waiting))
	}
	if o.WaitingTotal != 4 {
		t.Errorf("%d can be approved now, those on hold not among them", o.WaitingTotal)
	}
	for i, w := range o.Waiting {
		if w.CanApprove != (i < 4) {
			t.Errorf("number %d can be approved: %v", i, w.CanApprove)
		}
	}
}
