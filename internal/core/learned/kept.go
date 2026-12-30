package learned

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// keptFor is how long an answer is kept at least, and keptTimes how many times as long as it took to work out, so that a large catalog isn't read over and over.
	keptFor   = 5 * time.Second
	keptTimes = 20
	// maxKept is for how many viewers answers are kept.
	maxKept = 500
	// maxWork ends one that takes too long.
	maxWork = time.Minute
)

// errUnfinished is what those who wait get when working it out broke off.
var errUnfinished = errors.New("working out what was learned broke off")

// kept has the last answers by viewer. All who ask while one is worked out wait for that one.
type kept struct {
	mu sync.Mutex
	of map[string]*answer
}

type answer struct {
	done  chan struct{}
	known *Learned
	err   error
	until time.Time
}

// over reports whether an answer is there and may no longer be given.
func (a *answer) over(now time.Time) bool {
	select {
	case <-a.done:
		return now.After(a.until)
	default:
		return false
	}
}

func (k *kept) get(ctx context.Context, key string, work func(context.Context) (*Learned, error)) (*Learned, error) {
	k.mu.Lock()
	a := k.of[key]
	if now := time.Now(); a == nil || a.over(now) {
		if k.of == nil {
			k.of = map[string]*answer{}
		}
		if len(k.of) >= maxKept {
			for other, b := range k.of {
				if b.over(now) {
					delete(k.of, other)
				}
			}
		}
		a = &answer{done: make(chan struct{})}
		if len(k.of) < maxKept || k.of[key] != nil {
			k.of[key] = a
		}
		k.mu.Unlock()
		a.fill(ctx, work)
		return a.known, a.err
	}
	k.mu.Unlock()
	select {
	case <-a.done:
		return a.known, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fill works an answer out for all who wait for it, also when the first of them goes away. An error is not kept.
func (a *answer) fill(ctx context.Context, work func(context.Context) (*Learned, error)) {
	defer close(a.done)
	a.err = errUnfinished
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxWork)
	defer cancel()
	began := time.Now()
	a.known, a.err = work(ctx)
	if a.err == nil {
		a.until = time.Now().Add(max(keptFor, keptTimes*time.Since(began)))
	}
}
