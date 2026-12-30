package lineage

import "context"

// SentBySchedule is what the sender of a link starts with where a pipeline that Marmot runs itself has read it.
const SentBySchedule = "schedule:"

type senderKey struct{}

// WithSender says whose the links declared in ctx are, by the key that sign-in or the scheduler gave them and not by a name they chose. lineage_edges.sent_by keeps it: the last who sent the link, except that a pipeline Marmot runs stays noted while others send the same. That is said of the link and its type alone: the columns and the job on it are the last sender's, or the first's for the job, whoever that was, so nothing may call those read by Marmot.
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
