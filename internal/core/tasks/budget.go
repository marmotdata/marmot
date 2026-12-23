package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What a task's runs spend, from the ledger of model calls. A task that has spent its budget rests: until the month ends or the budget is raised nothing starts it, so its owner hears of it once and no run fails for it.

// Month is what the runs of a task used in a calendar month, in UTC.
type Month struct {
	// Month is such as 2026-12.
	Month string `json:"month"`
	modelusage.Total
	// OverUntil is when it may run again now that its budget is spent, and left out while it is not. Raising the budget lets it run at once.
	OverUntil *time.Time `json:"over_until,omitempty"`
	// Models tells the use apart by the part of the work and the model.
	Models []modelusage.ModelTotal `json:"models"`
} // @name TaskMonth

// ThisMonth is what t used so far this month and until when it rests, now that its budget is spent.
func (s *Service) ThisMonth(ctx context.Context, t *Task) (Month, error) {
	start := monthStart(s.now())
	total, err := s.usage.Total(ctx, modelusage.Filter{TaskID: t.ID, Month: start})
	if err != nil {
		return Month{}, err
	}
	out := Month{Month: start.Format("2006-01"), Total: total}
	if t.MonthlyBudgetUSD != nil && total.CostUSD != nil && *total.CostUSD >= *t.MonthlyBudgetUSD {
		until := start.AddDate(0, 1, 0)
		out.OverUntil = &until
	}
	if t.resting(s.now()) {
		out.OverUntil = t.LimitReachedUntil
	}
	return out, nil
}

// resting reports whether the task starts no runs because its budget is spent.
func (t *Task) resting(now time.Time) bool {
	return t.LimitReachedUntil != nil && now.Before(*t.LimitReachedUntil)
}

// spendsOtherwise reports whether t may spend something else than it could as o, so that whether it rests has to be worked out anew. A lower limit covers no more than the one it rests at.
func (t *Task) spendsOtherwise(o *Task, now time.Time) bool {
	if !t.sameModels(o) || t.MonthlyBudgetUSD == nil || o.MonthlyBudgetUSD == nil {
		return !t.sameModels(o) || t.MonthlyBudgetUSD != o.MonthlyBudgetUSD
	}
	return *t.MonthlyBudgetUSD > *o.MonthlyBudgetUSD || (*t.MonthlyBudgetUSD < *o.MonthlyBudgetUSD && !o.resting(now))
}

func (t *Task) sameModels(o *Task) bool {
	return t.ModelConnectionID == o.ModelConnectionID && t.PlanningModelConnectionID == o.PlanningModelConnectionID && t.FallbackModelConnectionID == o.FallbackModelConnectionID
}

// restIfSpent rests the task of a run that ended, when the run or what it cost showed that the budget is spent, and tells its owner. A run that began before the task was saved or before the month says nothing about what may be spent now, and nor does one refused while another call held part of the budget, which it gives back: the next one finds out. The run of a once task that had not asked a model anything yet waits for the rest to end, since it is the only one there will be.
func (s *Service) restIfSpent(ctx context.Context, runID string) {
	month := monthStart(s.now())
	until := month.AddDate(0, 1, 0)
	var id string
	err := s.store.db.QueryRow(ctx, `
		WITH rested AS (UPDATE tasks t SET limit_reached_until = $2 FROM task_runs r
		WHERE r.id = $1 AND t.id = r.task_id AND t.monthly_budget_usd IS NOT NULL AND t.limit_reached_until IS DISTINCT FROM $2
		  AND ((r.error_code = $4 AND r.started_at >= t.updated_at AND r.started_at >= $3
		      AND NOT EXISTS (SELECT 1 FROM model_usage h WHERE h.task_id = t.id AND h.reserved_usd > 0 AND h.reserved_until > NOW()))
		    OR (SELECT SUM(u.cost_usd) FROM model_usage u WHERE u.task_id = t.id AND u.calls > 0 AND u.month = $5) >= t.monthly_budget_usd)
		RETURNING t.id),
		waits AS (UPDATE task_runs r SET status = 'pending', error_code = '', error = '', finished_at = NULL, started_at = NULL, heartbeat_at = NULL, claimed_by = ''
			WHERE r.id = $1 AND r.triggered_by = 'once' AND r.error_code = $4 AND EXISTS (SELECT 1 FROM rested)
			  AND NOT EXISTS (SELECT 1 FROM model_usage u WHERE u.run_id = r.id AND u.calls > 0)
			RETURNING r.id),
		unsaid AS (DELETE FROM task_run_steps s USING waits WHERE s.run_id = waits.id)
		SELECT id::text FROM rested`, runID, until, month, agent.CodeBudgetReached, modelusage.Month(month)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		log.Warn().Err(err).Str("run_id", runID).Msg("Finding out whether an agent has reached its monthly limit failed")
		return
	}
	t, err := s.taskWithBindings(ctx, id)
	if err != nil {
		log.Warn().Err(err).Str("task_id", id).Msg("Reading an agent that reached its monthly limit to tell its owner failed")
		return
	}
	s.needsYou(ctx, t, truncate(t.Name, maxTitleName)+" is paused: monthly limit reached",
		fmt.Sprintf("Its limit is $%.2f a month. It runs again from %s (UTC), or as soon as you raise the limit.", *t.MonthlyBudgetUSD, until.Format("2 January")),
		map[string]any{"task_id": t.ID, "reason": "monthly_limit", "link": TaskPath(t.ID) + "/edit?limit"})
}

