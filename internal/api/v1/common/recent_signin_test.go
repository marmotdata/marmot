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

// anyToken reads every token as one session issued at issued.
type anyToken struct {
	auth.Service
	issued time.Time
}

func (a anyToken) ValidateToken(context.Context, string) (*auth.Claims, error) {
	return &auth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: "u1", IssuedAt: jwt.NewNumericDate(a.issued)}}, nil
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
