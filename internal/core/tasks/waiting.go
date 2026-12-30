package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/fault"
)

// An event waits for a decision from the moment it is recorded, in the same transaction, so whatever goes wrong between the two it is decided later and never lost. A decision Marmot cannot make, because something it rests on could not be read, starts nothing and is not a decision: the event goes on waiting, the scheduler tries again, and past eventRetryLimit the task gets a failed run that says why.

const (
	// eventRetryEvery is how long an undecided event waits before it is tried again.
	eventRetryEvery = 30 * time.Second
	// eventRetryLimit is how old an undecided event may get. Past it the event is recorded as failed, since a run then could act on something long over.
	eventRetryLimit = 15 * time.Minute
	// eventRetryBatch bounds the events one round tries.
	eventRetryBatch = 200
)

// errPauseUnknown is an instance's pause setting that could not be read.
var errPauseUnknown = errors.New("reading whether tools are paused")

// isDecision reports whether err, from actionsAllowed, says that actions are off, and not that nobody could tell.
func isDecision(err error) bool {
	return errors.Is(err, ErrActionsUnavailable) || errors.Is(err, actions.ErrPaused) || errors.Is(err, ErrTaskActionsPaused)
}

// decide dispatches an event to a task it matched and returns the outcome, or leaves it waiting when that fails.
func (s *Service) decide(ctx context.Context, taskID string, ev *incoming, eventID string) string {
	var outcome string
	err := fault.Try(fault.About{"task_id": taskID, "event_id": eventID}, "Deciding an event for an agent failed", func() (err error) {
		outcome, err = s.dispatch(ctx, taskID, ev, eventID)
		return err
	})
	if err == nil {
		return outcome
	}
	reason := "Marmot could not read what it needs to decide"
	if errors.Is(err, errPauseUnknown) {
		reason = "Marmot could not read whether tools are paused"
	}
	// The request or the shutdown that ended ctx is no reason to lose track of why
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	first, perr := s.store.postpone(ctx, eventID, taskID, reason, s.now().Add(eventRetryEvery))
	if perr == nil && !first {
		return ""
	}
	log.Warn().Str("error", llm.RedactSecrets(err.Error())).Str("task_id", taskID).Str("event_id", eventID).Msg("An event could not be decided for an agent; it waits and is tried again")
	return ""
}

// postpone sets when a waiting event is tried again and reports whether it is the first time it could not be decided.
func (s *store) postpone(ctx context.Context, eventID, taskID, reason string, next time.Time) (bool, error) {
	var first bool
	err := s.db.QueryRow(ctx, `
		WITH was AS (
			SELECT reason FROM task_trigger_matches WHERE event_id = $1 AND task_id = $2 AND outcome = 'waiting' FOR UPDATE)
		UPDATE task_trigger_matches m SET reason = $3, next_try_at = $4 FROM was
		WHERE m.event_id = $1 AND m.task_id = $2
		RETURNING was.reason = ''`, eventID, taskID, reason, next).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return first, err
}

// waitingEvent is an event a task has yet to be decided for.
type waitingEvent struct {
	eventID, taskID string
	ev              *incoming
}

// retryEvents gives up on what waited too long and tries the rest that is due again.
func (s *Service) retryEvents(ctx context.Context, now time.Time) error {
	errs := []error{s.giveUpEvents(ctx, now)}
	due, err := s.store.dueEvents(ctx, now)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, w := range due {
		if ctx.Err() != nil {
			break
		}
		s.decide(ctx, w.taskID, w.ev, w.eventID)
	}
	return errors.Join(errs...)
}

