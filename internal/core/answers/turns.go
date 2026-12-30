package answers

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
)

// ErrBusy is returned when too much is being asked at once, or something could not be read in time.
var ErrBusy = errors.New("too many questions at once")

// visitorTurns is how many questions of all who haven't signed in are worked out at a time.
const visitorTurns = 2

// turns lets a few questions be worked out at a time, and fewer for one caller, so that they leave the database to the rest of Marmot. Others wait a little.
type turns struct {
	all, visitors chan struct{}
	each          int
	wait          time.Duration

	mu sync.Mutex
	by map[string]*callerTurns
}

type callerTurns struct {
	slots chan struct{}
	users int
}

func newTurns(all, each int, wait time.Duration) *turns {
	return &turns{all: make(chan struct{}, all), visitors: make(chan struct{}, visitorTurns), each: each, wait: wait, by: map[string]*callerTurns{}}
}

// take waits for a turn, which done gives back.
func (t *turns) take(ctx context.Context, who caller) (done func(), err error) {
	t.mu.Lock()
	c := t.by[who.key]
	if c == nil {
		c = &callerTurns{slots: make(chan struct{}, t.each)}
		t.by[who.key] = c
	}
	c.users++
	t.mu.Unlock()
	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if c.users--; c.users == 0 {
			delete(t.by, who.key)
		}
	}
	// The caller's own turn first, so that nobody holds one of everybody's while waiting for theirs
	slots := []chan struct{}{c.slots, t.all}
	if who.visitor {
		slots = []chan struct{}{c.slots, t.visitors, t.all}
	}
	back := func(held []chan struct{}) {
		for _, s := range slices.Backward(held) {
			<-s
		}
		leave()
	}
	timer := time.NewTimer(t.wait)
	defer timer.Stop()
	for i, s := range slots {
		select {
		case s <- struct{}{}:
			continue
		case <-timer.C:
			err = ErrBusy
		case <-ctx.Done():
			err = ctx.Err()
		}
		back(slots[:i])
		return nil, err
	}
	return func() { back(slots) }, nil
}

// caller is who a question counts against: somebody who has signed in, or the address of somebody who hasn't.
type caller struct {
	key     string
	visitor bool
}

type addressKey struct{}

// From returns a context that says which address a question comes from, so that one visitor doesn't take the turns of all.
func From(ctx context.Context, address string) context.Context {
	return context.WithValue(ctx, addressKey{}, address)
}

func callerOf(ctx context.Context, p auth.Principal) caller {
	if sight.IsVisitor(p) {
		address, _ := ctx.Value(addressKey{}).(string)
		return caller{"visitor:" + address, true}
	}
	return caller{key: string(p.Type()) + ":" + p.ID()}
}
