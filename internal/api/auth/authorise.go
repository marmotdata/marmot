package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/ory/fosite"
	"github.com/rs/zerolog/log"
)

func (h *Handler) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	ar, err := h.oauthProvider.NewAuthorizeRequest(ctx, r)
	if err != nil {
		log.Debug().Err(err).Msg("Invalid authorize request")
		h.oauthProvider.WriteAuthorizeError(ctx, w, ar, err)
		return
	}

	for _, scope := range ar.GetRequestedScopes() {
		ar.GrantScope(scope)
	}

	sessionID := generateSessionID()
	if err := h.oauthProvider.Store.PutPendingAuthorize(ctx, sessionID, ar); err != nil {
		log.Error().Err(err).Msg("Failed to store pending OAuth authorize request")
		h.oauthProvider.WriteAuthorizeError(ctx, w, ar, fosite.ErrServerError)
		return
	}

	isSecure := h.cookiesAreSecure(r)

	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly and SameSite are set, Secure follows the request scheme so plain HTTP installs keep working
		Name:     "oauth_session",
		Value:    sessionID,
		Path:     "/",
		MaxAge:   int(marmotOAuth2.PendingAuthorizeTTL.Seconds()),
		Secure:   isSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	http.Redirect(w, r, h.config.Server.RootURL+"/login?oauth_pending=1", http.StatusFound)
}

func (h *Handler) HasPendingAuthorize(r *http.Request) bool {
	cookie, err := r.Cookie("oauth_session")
	if err != nil {
		return false
	}
	if _, err := h.oauthProvider.Store.GetPendingAuthorize(r.Context(), cookie.Value); err != nil {
		if !errors.Is(err, marmotOAuth2.ErrNoRecord) {
			log.Error().Err(err).Msg("Failed to read pending OAuth authorize request")
		}
		return false
	}
	return true
}

func (h *Handler) CompleteAuthorize(w http.ResponseWriter, r *http.Request, userID, username string, authMethod ...string) (string, error) {
	cookie, err := r.Cookie("oauth_session")
	if err != nil {
		return "", err
	}

	pending, err := h.oauthProvider.Store.GetPendingAuthorize(r.Context(), cookie.Value)
	if errors.Is(err, marmotOAuth2.ErrNoRecord) {
		return "", errSessionNotFound
	}
	if err != nil {
		return "", err
	}

	session := marmotOAuth2.NewMarmotSession(userID, username)
	if len(authMethod) > 0 && authMethod[0] == "sso" {
		session.AuthMethod = "sso"
	}

	resp, err := h.oauthProvider.NewAuthorizeResponse(r.Context(), pending, session)
	if err != nil {
		log.Error().Err(err).Msg("Failed to create authorize response")
		return "", err
	}

	redirectURI := pending.GetRedirectURI()
	q := redirectURI.Query()
	for k, vs := range resp.GetParameters() {
		for _, v := range vs {
			q.Set(k, v)
		}
	}
	redirectURI.RawQuery = q.Encode()

	if err := h.oauthProvider.Store.DeletePendingAuthorize(r.Context(), cookie.Value); err != nil {
		log.Error().Err(err).Msg("Failed to clear pending OAuth authorize request")
	}

	// A sign-in completed with this client, so it is worth keeping around for
	// an MCP client to reuse. Registration alone does not earn that.
	if err := h.oauthProvider.Store.KeepClientAlive(r.Context(), pending.GetClient().GetID()); err != nil {
		log.Error().Err(err).Msg("Failed to extend OAuth client lease")
	}

	isSecure := h.cookiesAreSecure(r)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly and SameSite are set, Secure follows the request scheme so plain HTTP installs keep working
		Name:     "oauth_session",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   isSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	return redirectURI.String(), nil
}

func generateSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (h *Handler) handleAuthorizeComplete(w http.ResponseWriter, r *http.Request) {
	authHeader := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHeader, "Bearer ") {
		common.RespondError(w, http.StatusUnauthorized, "Authorization required")
		return
	}
	tokenString := strings.TrimPrefix(authHeader, "Bearer ")

	claims, err := h.authService.ValidateToken(r.Context(), tokenString)
	if errors.Is(err, coreauth.ErrTokenCheck) {
		log.Error().Err(err).Msg("Failed to check token sign-out")
		common.RespondError(w, http.StatusInternalServerError, "Could not check your sign-in")
		return
	}
	if err != nil {
		common.RespondError(w, http.StatusUnauthorized, "Invalid token")
		return
	}

	principal, err := coreauth.NewResolver(h.userService).Resolve(r.Context(), claims)
	if err != nil || principal.AsUser() == nil {
		common.RespondError(w, http.StatusUnauthorized, "Session expired")
		return
	}
	usr := principal.AsUser()
	pending, err := common.TOTPEnrollmentPending(r.Context(), h.config, usr.ID, claims)
	if err != nil {
		common.RespondError(w, http.StatusServiceUnavailable, "Two-factor policy unavailable")
		return
	}
	if pending {
		common.RespondError(w, http.StatusUnauthorized, "Two-factor enrollment required")
		return
	}

	if err := coreauth.CheckUserSession(usr, claims.IssuedTime()); err != nil {
		common.RespondError(w, http.StatusUnauthorized, "Invalid token")
		return
	}

	// This endpoint authenticates on its own rather than through WithAuth, so
	// the gate there does not cover it.
	if usr.MustChangePassword {
		common.RespondError(w, http.StatusForbidden, "Password change required")
		return
	}

	if !h.HasPendingAuthorize(r) {
		common.RespondError(w, http.StatusBadRequest, "No pending authorization")
		return
	}

	redirectURL, err := h.CompleteAuthorize(w, r, usr.ID, usr.Username, claims.AuthMethod)
	if err != nil {
		log.Error().Err(err).Msg("Failed to complete OAuth authorize flow")
		common.RespondError(w, http.StatusInternalServerError, "Failed to complete authorization")
		return
	}

	common.RespondJSON(w, http.StatusOK, map[string]string{"oauth_redirect": redirectURL})
}

func (h *Handler) handleAuthorizePending(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("oauth_session")
	if err != nil {
		common.RespondError(w, http.StatusNotFound, "No pending authorization")
		return
	}
	pending, err := h.oauthProvider.Store.GetPendingAuthorize(r.Context(), cookie.Value)
	if err != nil {
		if !errors.Is(err, marmotOAuth2.ErrNoRecord) {
			log.Error().Err(err).Msg("Failed to read pending OAuth authorize request")
		}
		common.RespondError(w, http.StatusNotFound, "No pending authorization")
		return
	}

	redirectURI := pending.GetRedirectURI()
	clientID := pending.GetClient().GetID()
	scopes := []string(pending.GetRequestedScopes())
	common.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"client_id":    clientID,
		"client_name":  h.oauthProvider.Store.ClientName(r.Context(), clientID),
		"redirect_uri": redirectURI.String(),
		"scopes":       scopes,
		// What allowing the client lets it do, in words, so the consent screen does not have to explain raw scope names.
		"scope_descriptions": marmotOAuth2.DescribeScopes(scopes),
	})
}

func (h *Handler) handleAuthorizeCancel(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("oauth_session"); err == nil {
		if err := h.oauthProvider.Store.DeletePendingAuthorize(r.Context(), cookie.Value); err != nil {
			log.Error().Err(err).Msg("Failed to clear pending OAuth authorize request")
		}
	}
	isSecure := h.cookiesAreSecure(r)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly and SameSite are set, Secure follows the request scheme so plain HTTP installs keep working
		Name:     "oauth_session",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   isSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

var errSessionNotFound = fmt.Errorf("oauth session not found or expired")
