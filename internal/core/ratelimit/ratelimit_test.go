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

func TestAFloodOfKeysForgetsTheOldestFirst(t *testing.T) {
	l := New(1, 1)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l.Allow("early", now)
	for i := range maxKeys - 2 {
		l.Allow(fmt.Sprint("flood ", i), now.Add(time.Second))
	}
	l.Allow("held back", now.Add(2*time.Second))
	l.Allow("one more", now.Add(3*time.Second))
	if len(l.buckets) > maxKeys {
		t.Fatalf("%d keys are kept", len(l.buckets))
	}
	if l.Allow("held back", now.Add(3*time.Second)) {
		t.Fatal("the sender held back last was forgotten")
	}
	if _, ok := l.buckets["early"]; ok {
		t.Fatal("the key used longest ago was kept")
	}
}

func TestARefilledKeyMakesRoomBeforeOneHeldBack(t *testing.T) {
	l := New(1, 1)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range maxKeys / 2 {
		l.Allow(fmt.Sprint("done ", i), now)
	}
	later := now.Add(2 * time.Minute)
	for i := range maxKeys / 2 {
		l.Allow(fmt.Sprint("held ", i), later)
	}
	l.Allow("one more", later)
	if n := len(l.buckets); n != maxKeys/2+1 {
		t.Fatalf("%d keys are kept, not only those held back", n)
	}
}
