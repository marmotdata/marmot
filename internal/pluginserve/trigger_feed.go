package pluginserve

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
)

// subscriberBuffer is how many events one subscriber may fall behind before events are dropped for it.
const subscriberBuffer = 256

// TriggerSubscriber receives verified trigger events. It is called from one goroutine per subscriber, in order, with a context that ends when the subscription or the feed does.
type TriggerSubscriber func(ctx context.Context, ev VerifiedTriggerEvent)

// TriggerFeed hands trigger events to subscribers without letting a slow one hold up the others: each has its own bounded queue, and an event that does not fit is dropped and counted. It can outlive the hubs that feed it.
type TriggerFeed struct {
	mu      sync.Mutex
	subs    map[*triggerSubscriber]struct{}
	stopped bool
}

type triggerSubscriber struct {
	ch      chan VerifiedTriggerEvent
	dropped atomic.Uint64
	cancel  context.CancelFunc
}

// NewTriggerFeed returns a feed with nothing feeding it yet.
func NewTriggerFeed() *TriggerFeed { return &TriggerFeed{subs: map[*triggerSubscriber]struct{}{}} }

// Subscribe calls fn with every trigger event from now on, and returns a function that stops it: once that returns, or the feed is stopped, no further call begins, and one under way has its context ended. Events from a session held by another replica reach only that replica's subscribers, and a plugin that starts anew can report a condition again, so deduplicate by Fingerprint. An event that was waiting for fn when its pipeline or trigger was switched off is still handed on, so check that it is on before acting on one. fn runs on a goroutine of its own and should return promptly: once it is subscriberBuffer events behind, further events are dropped for it and counted in a warning.
func (f *TriggerFeed) Subscribe(fn TriggerSubscriber) (unsubscribe func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sub := &triggerSubscriber{ch: make(chan VerifiedTriggerEvent, subscriberBuffer), cancel: cancel}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		cancel()
		return func() {}
	}
	f.subs[sub] = struct{}{}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-sub.ch:
				if ctx.Err() != nil {
					return
				}
				func() {
					defer fault.Caught(fault.About{"source": ev.Source, "trigger": ev.Trigger}, "Handling a trigger event failed")
					fn(ctx, ev)
				}()
			}
		}
	}()
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.subs, sub)
		cancel()
	}
}

// Stop ends every subscription, now and later.
func (f *TriggerFeed) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	for sub := range f.subs {
		sub.cancel()
	}
	clear(f.subs)
}

func (f *TriggerFeed) publish(ev VerifiedTriggerEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for sub := range f.subs {
		select {
		case sub.ch <- ev:
		default:
			// Logged at powers of two, so a stuck subscriber is visible without a line per event.
			if n := sub.dropped.Add(1); n&(n-1) == 0 {
				log.Warn().Uint64("dropped", n).Msg("A trigger subscriber is falling behind; events were dropped for it")
			}
		}
	}
}
