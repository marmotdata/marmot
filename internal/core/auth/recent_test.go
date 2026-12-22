package auth

import (
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"

	"github.com/marmotdata/marmot/internal/core/user"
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

func TestSignInTimeIsNoLaterThanTheSignInBehindTheSession(t *testing.T) {
	issued := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	date := func(d time.Duration) *jwt.NumericDate { return jwt.NewNumericDate(issued.Add(d)) }
	for name, tc := range map[string]struct {
		issued, signedIn *jwt.NumericDate
		want             time.Time
	}{
		"made by the sign-in":              {date(0), nil, issued},
		"made from one three days old":     {date(0), date(-72 * time.Hour), issued.Add(-72 * time.Hour)},
		"made from one a second old":       {date(0), date(-time.Second), issued.Add(-time.Second)},
		"made from one at the same time":   {date(0), date(0), issued},
		"a clock a minute ahead":           {date(0), date(time.Minute), issued},
		"a sign-in after the session":      {date(0), date(time.Minute + time.Second), time.Time{}},
		"a sign-in time that is not known": {date(0), jwt.NewNumericDate(time.Unix(0, 0)), time.Unix(0, 0)},
		"no issue time":                    {nil, nil, time.Time{}},
		"a sign-in time and no issue time": {nil, date(-time.Minute), time.Time{}},
	} {
		c := &Claims{AuthTime: tc.signedIn, RegisteredClaims: jwt.RegisteredClaims{IssuedAt: tc.issued}}
		if got := c.SignInTime(); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// What a session is issued with has to survive being signed and read back, or an old sign-in would count from the session's issue time.
func TestASessionKeepsTheTimeOfAnOlderSignIn(t *testing.T) {
	svc := newTestAuthService(t)
	now := time.Now()
	for name, tc := range map[string]struct {
		claims map[string]interface{}
		recent bool
	}{
		"no sign-in time":  {map[string]interface{}{"auth_method": AuthMethodSSO}, true},
		"ten minutes ago":  {map[string]interface{}{"auth_time": now.Add(-10 * time.Minute)}, true},
		"three days ago":   {map[string]interface{}{"auth_time": now.Add(-72 * time.Hour), "theme": "dark"}, false},
		"not known":        {map[string]interface{}{"auth_time": time.Time{}}, false},
		"an hour from now": {map[string]interface{}{"auth_time": now.Add(time.Hour)}, false},
	} {
		token, err := svc.GenerateToken(t.Context(), &user.User{ID: "u1"}, tc.claims)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		c, err := svc.ValidateToken(t.Context(), token)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := SignedInRecently(c.SignInTime(), now); got != tc.recent {
			t.Errorf("%s: recent = %v, want %v (signed in at %v)", name, got, tc.recent, c.SignInTime())
		}
		if _, ok := c.Preferences["auth_time"]; ok {
			t.Errorf("%s: the sign-in time was kept as a preference", name)
		}
	}
	// Anything but a time is a mistake that would otherwise make an old sign-in look new
	for _, v := range []any{now.Add(-72 * time.Hour).Unix(), "2026-12-06T12:00:00Z", nil} {
		if _, err := svc.GenerateToken(t.Context(), &user.User{ID: "u1"}, map[string]interface{}{"auth_time": v}); err == nil {
			t.Errorf("a session was issued with the sign-in time %v (%T)", v, v)
		}
	}
}
