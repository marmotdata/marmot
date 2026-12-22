package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestLimiterRefillsPerKey(t *testing.T) {
	l := New(2, 6)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if !l.Allow("a", now) || !l.Allow("a", now) {
		t.Fatal("the burst was refused")
	}
	if l.Allow("a", now) {
		t.Fatal("a call past the burst was allowed")
	}
	if !l.Allow("b", now) {
		t.Fatal("another key shares a's bucket")
	}
	if l.Allow("a", now.Add(5*time.Second)) {
		t.Fatal("half a token was spent")
	}
	if !l.Allow("a", now.Add(10*time.Second)) {
		t.Fatal("a token did not come back after ten seconds at six a minute")
	}
}

func TestLimiterForgetsKeysPastTheBound(t *testing.T) {
	l := New(1, 1)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i <= maxKeys+1; i++ {
		l.Allow(fmt.Sprint(i), now)
	}
	if len(l.buckets) > maxKeys+1 {
		t.Fatalf("%d buckets kept", len(l.buckets))
	}
}
