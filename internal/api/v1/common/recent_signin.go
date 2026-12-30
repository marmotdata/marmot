package common

import (
	"net/http"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// SignedInRecently reports whether the request carries a person's own web session token from a sign-in within auth.RecentSignInWindow. An API key, a service account or a token issued to an OAuth client has no sign-in to be recent, so none of them count. Nor does a request the assistant makes with the person's token: what needs a recent sign-in is done by the person themselves.
func SignedInRecently(r *http.Request, svc auth.Service, now time.Time) bool {
	if origin.IsAssistant(r.Context()) {
		return false
	}
	p, ok := PrincipalFromContext(r.Context())
	if !ok || p == nil || p.Type() != auth.PrincipalTypeUser || p.AsUser() == nil {
		return false
	}
	cred, ok := CredentialFromContext(r.Context())
	if !ok || cred.Type != auth.CredentialSession {
		return false
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	claims, err := svc.ValidateToken(r.Context(), strings.TrimSpace(token))
	if err != nil || claims.Subject != p.AsUser().ID || claims.ClientID != "" || claims.GrantID != "" {
		return false
	}
	return auth.SignedInRecently(claims.SignInTime(), now)
}