func (s *store) dueEvents(ctx context.Context, now time.Time) ([]waitingEvent, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.event_id::text, m.task_id::text, e.kind, e.payload, e.asset_type, e.providers
		FROM task_trigger_matches m JOIN task_trigger_events e ON e.id = m.event_id
		WHERE m.outcome = 'waiting' AND m.next_try_at <= $1
		ORDER BY e.received_at, m.event_id, m.task_id LIMIT $2`, now, eventRetryBatch)
	if err != nil {
		return nil, fmt.Errorf("listing waiting events: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitingEvent, error) {
		var (
			w         waitingEvent
			kind      string
			payload   []byte
			assetType string
			providers []string
		)
		if err := row.Scan(&w.eventID, &w.taskID, &kind, &payload, &assetType, &providers); err != nil {
			return w, err
		}
		var err error
		w.ev, err = storedEvent(kind, payload)
		if err != nil {
			return w, err
		}
		if w.ev.alert != nil {
			w.ev.alert.EventID = w.eventID
		}
		w.ev.assets = []assetKind{{typ: assetType, providers: providers}}
		return w, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading waiting events: %w", err)
	}
	// Only one end of an edge is stored
	evs := make([]*incoming, len(out))
	for i, w := range out {
		evs[i] = w.ev
	}
	if err := s.resolveEnds(ctx, nil, evs); err != nil {
		return nil, err
	}
	return out, nil
}

// storedEvent is a recorded event as it came in, without its fingerprint, asset type and providers.
func storedEvent(kind string, payload []byte) (*incoming, error) {
	if kind == SourcePlugin || kind == SourceAlert {
		a := &AlertEvent{}
		if err := json.Unmarshal(payload, a); err != nil {
			return &incoming{kind: kind, alert: a}, err
		}
		return a.incoming(kind), nil
	}
	c := &CatalogEvent{}
	err := json.Unmarshal(payload, c)
	return &incoming{kind: kind, event: c.Type, catalog: c, result: c.Result}, err
}

// giveUpEvents turns the events of each task that waited past eventRetryLimit into one failed run, which its page lists and its owner is told of.
func (s *Service) giveUpEvents(ctx context.Context, now time.Time) error {
	before := now.Add(-eventRetryLimit)
	rows, err := s.store.db.Query(ctx, `
		SELECT DISTINCT m.task_id::text FROM task_trigger_matches m JOIN task_trigger_events e ON e.id = m.event_id
		WHERE m.outcome = 'waiting' AND e.received_at < $1`, before)
	if err != nil {
		return fmt.Errorf("listing events that waited too long: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("listing events that waited too long: %w", err)
	}
	var errs []error
	for _, id := range ids {
		runID, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) { return failWaiting(ctx, tx, id, before, now) })
		if err != nil {
			errs = append(errs, err)
		} else if runID != "" {
			s.reportRun(ctx, runID)
		}
	}
	return errors.Join(errs...)
}

// failWaiting records a task's events received before a time as failed, with a run that says so, and returns the run's id. A task that is paused by now would not have run on them, so it gets none.
func failWaiting(ctx context.Context, tx pgx.Tx, taskID string, before, now time.Time) (string, error) {
	if err := lockTaskEvents(ctx, tx, taskID); err != nil {
		return "", err
	}
	const late = `outcome = 'waiting' AND task_id = $1 AND event_id IN (SELECT id FROM task_trigger_events WHERE received_at < $2)`
	var (
		n      int
		reason string
		runs   bool
	)
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(MAX(reason), ''), COALESCE((SELECT NOT `+pausedCond+` FROM tasks t WHERE t.id = $1), false)
		FROM task_trigger_matches WHERE `+late, taskID, before).Scan(&n, &reason, &runs); err != nil {
		return "", fmt.Errorf("counting events that waited too long: %w", err)
	}
	if n == 0 {
		return "", nil
	}
	outcome, runID := matchDisabled, ""
	if runs {
		if reason == "" {
			reason = "Marmot stopped before it could decide"
		}
		what := "An event"
		if n > 1 {
			what = fmt.Sprintf("%d events", n)
		}
		// What the events said stays out: nobody worked out how much of it the task may see
		detail, err := json.Marshal(triggerDetail{Events: []CatalogEvent{}, Dropped: n, Filtered: true})
		if err != nil {
			return "", err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO task_runs (task_id, status, triggered_by, trigger_detail, scheduled_for, run_as_type, run_as_id, run_as_name, error_code, error, created_at, finished_at)
			SELECT id, 'failed', 'event', $2, $3, run_as_type, run_as_id, run_as_name, $4, $5, $3, $3 FROM tasks WHERE id = $1
			RETURNING id::text`, taskID, detail, now, CodeEventUndecided,
			fmt.Sprintf("%s did not start this agent: %s. Marmot kept trying for %d minutes.", what, reason, int(eventRetryLimit.Minutes()))).Scan(&runID); err != nil {
			return "", fmt.Errorf("recording events that waited too long: %w", err)
		}
		outcome = matchFailed
	}
	if _, err := tx.Exec(ctx, `UPDATE task_trigger_matches SET outcome = $3, run_id = $4, next_try_at = NULL WHERE `+late,
		taskID, before, outcome, nullUUID(runID)); err != nil {
		return "", fmt.Errorf("recording events that waited too long: %w", err)
	}
	return runID, nil
}

// lockTaskEvents lets one replica at a time decide events for a task, until tx ends.
func lockTaskEvents(ctx context.Context, tx pgx.Tx, taskID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('task_event:' || $1))`, taskID)
	return err
}

// again tries something three times over a few seconds, for an event that is nowhere yet: nothing but this replica knows of it.
func again(ctx context.Context, try func() error) error {
	var err error
	for _, wait := range []time.Duration{time.Second, 4 * time.Second, 0} {
		if err = try(); err == nil || wait == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
	return err
}
