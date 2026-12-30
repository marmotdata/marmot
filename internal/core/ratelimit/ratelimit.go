// Package ratelimit is a token bucket per key, held in memory on one replica. It bounds how fast one sender or one person can make Marmot do expensive work, such as calling a model.
package ratelimit

import (
	"maps"
	"slices"
	"sync"
	"time"
)

// maxKeys bounds memory. A flood of made-up keys must not grow it without
// bound, nor push out the limit of a sender who is held back right now.
const maxKeys = 10000

// Limiter allows Burst calls at once per key, refilled at PerMinute.
type Limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	burst   float64
	perMin  float64
}

type bucket struct {
	tokens float64
	last   time.Time
}

// New returns a limiter that allows burst calls at once per key and
// perMinute more each minute after.
func New(burst, perMinute float64) *Limiter {
	return &Limiter{buckets: map[string]*bucket{}, burst: burst, perMin: perMinute}
}

// Allow takes a token from key's bucket at now and reports whether there
// was one. The caller passes the time, so tests need no clock.
func (l *Limiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxKeys {
			l.makeRoom(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Minutes()*l.perMin)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// makeRoom forgets the buckets that are full again, which changes nothing for
// their keys, and when that is not enough the tenth used longest ago.
func (l *Limiter) makeRoom(now time.Time) {
	for key, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Minutes()*l.perMin >= l.burst {
			delete(l.buckets, key)
		}
	}
	keep := maxKeys - maxKeys/10
	if len(l.buckets) <= keep {
		return
	}
	oldest := slices.SortedFunc(maps.Keys(l.buckets), func(a, b string) int {
		return l.buckets[a].last.Compare(l.buckets[b].last)
	})
	for _, key := range oldest[:len(oldest)-keep] {
		delete(l.buckets, key)
	}
}