// withMonth adds what t used this month, by model.
func (s *Service) withMonth(ctx context.Context, t *Task) error {
	m, err := s.ThisMonth(ctx, t)
	if err != nil {
		return err
	}
	if m.Models, err = s.usage.Models(ctx, modelusage.Filter{TaskID: t.ID, Month: monthStart(s.now())}); err != nil {
		return err
	}
	t.Month = &m
	return nil
}

// checkBudget refuses a run of a task that has spent its budget or rests. One that has less left than a call may cost, which nobody knows yet, starts, and the gate ends it.
func (s *Service) checkBudget(ctx context.Context, t *Task) error {
	if t.MonthlyBudgetUSD == nil {
		return nil
	}
	m, err := s.ThisMonth(ctx, t)
	if err != nil || m.OverUntil == nil {
		return err
	}
	spent := 0.0
	if m.CostUSD != nil {
		spent = *m.CostUSD
	}
	cents := func(usd float64) int64 { return int64(usd*100 + 0.5) }
	return &limitspkg.ErrLimitExceeded{
		Resource: limitspkg.Resource("task_budget_per_month"), Current: cents(spent), Limit: cents(*t.MonthlyBudgetUSD),
		Message: fmt.Sprintf("This run did not start, because the agent has reached its monthly limit of $%.2f. It can run again from %s (UTC), or as soon as its limit is raised.",
			*t.MonthlyBudgetUSD, m.OverUntil.Format("2 January 2006")),
	}
}

// costOf is what a run's model calls cost by the prices each was made at, nil when it made none or any had no price: part of a cost would pass for all of it.
func (s *Service) costOf(ctx context.Context, runID string) *float64 {
	total, err := s.usage.Total(ctx, modelusage.Filter{RunID: runID})
	if err != nil {
		log.Warn().Err(err).Str("run_id", runID).Msg("Reading what a run cost failed")
		return nil
	}
	if total.CostStatus == modelusage.StatusUnknown {
		return nil
	}
	return total.CostUSD
}

// slotRemoved is why a task is paused that names a model which is gone, "" when err is about anything else, such as a default that was removed during the run.
func slotRemoved(t *Task, err error) string {
	var slot *modelconn.SlotError
	switch {
	case !errors.As(err, &slot):
		return ""
	case slot.Slot == modelconn.SlotRun && t.ModelConnectionID == "", slot.Slot == modelconn.SlotPlanning && t.PlanningModelConnectionID == "":
		return ""
	case slot.Slot == modelconn.SlotPlanning:
		return "The model that decides on its changes was removed. Choose another, then resume."
	case slot.Slot == modelconn.SlotFallback:
		return "Its fallback model was removed. Choose another, then resume."
	}
	return msgModelRemoved
}
