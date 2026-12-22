package tasks

import (
	"context"
	"time"

	"github.com/marmotdata/marmot/internal/core/actions"
)

// What happens to a task's actions that is not a change of its own goes in the same log as every change: one chain for the instance, which the actions service keeps and verifies.

// Kinds of log entry this package adds.
const (
	EventBreakerTripped     = "breaker_tripped"
	EventTaskActionsPaused  = "actions_paused"
	EventTaskActionsResumed = "actions_resumed"
	EventWebhookRejected    = "webhook_rejected"
	EventAlertSourceCreated = "alert_source_created"
	EventAlertSourceRotated = "alert_source_rotated"
	EventAlertSourceDeleted = "alert_source_deleted"
)

// logEvent appends one entry in a transaction of its own.
func (s *store) logEvent(ctx context.Context, at time.Time, e actions.Entry) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if err := actions.Append(ctx, tx, at, e); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func nullUUID(id string) any {
	if id == "" {
		return nil
	}
	return id
}
