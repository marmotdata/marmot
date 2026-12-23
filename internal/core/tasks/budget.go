package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelusage"
)

// What a task's runs spend, from the ledger of model calls. Nothing about it is stored with the task, so a budget that is raised, and the start of a month, let it run again by themselves.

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

// ThisMonth is what t used so far this month and whether that is all of its budget.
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
	return out, nil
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

// checkBudget refuses a run of a task that has spent its budget. One that has less left than a call may cost starts, and the gate ends it.
func (s *Service) checkBudget(ctx context.Context, t *Task) error {
	if t.MonthlyBudgetUSD == nil {
		return nil
	}
	m, err := s.ThisMonth(ctx, t)
	if err != nil || m.OverUntil == nil {
		return err
	}
	cents := func(usd float64) int64 { return int64(usd*100 + 0.5) }
	return &limitspkg.ErrLimitExceeded{
		Resource: limitspkg.Resource("task_budget_per_month"), Current: cents(*m.CostUSD), Limit: cents(*t.MonthlyBudgetUSD),
		Message: fmt.Sprintf("This run did not start, because the agent has spent its budget of $%.2f for the month. It can run again from %s (UTC), or as soon as its budget is raised.",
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
