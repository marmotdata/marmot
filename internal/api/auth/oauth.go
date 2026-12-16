package auth

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	coreuser "github.com/marmotdata/marmot/internal/core/user"
	"github.com/rs/zerolog/log"
)

// @Summary Initiate OAuth login
// @Description Redirects the user to the OAuth provider for authentication
// @Tags auth
// @Produce json
// @Param provider path string true "OAuth provider (okta, google, github, etc.)"
// @Param step_up query string false "A ticket from POST /api/v1/auth/step-up/sso: asks the provider for a fresh sign-in to confirm it's the person who asked"
// @Success 307 {string} string "Temporary Redirect"
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAuthProviderLogin
// @Router /auth/{provider}/login [get]
func (h *Handler) handleOAuthLogin(w http.ResponseWriter, r *http.Request) {
	providerName := r.PathValue("provider")
	if providerName == "" {
		common.RespondError(w, http.StatusBadRequest, "Provider name is required")
		return
	}

	provider, exists := h.oauthManager.GetProvider(providerName)
	if !exists {
		common.RespondError(w, http.StatusNotFound, fmt.Sprintf("OAuth provider '%s' not configured", providerName))
		return
	}

	if ticket, ok := isStepUpRequest(r); ok {
		h.redirectStepUp(w, r, provider, ticket)
		return
	}
	// A sign-in started now is not the step-up an abandoned popup may have left a cookie for.
	h.clearCookie(w, r, stepUpCookie)

	state := generateRandomState()

	isSecure := h.cookiesAreSecure(r)

	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    state,
		Path:     "/auth",
		MaxAge:   int(time.Hour.Seconds()),
		Secure:   isSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	binding := coreauth.NewLoginBinding()
	h.setLoginBindingCookie(w, r, binding)
	http.Redirect(w, r, provider.GetAuthURL(state, binding), http.StatusTemporaryRedirect)
}

// @Summary Handle OAuth callback
// @Description Processes the OAuth callback from any provider
// @Tags auth
// @Produce json
// @Param provider path string true "OAuth provider (okta, google, github, etc.)"
// @Param code query string true "Authorization code"
// @Param state query string true "State parameter for CSRF protection"
// @Success 307 {string} string "Temporary Redirect"
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAuthProviderCallback
// @Router /auth/{provider}/callback [get]
func (h *Handler) handleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	providerName := r.PathValue("provider")
	if providerName == "" {
		common.RespondError(w, http.StatusBadRequest, "Provider name is required")
		return
	}

	provider, exists := h.oauthManager.GetProvider(providerName)
	if !exists {
		common.RespondError(w, http.StatusNotFound, fmt.Sprintf("OAuth provider '%s' not configured", providerName))
		return
	}

	stateCookie, err := r.Cookie(oauthStateCookie)
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, "State cookie not found")
		return
	}
	if r.URL.Query().Get("state") != stateCookie.Value {
		common.RespondError(w, http.StatusBadRequest, "State mismatch")
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		common.RespondError(w, http.StatusBadRequest, "Code not found")
		return
	}

	binding, ok := h.takeLoginBindingCookie(w, r)
	if !ok {
		common.RespondError(w, http.StatusBadRequest, "This sign-in was not started in this browser")
		return
	}

	if ticket := h.takeStepUpCookie(w, r); ticket != "" {
		h.finishStepUp(w, r, provider, ticket, code, binding)
		return
	}

	user, err := provider.HandleCallback(r.Context(), code, binding)
	if errors.Is(err, coreuser.ErrSignupDisabled) || errors.Is(err, coreuser.ErrUnverifiedInvitedEmail) || errors.Is(err, coreuser.ErrInviteExpired) {
		// Not a fault: the instance only admits invited people. The login page shows fixed text for this, so nothing from the provider reaches the page.
		log.Info().Err(err).Str("provider", providerName).Msg("Single sign-on refused for someone who was not invited")
		http.Redirect(w, r, "/login?error=not_invited", http.StatusTemporaryRedirect)
		return
	}
	if err != nil {
		log.Error().Err(err).Str("provider", providerName).Msg("Failed to handle OAuth callback")
		common.RespondError(w, http.StatusInternalServerError, "Authentication failed")
		return
	}

	if err := h.issueLoginHandoff(w, r, user.ID, coreauth.AuthMethodSSO); err != nil {
		log.Error().Err(err).Msg("Failed to issue login handoff")
		common.RespondError(w, http.StatusInternalServerError, "Failed to complete login")
		return
	}

	http.Redirect(w, r, "/auth/callback", http.StatusTemporaryRedirect)
}

const (
	oauthStateCookie = "oauth_state"
	// oauthBindingCookie keeps the PKCE verifier and nonce of the sign-in this browser started at a provider.
	oauthBindingCookie = "oauth_binding"
)

func (h *Handler) setLoginBindingCookie(w http.ResponseWriter, r *http.Request, b coreauth.LoginBinding) {
	h.setAuthCookie(w, r, oauthBindingCookie, b.Verifier+"."+b.Nonce, int(time.Hour.Seconds()))
}

// takeLoginBindingCookie returns the sign-in this browser started, clearing it so it is used once, and false when there is none.
func (h *Handler) takeLoginBindingCookie(w http.ResponseWriter, r *http.Request) (coreauth.LoginBinding, bool) {
	c, err := r.Cookie(oauthBindingCookie)
	if err != nil {
		return coreauth.LoginBinding{}, false
	}
	h.clearCookie(w, r, oauthBindingCookie)
	verifier, nonce, _ := strings.Cut(c.Value, ".")
	b := coreauth.LoginBinding{Verifier: verifier, Nonce: nonce}
	return b, b.Valid()
}

func (h *Handler) clearCookie(w http.ResponseWriter, r *http.Request, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/auth",
		MaxAge:   -1,
		Secure:   h.cookiesAreSecure(r),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func generateRandomState() string {
	b := make([]byte, 32)
	_, err := rand.Read(b)
	if err != nil {
		panic(fmt.Errorf("error generating random bytes: %w", err))
	}
	return base64.URLEncoding.EncodeToString(b)
}
