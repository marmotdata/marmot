package auth

import (
	"net/http"
	"strings"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
)

// IssuedToApp reports whether the request authenticated with a token some client holds for the person rather than the person's own Marmot sign-in: a Marmot token issued to an OAuth client, one from the token exchange or a token from the identity provider sent straight as a bearer, which the provider always issued to some client. A token that no longer validates counts as one, so a check that cannot be made refuses rather than allows.
func IssuedToApp(r *http.Request, svc coreauth.Service) bool {
	cred, ok := common.CredentialFromContext(r.Context())
	if !ok {
		return false
	}
	if cred.Type == coreauth.CredentialOIDC || cred.Type == coreauth.CredentialChat {
		return true
	}
	if cred.Type != coreauth.CredentialSession || svc == nil {
		return false
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return true
	}
	claims, err := svc.ValidateToken(r.Context(), strings.TrimSpace(token))
	if err != nil {
		return true
	}
	return claims.ClientID != "" || claims.GrantID != ""
}

// IsPerson reports whether somebody who is signed in themselves asks, and no key, app or Ask Marmot, whose answers a model reads.
func IsPerson(r *http.Request, svc coreauth.Service) bool {
	cred, ok := common.CredentialFromContext(r.Context())
	return ok && cred.Type == coreauth.CredentialSession && !origin.IsAssistant(r.Context()) && svc != nil && !IssuedToApp(r, svc)
}

// RespondAppCannotCreateCredentials writes the refusal for a credential an app asked to create.
func RespondAppCannotCreateCredentials(w http.ResponseWriter) {
	common.RespondError(w, http.StatusForbidden, "An app signed in as you cannot create credentials; do this in Marmot itself")
}

// RefuseAppTokens guards routes that create a credential which would outlive the app's access, such as an API key, a password or an invite, so revoking an app leaves nothing it made still working. It goes after WithAuth.
func RefuseAppTokens(svc coreauth.Service) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if IssuedToApp(r, svc) {
				RespondAppCannotCreateCredentials(w)
				return
			}
			next(w, r)
		}
	}
}
