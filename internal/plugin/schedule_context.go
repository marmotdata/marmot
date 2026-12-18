package plugin

import "context"

type scheduleIDKey struct{}

// WithScheduleID records the ID of the pipeline a config belongs to, for the connections injected into it: a connection made for one pipeline is not given to another.
func WithScheduleID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, scheduleIDKey{}, id)
}

// ScheduleIDFrom returns the ID WithScheduleID recorded, or "" for a config not yet saved as a pipeline.
func ScheduleIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(scheduleIDKey{}).(string)
	return id
}
