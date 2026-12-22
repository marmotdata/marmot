package common

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// anyToken reads every token as one session issued at issued, from a sign-in at signedIn when that is set.
type anyToken struct {
	auth.Service
	issued   time.Time
	signedIn *jwt.NumericDate
}

func (a anyToken) ValidateToken(context.Context, string) (*auth.Claims, error) {
	return &auth.Claims{AuthTime: a.signedIn, RegisteredClaims: jwt.RegisteredClaims{Subject: "u1", IssuedAt: jwt.NewNumericDate(a.issued)}}, nil
}

// The assistant's calls carry the person's own fresh session, so only the mark on them tells the two apart.
func TestTheAssistantsCallsAreNeverARecentSignIn(t *testing.T) {
	now := time.Now()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer token")
	ctx := context.WithValue(withCredential(r.Context(), auth.Credential{Type: auth.CredentialSession}), PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: "u1"}))
	svc := anyToken{issued: now.Add(-time.Minute)}
	if !SignedInRecently(r.WithContext(ctx), svc, now) {
		t.Fatal("the person's own request is recent")
	}
	if SignedInRecently(r.WithContext(origin.WithAssistant(ctx)), svc, now) {
		t.Error("the assistant's request counted as the person signing in")
	}
}

func TestASessionFromAnOlderSignInIsNotARecentOne(t *testing.T) {
	now := time.Now()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer token")
	r = r.WithContext(context.WithValue(withCredential(r.Context(), auth.Credential{Type: auth.CredentialSession}), PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: "u1"})))
	for ago, want := range map[time.Duration]bool{10 * time.Minute: true, 72 * time.Hour: false} {
		svc := anyToken{issued: now.Add(-time.Minute), signedIn: jwt.NewNumericDate(now.Add(-ago))}
		if got := SignedInRecently(r, svc, now); got != want {
			t.Errorf("signed in %s ago: recent = %v, want %v", ago, got, want)
		}
	}
}
