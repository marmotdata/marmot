package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
		h.writeAuthorizeError(w, r, ar, err)
		return
	}

	// A client registered before redirect URIs had to be plain could still have one with userinfo or a fragment, which would misstate on the consent screen where the code goes, so it is refused without sending anything there.
	if redirect := ar.GetRedirectURI(); redirect == nil || !plainRedirectURI(redirect.String(), redirect) {
		common.RespondError(w, http.StatusBadRequest, "The client's redirect URI must not contain userinfo or a fragment")
		return
	}

	for _, scope := range ar.GetRequestedScopes() {
		ar.GrantScope(scope)
	}

	sessionID := generateSessionID()
	if err := h.oauthProvider.Store.PutPendingAuthorize(ctx, sessionID, ar); err != nil {
		log.Error().Err(err).Msg("Failed to store pending OAuth authorize request")
		h.writeAuthorizeError(w, r, ar, fosite.ErrServerError)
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

// completePending takes the pending request out of the store and issues its code, so a request can be approved once even when Allow arrives several times at once.
func (h *Handler) completePending(w http.ResponseWriter, r *http.Request, sessionID, userID, username, authMethod string) (string, error) {
	pending, err := h.oauthProvider.Store.TakePendingAuthorize(r.Context(), sessionID)
	if errors.Is(err, marmotOAuth2.ErrNoRecord) {
		return "", errSessionNotFound
	}
	if err != nil {
		return "", err
	}

	session := marmotOAuth2.NewMarmotSession(userID, username)
	if authMethod == "sso" {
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
	q.Set("iss", h.issuer(r))
	redirectURI.RawQuery = q.Encode()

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

// pendingRequestID names one pending request for the consent screen to send back with Allow. It covers the session id, which is unique to each authorize, and the client, redirect, scopes, PKCE challenge and state the code is bound to, and being a hash it does not give the page the value of the HttpOnly cookie.
func pendingRequestID(sessionID string, pending fosite.AuthorizeRequester) string {
	form := pending.GetRequestForm()
	parts := []string{
		sessionID,
		pending.GetID(),
		pending.GetClient().GetID(),
		pending.GetRedirectURI().String(),
		strings.Join(pending.GetRequestedScopes(), " "),
		form.Get("code_challenge"),
		form.Get("code_challenge_method"),
		pending.GetState(),
	}
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// signedInAsThemselves reports whether the token is a person's own sign-in to Marmot. Allowing an app is that person's decision: a token issued to an OAuth client cannot allow another client, since a client that could would stay connected after being revoked and could keep renewing itself, and neither can a token for anything other than a person.
func signedInAsThemselves(c *coreauth.Claims) bool {
	if c.ClientID != "" || c.GrantID != "" {
		return false
	}
	return c.PrincipalType == "" || c.PrincipalType == string(coreauth.PrincipalTypeUser)
}

// authorizeCompleteRequest is what the consent screen sends with Allow.
type authorizeCompleteRequest struct {
	// RequestID is the request_id /oauth/authorize/pending returned for the request the screen showed.
	RequestID string `json:"request_id"`
}

// issuer is the authorization server's issuer identifier, the same value the metadata document gives.
func (h *Handler) issuer(r *http.Request) string {
	root, _ := common.PublicRootURL(r, h.config)
	return root
}

// writeAuthorizeError writes fosite's error response and, when it is a redirect back to the client, adds the issuer as RFC 9207 asks, so a client talking to several servers can tell which one answered.
func (h *Handler) writeAuthorizeError(w http.ResponseWriter, r *http.Request, ar fosite.AuthorizeRequester, err error) {
	iw := &issuerAddingWriter{ResponseWriter: w, issuer: h.issuer(r)}
	// Read before fosite writes, since it adds the error to the same URL and the result no longer matches the client's registration
	if ar != nil && ar.IsRedirectURIValid() {
		target := *ar.GetRedirectURI()
		iw.target = &target
	}
	h.oauthProvider.WriteAuthorizeError(r.Context(), iw, ar, err)
}

// issuerAddingWriter adds iss to the Location of a redirect to the client's redirect URI just before the header is written.
type issuerAddingWriter struct {
	http.ResponseWriter
	issuer string
	target *url.URL
}

func (w *issuerAddingWriter) WriteHeader(status int) {
	if status >= 300 && status < 400 && w.target != nil {
		if loc, err := url.Parse(w.Header().Get("Location")); err == nil && loc.Scheme == w.target.Scheme && loc.Host == w.target.Host && loc.Path == w.target.Path {
			q := loc.Query()
			q.Set("iss", w.issuer)
			loc.RawQuery = q.Encode()
			w.Header().Set("Location", loc.String())
		}
	}
	w.ResponseWriter.WriteHeader(status)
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

	if !signedInAsThemselves(claims) {
		common.RespondError(w, http.StatusForbidden, "Only a person signed in to Marmot can allow an app")
		return
	}

	principal, err := coreauth.NewResolver(h.userService).Resolve(r.Context(), claims)
	if err != nil || principal.AsUser() == nil {
		common.RespondError(w, http.StatusUnauthorized, "Invalid token")
		return
	}
	usr := principal.AsUser()
	totpPending, err := common.TOTPEnrollmentPending(r.Context(), h.config, usr.ID, claims)
	if err != nil {
		common.RespondError(w, http.StatusServiceUnavailable, "Two-factor policy unavailable")
		return
	}
	if totpPending {
		common.RespondError(w, http.StatusUnauthorized, "Two-factor enrollment required")
		return
	}

	// This endpoint authenticates on its own rather than through WithAuth, so
	// the gate there does not cover it.
	if usr.MustChangePassword {
		common.RespondError(w, http.StatusForbidden, "Password change required")
		return
	}

	var body authorizeCompleteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil || body.RequestID == "" {
		common.RespondError(w, http.StatusBadRequest, "request_id is required")
		return
	}

	cookie, err := r.Cookie("oauth_session")
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, "No pending authorization")
		return
	}
	pending, err := h.oauthProvider.Store.GetPendingAuthorize(r.Context(), cookie.Value)
	if err != nil {
		if !errors.Is(err, marmotOAuth2.ErrNoRecord) {
			log.Error().Err(err).Msg("Failed to read pending OAuth authorize request")
		}
		common.RespondError(w, http.StatusBadRequest, "No pending authorization")
		return
	}

	// The cookie is replaced by every authorize this browser starts, so it can point at a newer request than the one on screen. Only the request the person was shown is approved.
	if subtle.ConstantTimeCompare([]byte(body.RequestID), []byte(pendingRequestID(cookie.Value, pending))) != 1 {
		common.RespondError(w, http.StatusConflict, "The request waiting for approval has changed")
		return
	}

	redirectURL, err := h.completePending(w, r, cookie.Value, usr.ID, usr.Username, claims.AuthMethod)
	if errors.Is(err, errSessionNotFound) {
		common.RespondError(w, http.StatusBadRequest, "No pending authorization")
		return
	}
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
		// Sent back with Allow, so the approval applies to this request even if the browser starts another one meanwhile.
		"request_id":   pendingRequestID(cookie.Value, pending),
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
