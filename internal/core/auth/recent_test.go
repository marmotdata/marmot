package auth

import (
	"testing"
	"time"
)

func TestSignedInRecently(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		issuedAt time.Time
		want     bool
	}{
		{"no issue time", time.Time{}, false},
		{"just now", now.Add(-time.Second), true},
		{"half an hour ago", now.Add(-30 * time.Minute), true},
		{"at the limit", now.Add(-RecentSignInWindow), true},
		{"a second past the limit", now.Add(-RecentSignInWindow - time.Second), false},
		{"yesterday", now.Add(-24 * time.Hour), false},
		{"a clock slightly ahead", now.Add(30 * time.Second), true},
		{"dated in the future", now.Add(2 * time.Minute), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SignedInRecently(tc.issuedAt, now); got != tc.want {
				t.Fatalf("SignedInRecently = %v, want %v", got, tc.want)
			}
		})
	}
}
