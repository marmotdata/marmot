package assistant

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// killedAfter is how long a change may run before it is closed: the process that made it went away. No change is given longer than extraTimeout.
const killedAfter = extraTimeout + time.Minute

const (
	// outcomeUnknown is what the model hears of a change that was cut off with its process and cannot be read back.
	outcomeUnknown = "The person approved this change, but Marmot stopped while it was being made, so it may or may not have been made. Tell them so, look at how things stand before you speak of it as made, and do not ask for it again unless they do."
	// madeUnheard and failedUnheard are for a change that ended just before its process did.
	madeUnheard   = "The person approved this change and it was made. Marmot stopped before it could tell you."
	failedUnheard = "The person approved this change, but it failed. Marmot stopped before it could tell you why."
)

// WithReadBack lets the assistant look at what a change left after the process that made it was killed. token signs in as the person who approved it, for that look alone. Without it such a change always ends as outcome unknown.
func (s *Service) WithReadBack(token func(ctx context.Context, userID string) (string, error)) *Service {
	s.readBack = token
	return s
}

// CloseKilled ends the changes whose process went away while making them: as done when what they left is there, and otherwise as outcome unknown. None is made again.
func (s *Service) CloseKilled(ctx context.Context) error {
	if s.transport(Caller{}).api == nil {
		return errNoAPI
	}
	now := s.now()
	running, err := s.store.runningSince(ctx, now.Add(-killedAfter))
	if err != nil {
		return err
	}
	for _, a := range running {
		status := ActionFailed
		if s.isMade(ctx, a) {
			status = ActionDone
		}
		ok, err := s.store.closeKilled(ctx, a.ID, status)
		if err != nil {
			return err
		}
		if ok {
			s.audit(ctx, a.userID, a.ConversationID, a.ID, "action_"+status, map[string]any{"operation": a.Operation, "process_stopped": true, "outcome_unknown": status == ActionFailed})
		}
	}
	return nil
}

// isMade reports whether a change is seen to have been made, by the same look an undo takes before it puts one back.
func (s *Service) isMade(ctx context.Context, a *Action) bool {
	if s.readBack == nil || a.Ref != "" {
		return false
	}
	change, params, err := restore(a)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, executeTimeout)
	defer cancel()
	token, err := s.readBack(ctx, a.userID)
	if err != nil {
		log.Warn().Err(err).Str("action", a.ID).Msg("What a change left could not be looked at")
		return false
	}
	stands, known := changeStands(ctx, s.transport(Caller{UserID: a.userID, Token: token}), change, params)
	return stands && known
}

// ended fills in what the model is owed for changes that were decided on while nobody was left to tell it, except the one named. The caller holds the conversation, so one that still reads as running has nobody making it.
func (s *Service) ended(ctx context.Context, convID string, state *claimed, except string) {
	waits := false
	for _, h := range state.held {
		waits = waits || h.Pending && h.ActionID != except
	}
	if !waits {
		return
	}
	actions, err := s.store.actions(ctx, convID)
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not read how the assistant's changes ended")
		return
	}
	for _, a := range actions {
		if a.Stays || a.ID == except {
			continue
		}
		content := ""
		switch {
		case a.Status == ActionRunning || a.OutcomeUnknown:
			content = outcomeUnknown
		case a.Status == ActionDone:
			content = madeUnheard
		case a.Status == ActionFailed:
			content = failedUnheard
		case a.Status == ActionRejected:
			content = declined
		default:
			continue
		}
		for i := range state.held {
			if h := &state.held[i]; h.ActionID == a.ID && h.Pending {
				h.Content, h.IsError, h.Pending, h.From = content, a.Status != ActionDone, false, label(byMarmot)
			}
		}
	}
}

// runningSince are the changes, those kept elsewhere aside, that were approved before a time and have not ended.
func (s *store) runningSince(ctx context.Context, before time.Time) ([]*Action, error) {
	rows, err := s.db.Query(ctx, `SELECT `+actionColumns+` FROM assistant_actions
		WHERE status = 'running' AND decided_at <= $1 AND NOT COALESCE((display->>'stays')::boolean, false) ORDER BY decided_at LIMIT 100`, before)
	if err != nil {
		return nil, fmt.Errorf("reading the changes that never ended: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Action, error) { return scanAction(r) })
}

// closeKilled ends a change nothing answered for, unless it ended meanwhile. It has no response status, which is what tells a failure from an unknown outcome.
func (s *store) closeKilled(ctx context.Context, id, status string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE assistant_actions SET status = $2, response_status = NULL WHERE id::text = $1 AND status = 'running'`, id, status)
	if err != nil {
		return false, fmt.Errorf("closing a change that never ended: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// errNoAPI holds the look back until the server's routes are there to be read through.
var errNoAPI = errors.New("the server is still starting")
