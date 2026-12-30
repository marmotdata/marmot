package tasks

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// Overview is what is happening with one person's tasks right now: the runs in progress, what runs next and how much of the instance's limits is used. It is what the Tasks page shows beside the answers, so it carries only what someone acts on.
type Overview struct {
	// Waiting is the changes that wait for the caller's approval: those they may approve now, oldest first, and then those on hold. Empty for a caller who may not approve.
	Waiting []OverviewWaiting `json:"waiting"`
	// WaitingTotal is how many wait for the caller's approval and could be approved now, which may be more than are listed.
	WaitingTotal int            `json:"waiting_total"`
	Running      []OverviewRun  `json:"running"`
	Upcoming     []OverviewNext `json:"upcoming"`
	Usage        PlanUsage      `json:"usage"`
} // @name TaskOverview

// OverviewWaiting is a proposal waiting for the caller's approval.
type OverviewWaiting struct {
	ID       string `json:"id"`
	TaskID   string `json:"task_id"`
	TaskName string `json:"task_name"`
	Summary  string `json:"summary"`
	Target   string `json:"target"`
	Source   string `json:"source"`
	Action   string `json:"action"`
	// ToolTitle is what the plugin calls the tool, empty where that was not kept.
	ToolTitle         string    `json:"tool_title,omitempty"`
	Risk              int       `json:"risk"`
	Status            string    `json:"status"`
	Approvals         int       `json:"approvals"`
	ApprovalsRequired int       `json:"approvals_required"`
	CreatedAt         time.Time `json:"created_at"`
	ExpiresAt         time.Time `json:"expires_at"`
	// UndoOf is the change this one would undo. A person asked for that and not the agent, whose change it undoes.
	UndoOf string `json:"undo_of,omitempty"`
	// UndoAskedBy is the name of whoever asked for the undo, empty once they are gone.
	UndoAskedBy string `json:"undo_asked_by,omitempty"`
	// CanApprove is false while nobody can approve it, such as while its task is paused.
	CanApprove bool `json:"can_approve"`
} // @name TaskOverviewWaiting

