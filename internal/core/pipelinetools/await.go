package pipelinetools

import (
	"context"
	"time"
)

// StartWait is the longest one call waits for the tools of its pipelines to start. They take about twenty seconds, and many MCP clients give a call a minute. Only tests change it.
var StartWait = 45 * time.Second

const startPoll = 500 * time.Millisecond

type awaitKey struct{}

type await struct {
	until time.Time
	told  bool
	tell  func(name string)
}

// Await has a call that uses a pipeline's tools wait for them while they start, for at most limit over all of ctx, in place of being told to ask again. tell, unless it is nil, hears once whose tools are waited for.
func Await(ctx context.Context, limit time.Duration, tell func(name string)) context.Context {
	return context.WithValue(ctx, awaitKey{}, &await{until: time.Now().Add(limit), tell: tell})
}

// NoWait undoes Await for what looks at many pipelines at once.
func NoWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, awaitKey{}, (*await)(nil))
}

// Started calls look, and again for as long as it says that the tools it is about are starting and Await lets it. name is whose they are.
func Started(ctx context.Context, look func() (starting bool, name string)) {
	a, _ := ctx.Value(awaitKey{}).(*await)
	for {
		starting, name := look()
		if !starting || a == nil || !time.Now().Before(a.until) {
			return
		}
		if !a.told && a.tell != nil {
			a.tell(name)
		}
		a.told = true
		select {
		case <-ctx.Done():
			return
		case <-time.After(startPoll):
		}
	}
}
