package lineage

import (
	"context"
	"fmt"
)

// SentBySchedule is what the sender of a link starts with where a pipeline that Marmot runs itself has read it.
const SentBySchedule = "schedule:"

type senderKey struct{}

// WithSender says whose the links declared in ctx are, by the key that sign-in or the scheduler gave them and not by a name they chose. lineage_edges.sent_by keeps it: the last who sent the link, except that a pipeline Marmot runs stays noted while others send the same.
func WithSender(ctx context.Context, sender string) context.Context {
	return context.WithValue(ctx, senderKey{}, sender)
}

func senderOf(ctx context.Context) string {
	sender, _ := ctx.Value(senderKey{}).(string)
	return sender
}

// notesSender is the SQL for whether a stored link gets another sender from the one in a parameter.
func notesSender(alias, param string) string {
	return `(` + param + ` <> '' AND ` + alias + `.sent_by IS DISTINCT FROM ` + param + ` AND (starts_with(` + param + `, '` + SentBySchedule + `') OR NOT starts_with(COALESCE(` + alias + `.sent_by, ''), '` + SentBySchedule + `')))`
}

func (s *service) ForgetSender(ctx context.Context, source, target, edgeType, sender string) error {
	resolved, err := s.resolve(ctx, source, target)
	if err != nil {
		return err
	}
	return s.repo.ForgetSender(ctx, resolved[0], resolved[1], edgeType, sender)
}

func (r *PostgresRepository) ForgetSender(ctx context.Context, source, target, edgeType, sender string) error {
	if _, err := r.db.Exec(ctx, `UPDATE lineage_edges SET sent_by = NULL WHERE source_mrn = $1 AND target_mrn = $2 AND `+relationSQL("type")+` = `+relationSQL("$3")+` AND sent_by = $4`,
		source, target, Relation(edgeType), sender); err != nil {
		return fmt.Errorf("forgetting who sent an edge: %w", err)
	}
	return nil
}