// OverviewRun is a run that has not finished.
type OverviewRun struct {
	ID        string     `json:"id"`
	TaskID    string     `json:"task_id"`
	TaskName  string     `json:"task_name"`
	Status    string     `json:"status"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	// Step is what the agent last did, such as "Ran query q1 on shop: 5 row(s)". Steps can quote data, so it is only filled in for callers who may read results.
	Step string `json:"step,omitempty"`
} // @name TaskOverviewRun

// OverviewNext is a task that will run without anyone asking: on its schedule (NextRunAt) or when catalog events or alerts arrive (no time).
type OverviewNext struct {
	TaskID    string     `json:"task_id"`
	TaskName  string     `json:"task_name"`
	NextRunAt *time.Time `json:"next_run_at,omitempty"`
	Trigger   Trigger    `json:"trigger"`
	// Acts is true when the run may propose changes.
	Acts bool `json:"acts"`
} // @name TaskOverviewNext

// PlanUsage is the instance's use of its limits on tasks. A zero limit means there is none.
type PlanUsage struct {
	RunsToday       int64     `json:"runs_today"`
	RunsPerDay      int64     `json:"runs_per_day"`
	TokensThisMonth int64     `json:"tokens_this_month"`
	TokensPerMonth  int64     `json:"tokens_per_month"`
	MonthResetsAt   time.Time `json:"month_resets_at"`
} // @name TaskLimitUsage

// How much an overview lists: it is a glance, and the full lists are a click away.
const (
	overviewRunning  = 10
	overviewUpcoming = 6
	overviewWaiting  = 10
	upcomingWindow   = 7 * 24 * time.Hour
)

// Overview returns what is happening with the tasks owner owns. Usage is the instance's, since the caps are. Each running run whose results viewer may read carries its last step. approver, set for a caller who may approve, fills Waiting with the changes of any task that wait for them: approving is not limited to one's own.
func (s *Service) Overview(ctx context.Context, owner *Owner, viewer auth.Principal, approver auth.Principal) (*Overview, error) {
	now := s.now().UTC()
	out := &Overview{Waiting: []OverviewWaiting{}, Running: []OverviewRun{}, Upcoming: []OverviewNext{}}
	if approver != nil && s.actions != nil {
		waiting, total, err := s.waitingFor(ctx, approver)
		if err != nil {
			return nil, err
		}
		out.Waiting, out.WaitingTotal = waiting, total
	}
	if owner != nil {
		var err error
		if out.Running, err = s.activeRuns(ctx, owner, viewer); err != nil {
			return nil, err
		}
		if out.Upcoming, err = s.store.upcoming(ctx, owner, now.Add(upcomingWindow), overviewUpcoming); err != nil {
			return nil, err
		}
	}
	runs, err := s.store.runsStartedSince(ctx, now.Add(-24*time.Hour), false)
	if err != nil {
		return nil, err
	}
	month := monthStart(now)
	tokens, err := s.store.tokensSince(ctx, month)
	if err != nil {
		return nil, err
	}
	out.Usage = PlanUsage{
		RunsToday: runs, RunsPerDay: s.cfg.Plan.RunsPerDay,
		TokensThisMonth: tokens, TokensPerMonth: s.cfg.Plan.TokensPerMonth,
		MonthResetsAt: month.AddDate(0, 1, 0),
	}
	return out, nil
}

// waitingFor lists what agents asked for that approver may approve now, oldest first, and then what is on hold for as far as there is room: that must not crowd out what they can act on.
func (s *Service) waitingFor(ctx context.Context, approver auth.Principal) ([]OverviewWaiting, int, error) {
	out, ready := []OverviewWaiting{}, 0
	for _, f := range []actions.Filter{{Ready: true, Agents: true, Limit: 100}, {Waiting: true, Agents: true, Limit: 100}} {
		list, total, err := s.actions.List(ctx, approver, f)
		if err != nil {
			return nil, 0, err
		}
		if f.Ready {
			ready = total
		}
		for i := len(list) - 1; i >= 0 && len(out) < overviewWaiting; i-- {
			p := list[i]
			if slices.ContainsFunc(out, func(w OverviewWaiting) bool { return w.ID == p.ID }) {
				continue
			}
			out = append(out, OverviewWaiting{
				ID: p.ID, TaskID: p.TaskID, TaskName: p.TaskName, Summary: p.Summary, Target: p.Target,
				Source: p.Source, Action: p.Action, ToolTitle: p.ToolTitle, Risk: p.Risk, Status: p.Status,
				Approvals: len(p.Approvals), ApprovalsRequired: p.ApprovalsRequired,
				CreatedAt: p.ProposedAt, ExpiresAt: p.ExpiresAt, UndoOf: p.UndoOf, UndoAskedBy: p.UndoAskedBy, CanApprove: p.CanApprove,
			})
		}
		if len(out) >= overviewWaiting {
			break
		}
	}
	return out, ready, nil
}

// activeRuns lists the owner's runs that have not finished, with what each last did where viewer may read it.
func (s *Service) activeRuns(ctx context.Context, owner *Owner, viewer auth.Principal) ([]OverviewRun, error) {
	runs, tasks, err := s.store.activeRuns(ctx, owner, overviewRunning)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		if !s.access.MayRead(ctx, viewer, tasks[i]) {
			runs[i].Step = ""
		}
	}
	return runs, nil
}

// activeRuns returns each run with who may read it, as a task holding only its id, its owner and who the run acts as.
func (s *store) activeRuns(ctx context.Context, owner *Owner, limit int) ([]OverviewRun, []*Task, error) {
	rows, err := s.db.Query(ctx, `
		SELECT r.id, r.task_id, t.name, r.status, r.started_at,
			COALESCE((SELECT s.summary FROM task_run_steps s
				WHERE s.run_id = r.id AND s.kind = 'tool' ORDER BY s.seq DESC LIMIT 1), ''),
			`+ownerColumns+`, t.run_as_type, t.run_as_id, r.run_as_type, r.run_as_id
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.status IN ('pending', 'running') AND `+ownerCond(1)+`
		ORDER BY r.created_at, r.id
		LIMIT $4`, owner.Type, owner.ID, owner.Subject, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("listing active runs: %w", err)
	}
	defer rows.Close()
	out := []OverviewRun{}
	var tasks []*Task
	for rows.Next() {
		var (
			r   OverviewRun
			t   Task
			ran RunAs
			own TaskOwner
			oid *string
		)
		if err := rows.Scan(&r.ID, &r.TaskID, &r.TaskName, &r.Status, &r.StartedAt, &r.Step,
			&own.Type, &oid, &own.Name, &t.RunAs.Type, &t.RunAs.ID, &ran.Type, &ran.ID); err != nil {
			return nil, nil, fmt.Errorf("reading active run: %w", err)
		}
		utc(r.StartedAt)
		if r.Status == StatusPending {
			r.StartedAt = nil
		}
		t.ID, t.Owner = r.TaskID, scannedOwner(own.Type, oid, own.Name)
		out, tasks = append(out, r), append(tasks, asRun(&t, ran))
	}
	return out, tasks, rows.Err()
}

// upcoming lists tasks that are not paused and run on their own before until, soonest first, then the ones that wait for catalog events.
func (s *store) upcoming(ctx context.Context, owner *Owner, until time.Time, limit int) ([]OverviewNext, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+taskColumns+` FROM tasks t
		WHERE NOT `+pausedCond+` AND `+ownerCond(1)+`
			AND ((t.next_run_at IS NOT NULL AND t.next_run_at <= $4) OR t.trigger_type = 'event')
		ORDER BY t.next_run_at NULLS LAST, t.name, t.id
		LIMIT $5`, owner.Type, owner.ID, owner.Subject, until, limit)
	if err != nil {
		return nil, fmt.Errorf("listing upcoming tasks: %w", err)
	}
	defer rows.Close()
	out := []OverviewNext{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("reading upcoming task: %w", err)
		}
		out = append(out, OverviewNext{TaskID: t.ID, TaskName: t.Name, NextRunAt: t.NextRunAt, Trigger: t.Trigger})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	ids := make([]string, 0, len(out))
	for _, n := range out {
		ids = append(ids, n.TaskID)
	}
	bs, err := s.bindings(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Acts = reachOf(bs[out[i].TaskID]).Acts
	}
	return out, nil
}
