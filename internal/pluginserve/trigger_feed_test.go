package pluginserve

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAFeedThatStopsEndsWhatIsUnderWay(t *testing.T) {
	for name, stop := range map[string]func(f *TriggerFeed, unsubscribe func()){
		"the feed stops": func(f *TriggerFeed, _ func()) { f.Stop() },
		"unsubscribed":   func(_ *TriggerFeed, unsubscribe func()) { unsubscribe() },
	} {
		t.Run(name, func(t *testing.T) {
			f := NewTriggerFeed()
			calls, ended := make(chan uint64, 10), make(chan struct{})
			unsubscribe := f.Subscribe(func(ctx context.Context, ev VerifiedTriggerEvent) {
				calls <- ev.Sequence
				<-ctx.Done()
				close(ended)
			})
			f.publish(VerifiedTriggerEvent{Sequence: 1})
			f.publish(VerifiedTriggerEvent{Sequence: 2})
			require.EqualValues(t, 1, <-calls)
			stop(f, unsubscribe)
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				t.Fatal("the call under way was not told")
			}
			f.publish(VerifiedTriggerEvent{Sequence: 3})
			time.Sleep(20 * time.Millisecond)
			assert.Empty(t, calls, "no call begins after it")
			assert.Empty(t, f.subs)
		})
	}
}

func TestAHubFeedsAFeedOnce(t *testing.T) {
	h := &Hub{triggers: NewTriggerFeed()}
	f := NewTriggerFeed()
	got := make(chan uint64, 10)
	f.Subscribe(func(_ context.Context, ev VerifiedTriggerEvent) { got <- ev.Sequence })
	h.FeedTriggers(f)
	stop := h.FeedTriggers(f)
	h.publishTrigger(VerifiedTriggerEvent{Sequence: 1})
	h.publishTrigger(VerifiedTriggerEvent{Sequence: 2})
	stop()
	h.publishTrigger(VerifiedTriggerEvent{Sequence: 3})
	assert.EqualValues(t, 1, <-got)
	assert.EqualValues(t, 2, <-got)
	time.Sleep(20 * time.Millisecond)
	assert.Empty(t, got)
	f.Stop()
}

func TestAnEventWhoseHandlerPanicsIsFollowedByTheNext(t *testing.T) {
	f := NewTriggerFeed()
	defer f.Stop()
	got := make(chan uint64, 1)
	f.Subscribe(func(_ context.Context, ev VerifiedTriggerEvent) {
		if ev.Sequence == 1 {
			panic("first")
		}
		got <- ev.Sequence
	})
	f.publish(VerifiedTriggerEvent{Sequence: 1})
	f.publish(VerifiedTriggerEvent{Sequence: 2})
	select {
	case n := <-got:
		assert.EqualValues(t, 2, n)
	case <-time.After(5 * time.Second):
		t.Fatal("the next event was not handled")
	}
}
