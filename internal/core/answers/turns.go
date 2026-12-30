package answers

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
)

// ErrBusy is returned when too much is being asked at once, or something could not be read in time.
var ErrBusy = errors.New("too many questions at once")

// turns lets a few questions be worked out at a time, and fewer for one caller, so that they leave the database to the rest of Marmot. Others wait a little.
type turns struct {
	all  chan struct{}
	each int
	wait time.Duration

	mu sync.Mutex
	by map[string]*callerTurns
}

type callerTurns struct {
	slots chan struct{}
	users int
}

func newTurns(all, each int, wait time.Duration) *turns {
	return &turns{all: make(chan struct{}, all), each: each, wait: wait, by: map[string]*callerTurns{}}
}

// take waits for a turn, which done gives back.
func (t *turns) take(ctx context.Context, who string) (done func(), err error) {
	t.mu.Lock()
	c := t.by[who]
	if c == nil {
		c = &callerTurns{slots: make(chan struct{}, t.each)}
		t.by[who] = c
	}
	c.users++
	t.mu.Unlock()
	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if c.users--; c.users == 0 {
			delete(t.by, who)
		}
	}
	timer := time.NewTimer(t.wait)
	defer timer.Stop()
	// The caller's own turn first, so that nobody holds one of everybody's while waiting for theirs
	for i, slots := range []chan struct{}{c.slots, t.all} {
		select {
		case slots <- struct{}{}:
			continue
		case <-timer.C:
			err = ErrBusy
		case <-ctx.Done():
			err = ctx.Err()
		}
		if i == 1 {
			<-c.slots
		}
		leave()
		return nil, err
	}
	return func() {
		<-t.all
		<-c.slots
		leave()
	}, nil
}

// caller is who a question counts against. Everybody who hasn't signed in is one caller.
func caller(p auth.Principal) string {
	if sight.IsVisitor(p) {
		return "visitor"
	}
	return string(p.Type()) + ":" + p.ID()
}
