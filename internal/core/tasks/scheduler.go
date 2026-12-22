package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
)

const schedulerInterval = 15 * time.Second

// startScheduler runs the instance-wide upkeep on one replica at a time: due tasks become runs, runs whose replica went away are failed and old runs are removed.
func (s *Service) startScheduler(ctx context.Context) {
	if s.store.db == nil {
		return
	}
	task := background.NewSingletonTask(background.SingletonConfig{
		Name:         "tasks-scheduler",
		DB:           s.store.db,
		Interval:     schedulerInterval,
		InitialDelay: 5 * time.Second,
		TaskFn:       s.tick,
	})
	s.scheduler = task
	task.Start(ctx)
}

func (s *Service) stopScheduler() {
	if s.scheduler != nil {
		s.scheduler.Stop()
	}
}

// tick is one round of upkeep.
func (s *Service) tick(ctx context.Context) error {
	now := s.now()
	var errs []error
	if n, err := s.store.enqueueDue(ctx, now); err != nil {
		errs = append(errs, err)
	} else if n > 0 {
		log.Debug().Int("runs", n).Msg("Queued scheduled task runs")
	}
	if err := s.failStale(ctx, now.Add(-staleAfter)); err != nil {
		errs = append(errs, err)
	}
	if s.mayAct {
		if err := s.expireProposals(ctx, now); err != nil {
			errs = append(errs, err)
		}
	}
	if err := s.reconcileMirror(ctx, now); err != nil {
		errs = append(errs, err)
	}
	if err := s.store.pruneDrafts(ctx, now); err != nil {
		errs = append(errs, err)
	}
	if days := s.cfg.RetentionDays; days > 0 {
		if _, err := s.store.deleteRunsBefore(ctx, now.AddDate(0, 0, -days)); err != nil {
			errs = append(errs, err)
		}
	}
	if err := s.store.pruneSignatures(ctx, now); err != nil {
		errs = append(errs, err)
	}
	if err := s.store.pruneEvents(ctx, now.Add(-eventRetention)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// eventRetention is how long a recorded event is kept: long enough for the repeat control's longest cooldown and the circuit breaker's day, with room to look back. Events a flood held stay until someone decides.
const eventRetention = 14 * 24 * time.Hour

func (s *store) pruneEvents(ctx context.Context, before time.Time) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM task_trigger_events e
		WHERE e.id IN (SELECT x.id FROM task_trigger_events x WHERE x.received_at < $1 LIMIT 5000)
		  AND NOT EXISTS (SELECT 1 FROM task_trigger_matches m WHERE m.event_id = e.id AND m.outcome = 'held')`, before)
	if err != nil {
		return fmt.Errorf("pruning task events: %w", err)
	}
	return nil
}

// failStale fails the runs whose replica stopped sending heartbeats. A run is never run twice: it may have made queries and spent tokens.
func (s *Service) failStale(ctx context.Context, before time.Time) error {
	ids, err := s.store.staleRuns(ctx, before)
	if err != nil {
		return err
	}
	for _, id := range ids {
		r, err := s.store.getRun(ctx, id, false)
		if err != nil {
			continue
		}
		f := finish{
			status: StatusFailed, code: CodeInterrupted,
			msg:         "The run stopped reporting progress, probably because Marmot restarted.",
			staleBefore: &before,
		}
		s.finish(ctx, r, f)
	}
	return nil
}
