package auth

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/mfa"
	"github.com/marmotdata/marmot/internal/core/user"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/marmotdata/marmot/internal/staticfiles"
	"github.com/rs/zerolog/log"
)

// Confirming it's you: a signed-in person proves who they are again before an action that needs a recent sign-in, such as approving a task's change. Every way through here ends in a session token minted exactly as a sign-in mints one, so the issue time the recent sign-in check reads is moved only by a genuine authentication.

const (
	// StepUpMethodPassword confirms with the account's password.
	StepUpMethodPassword = "password"
	// StepUpMethodSSO confirms by signing in again at a single sign-on provider.
	StepUpMethodSSO = "sso"

	// CodeWrongPassword answers a password that does not match. It is a 403, not a 401: the session that asked is still good.
	CodeWrongPassword = "wrong_password"
	// CodePasswordSignInOff answers a password confirmation when password sign-in is turned off for the person.
	CodePasswordSignInOff = "password_sign_in_off"
	// CodeWrongTOTP answers an authenticator or recovery code that does not match.
	CodeWrongTOTP = "wrong_totp"
	// CodeTOTPExpired answers an mfa_token that has expired, was already used or belongs to someone else: confirm with the password again.
	CodeTOTPExpired = "totp_expired"

	// stepUpCookie carries the step-up ticket from the provider redirect to its callback, and marks that callback as a step-up rather than a sign-in.
	stepUpCookie = "oauth_step_up"
	// stepUpDonePath is the page a step-up at a provider ends on.
	stepUpDonePath = "/auth/step-up/done"
)

// stepUpProviderOrder is the order providers are offered in. Marmot does not record which way a person last signed in, so the company's own identity provider comes first, then the rest in a fixed order, and a password last.
var stepUpProviderOrder = []string{"oidc", "google", "gitlab", "github", "slack"}

// StepUpMethod is one way the person can confirm it's them.
type StepUpMethod struct {
	// Type is password or sso.
	Type string `json:"type" enums:"password,sso"`
	// Provider is the sign-in provider an sso method goes through, such as oidc or google.
	Provider string `json:"provider,omitempty"`
	// Name is the provider's display name, as the operator configured it.
	Name string `json:"name,omitempty"`
} // @name StepUpMethod

// StepUpMethodsResponse lists the ways the person can confirm it's them, in the order to offer them.
type StepUpMethodsResponse struct {
	// Name is the person's display name.
	Name    string         `json:"name"`
	Methods []StepUpMethod `json:"methods"`
} // @name StepUpMethodsResponse

// StepUpPasswordRequest confirms with the account's password.
type StepUpPasswordRequest struct {
	Password string `json:"password"`
	// Handoff asks for the new session as a login handoff, redeemed at /auth/exchange, instead of in the response, so a sign-in window can leave it for the page that opened it.
	Handoff bool `json:"handoff,omitempty"`
} // @name StepUpPasswordRequest

// StepUpTokenResponse is the session token a confirmation issues in place of the one the person held, or, when the password was right and a second factor is due, the challenge to answer at /api/v1/auth/step-up/totp.
type StepUpTokenResponse struct {
	AccessToken string `json:"access_token,omitempty"`
	TokenType   string `json:"token_type,omitempty"`
	ExpiresIn   int64  `json:"expires_in,omitempty"`
	// RequiresTOTP says no session was issued yet: send an authenticator or recovery code with MFAToken.
	RequiresTOTP bool   `json:"requires_totp,omitempty"`
	MFAToken     string `json:"mfa_token,omitempty"`
} // @name StepUpTokenResponse

// StepUpTOTPRequest finishes a password confirmation with the second factor.
type StepUpTOTPRequest struct {
	MFAToken string `json:"mfa_token"`
	// Code is a six digit authenticator code or an unused recovery code.
	Code string `json:"code"`
	// Handoff asks for the new session as a login handoff, as in StepUpPasswordRequest.
	Handoff bool `json:"handoff,omitempty"`
} // @name StepUpTOTPRequest

// StepUpSSORequest starts a confirmation at a single sign-on provider.
type StepUpSSORequest struct {
	Provider string `json:"provider"`
	// ReturnTo is the path on this Marmot the sign-in comes back to, with step_up=done or the reason it failed added to its query. It must be a relative path on this origin. Without it the sign-in ends on /auth/step-up/done.
	ReturnTo string `json:"return_to,omitempty"`
} // @name StepUpSSORequest

// StepUpSSOResponse is where to send the browser to sign in again.
type StepUpSSOResponse struct {
	// URL is a path on this Marmot that redirects to the provider. Open it in a popup, or in this tab when the popup is blocked.
	URL string `json:"url"`
} // @name StepUpSSOResponse

// StepUpErrorResponse is a refused confirmation, with a code saying why.
type StepUpErrorResponse struct {
	Error string `json:"error"`
	// Code is wrong_password, password_sign_in_off, wrong_totp or totp_expired.
	Code string `json:"code,omitempty"`
} // @name StepUpErrorResponse

func (h *Handler) stepUpRoutes() []common.Route {
	withAuth := common.WithAuth(h.userService, h.authService, h.config)
	mfaLimits := *h.config
	mfaLimits.RateLimit.Enabled = true
	return []common.Route{
		{
			Path:       "/api/v1/auth/step-up/methods",
			Method:     http.MethodGet,
			Handler:    h.getStepUpMethods,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth},
		},
		{
			Path:    "/api/v1/auth/step-up/password",
			Method:  http.MethodPost,
			Handler: h.stepUpPassword,
			// The same budget as signing in with a password, counted per person.
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, common.WithRateLimit(h.config, 10, 60)},
		},
		{
			Path:    "/api/v1/auth/step-up/totp",
			Method:  http.MethodPost,
			Handler: h.stepUpTOTP,
			// The budget of the sign-in second factor, kept on even where rate limits are off; the TOTP service also locks the account after repeated failures.
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, common.WithRateLimit(&mfaLimits, 300, 60)},
		},
		{
			Path:       "/api/v1/auth/step-up/sso",
			Method:     http.MethodPost,
			Handler:    h.startStepUpSSO,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, common.WithRateLimit(h.config, 10, 60)},
		},
		{
			Path:    stepUpDonePath,
			Method:  http.MethodGet,
			Handler: h.handleStepUpDone,
		},
	}
}

// stepUpUser is the person asking to confirm it's them. Only a person's own web session can: an API key, a service account or a token issued to another client has no sign-in to refresh.
func stepUpUser(r *http.Request) (*user.User, bool) {
	p, ok := common.PrincipalFromContext(r.Context())
	if !ok || p == nil || p.Type() != coreauth.PrincipalTypeUser || p.AsUser() == nil {
		return nil, false
	}
	u := p.AsUser()
	if u.ID == "" || u.Username == "anonymous" {
		return nil, false
	}
	cred, ok := common.CredentialFromContext(r.Context())
	if !ok || cred.Type != coreauth.CredentialSession {
		return nil, false
	}
	return u, true
}

// stepUpMethods lists the ways u can confirm it's them: the providers switched on here that they have an identity at and that can demand a fresh sign-in, then their password when they can sign in with one.
func (h *Handler) stepUpMethods(r *http.Request, u *user.User) ([]StepUpMethod, error) {
	linked := make(map[string]bool, len(u.Identities))
	for _, id := range u.Identities {
		linked[id.Provider] = true
	}
	providers := h.oauthManager.GetProviders()
	order := append([]string(nil), stepUpProviderOrder...)
	var rest []string
	for t := range providers {
		if !contains(stepUpProviderOrder, t) {
			rest = append(rest, t)
		}
	}
	sort.Strings(rest)
	order = append(order, rest...)

	methods := []StepUpMethod{}
	for _, t := range order {
		p, ok := providers[t]
		if !ok || !linked[t] {
			continue
		}
		if _, ok := p.(coreauth.Reauthenticator); !ok {
			continue
		}
		methods = append(methods, StepUpMethod{Type: StepUpMethodSSO, Provider: t, Name: p.Name()})
	}
	password, err := h.userService.PasswordSignInAvailable(r.Context(), u.ID)
	if err != nil {
		return nil, err
	}
	if password {
		methods = append(methods, StepUpMethod{Type: StepUpMethodPassword})
	}
	return methods, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// @Summary List ways to confirm it's you
// @Description Lists the ways the signed-in person can confirm it's them before an action that needs a recent sign-in: the single sign-on providers they have an identity at, then their password when they can sign in with one. Marmot does not record which way they last signed in, so the order is fixed: the operator's own identity provider first, then the others, then a password. Needs a web session.
// @Tags auth
// @Produce json
// @Security BearerAuth
// @Success 200 {object} StepUpMethodsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @ID getAuthStepUpMethods
// @Router /api/v1/auth/step-up/methods [get]
func (h *Handler) getStepUpMethods(w http.ResponseWriter, r *http.Request) {
	caller, ok := stepUpUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Only a signed-in person can confirm it's them")
		return
	}
	u, err := h.userService.Get(r.Context(), caller.ID)
	if err != nil {
		log.Error().Err(err).Str("user_id", caller.ID).Msg("Failed to read the user to list step-up methods")
		common.RespondError(w, http.StatusInternalServerError, "Could not list the ways to confirm it's you")
		return
	}
	methods, err := h.stepUpMethods(r, u)
	if err != nil {
		log.Error().Err(err).Str("user_id", u.ID).Msg("Failed to list step-up methods")
		common.RespondError(w, http.StatusInternalServerError, "Could not list the ways to confirm it's you")
		return
	}
	name := u.Name
	if name == "" {
		name = u.Username
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, http.StatusOK, StepUpMethodsResponse{Name: name, Methods: methods})
}

// @Summary Confirm it's you with your password
// @Description Checks the signed-in person's password under the same rules and rate limit as signing in, and answers with a new session token issued exactly as a sign-in issues one. With handoff set it answers 204 and leaves the session as a login handoff to redeem at /auth/exchange instead. When signing in would ask this person for a second factor, it answers 200 with requires_totp and an mfa_token instead, and nothing is issued until /api/v1/auth/step-up/totp accepts a code. A wrong password is a 403 with code wrong_password, so the session that asked stays signed in.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body StepUpPasswordRequest true "The account's password"
// @Security BearerAuth
// @Success 200 {object} StepUpTokenResponse
// @Success 204 "Confirmed, with the session left as a login handoff"
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} StepUpErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @ID postAuthStepUpPassword
// @Router /api/v1/auth/step-up/password [post]
func (h *Handler) stepUpPassword(w http.ResponseWriter, r *http.Request) {
	caller, ok := stepUpUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Only a signed-in person can confirm it's them")
		return
	}
	var input StepUpPasswordRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil || input.Password == "" {
		common.RespondError(w, http.StatusBadRequest, "Enter your password")
		return
	}

	authenticated, err := h.userService.Authenticate(r.Context(), caller.Username, input.Password)
	switch {
	case errors.Is(err, user.ErrPasswordSignInDisabled):
		common.RespondJSON(w, http.StatusForbidden, StepUpErrorResponse{Error: "Password sign-in is turned off for you", Code: CodePasswordSignInOff})
		return
	case errors.Is(err, user.ErrInvalidPassword), errors.Is(err, user.ErrUnauthorized),
		err == nil && (authenticated == nil || authenticated.ID != caller.ID):
		common.RespondJSON(w, http.StatusForbidden, StepUpErrorResponse{Error: "That password is not right", Code: CodeWrongPassword})
		return
	case err != nil:
		log.Error().Err(err).Str("user_id", caller.ID).Msg("Failed to check a password to confirm it's them")
		common.RespondError(w, http.StatusInternalServerError, "Could not check your password")
		return
	}

	if h.stepUpChallenge(w, r, authenticated) {
		return
	}
	h.issueStepUp(w, r, authenticated, input.Handoff)
}

// stepUpChallenge answers in place of a session when a password sign-in by u would ask for a second factor, under the same rules, and reports whether it answered.
func (h *Handler) stepUpChallenge(w http.ResponseWriter, r *http.Request, u *user.User) bool {
	if !h.config.Auth.TOTP.Enabled {
		return false
	}
	if h.mfa == nil {
		common.RespondError(w, http.StatusServiceUnavailable, "Two-factor authentication is not available")
		return true
	}
	status, err := h.mfa.Status(r.Context(), u.ID)
	if err != nil {
		log.Error().Err(err).Str("user_id", u.ID).Msg("Failed to read the second factor to confirm it's them")
		common.RespondError(w, http.StatusInternalServerError, "Could not confirm it's you")
		return true
	}
	if !status.Enabled {
		return false
	}
	token, err := h.mfa.IssueChallenge(r.Context(), u.ID, mfa.PurposeTOTP)
	if err != nil {
		log.Error().Err(err).Str("user_id", u.ID).Msg("Failed to issue the second factor challenge to confirm it's them")
		common.RespondError(w, http.StatusInternalServerError, "Could not confirm it's you")
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, http.StatusOK, StepUpTokenResponse{RequiresTOTP: true, MFAToken: token})
	return true
}

// @Summary Finish confirming it's you with a second factor
// @Description Takes the mfa_token a password confirmation answered with and an authenticator or recovery code, checked and rate limited exactly as at sign-in, and then issues what the password confirmation would have: a session token, or with handoff a login handoff and 204. A wrong code is a 403 with code wrong_totp; an expired, used or someone else's mfa_token is a 403 with code totp_expired, so confirm with the password again. The session that asked stays signed in.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body StepUpTOTPRequest true "The challenge and the code"
// @Security BearerAuth
// @Success 200 {object} StepUpTokenResponse
// @Success 204 "Confirmed, with the session left as a login handoff"
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} StepUpErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID postAuthStepUpTotp
// @Router /api/v1/auth/step-up/totp [post]
func (h *Handler) stepUpTOTP(w http.ResponseWriter, r *http.Request) {
	caller, ok := stepUpUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Only a signed-in person can confirm it's them")
		return
	}
	var input StepUpTOTPRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil ||
		input.MFAToken == "" || input.Code == "" || len(input.MFAToken) > 256 || len(input.Code) > 128 {
		common.RespondError(w, http.StatusBadRequest, "Enter the code")
		return
	}
	if h.mfa == nil {
		common.RespondError(w, http.StatusServiceUnavailable, "Two-factor authentication is not available")
		return
	}
	id, err := h.mfa.VerifyLogin(r.Context(), input.MFAToken, input.Code)
	switch {
	case errors.Is(err, mfa.ErrInvalidCode):
		common.RespondJSON(w, http.StatusForbidden, StepUpErrorResponse{Error: "That code is not right", Code: CodeWrongTOTP})
		return
	case errors.Is(err, mfa.ErrInvalidChallenge), errors.Is(err, mfa.ErrNotEnabled), errors.Is(err, mfa.ErrNotLocal),
		err == nil && id != caller.ID:
		common.RespondJSON(w, http.StatusForbidden, StepUpErrorResponse{Error: "Confirm with your password again", Code: CodeTOTPExpired})
		return
	case errors.Is(err, mfa.ErrRateLimited):
		common.RespondError(w, http.StatusTooManyRequests, "Too many verification attempts")
		return
	case errors.Is(err, mfa.ErrUnavailable):
		common.RespondError(w, http.StatusServiceUnavailable, "Two-factor authentication is not available")
		return
	case err != nil:
		log.Error().Err(err).Str("user_id", caller.ID).Msg("Failed to check a second factor to confirm it's them")
		common.RespondError(w, http.StatusInternalServerError, "Could not check the code")
		return
	}
	u, err := h.userService.Get(r.Context(), id)
	if err != nil || !u.Active {
		common.RespondJSON(w, http.StatusForbidden, StepUpErrorResponse{Error: "Confirm with your password again", Code: CodeTOTPExpired})
		return
	}
	h.issueStepUp(w, r, u, input.Handoff)
}

// issueStepUp ends a confirmation with a session for u: a login handoff when asked for, otherwise a token in the response.
func (h *Handler) issueStepUp(w http.ResponseWriter, r *http.Request, authenticated *user.User, handoff bool) {
	if handoff {
		if err := h.issueLoginHandoff(w, r, authenticated.ID, coreauth.AuthMethodLocal); err != nil {
			log.Error().Err(err).Str("user_id", authenticated.ID).Msg("Failed to issue the handoff after confirming it's them")
			common.RespondError(w, http.StatusInternalServerError, "Could not confirm it's you")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	token, err := h.authService.GenerateToken(r.Context(), authenticated, sessionClaims(authenticated, coreauth.AuthMethodLocal))
	if err != nil {
		log.Error().Err(err).Str("user_id", authenticated.ID).Msg("Failed to issue a token after confirming it's them")
		common.RespondError(w, http.StatusInternalServerError, "Could not confirm it's you")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, http.StatusOK, StepUpTokenResponse{AccessToken: token, TokenType: "Bearer", ExpiresIn: 24 * 60 * 60})
}

// sessionClaims are the extra claims a Marmot sign-in puts in a session token.
func sessionClaims(u *user.User, authMethod string) map[string]interface{} {
	theme := ""
	if u.Preferences != nil {
		theme, _ = u.Preferences["theme"].(string)
	}
	return map[string]interface{}{"theme": theme, "auth_method": authMethod}
}

// @Summary Start confirming it's you at a single sign-on provider
// @Description Returns a path that sends the browser to the provider to sign in again, asking it for a fresh sign-in (prompt=login, max_age=0) where it supports that. The provider must be one the person has an identity at. The sign-in comes back to return_to with step_up=done, or with the reason it failed, or without return_to ends on /auth/step-up/done, which tells the opening window and closes; the new session is then redeemed at /auth/exchange. return_to must be a relative path on this origin. Signing in as anyone else is refused.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body StepUpSSORequest true "The provider"
// @Security BearerAuth
// @Success 200 {object} StepUpSSOResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @ID postAuthStepUpSso
// @Router /api/v1/auth/step-up/sso [post]
func (h *Handler) startStepUpSSO(w http.ResponseWriter, r *http.Request) {
	caller, ok := stepUpUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Only a signed-in person can confirm it's them")
		return
	}
	var input StepUpSSORequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil || input.Provider == "" {
		common.RespondError(w, http.StatusBadRequest, "Name the provider to sign in with")
		return
	}
	if input.ReturnTo != "" && !SafeReturnPath(input.ReturnTo) {
		common.RespondError(w, http.StatusBadRequest, "return_to must be a path on this Marmot")
		return
	}
	u, err := h.userService.Get(r.Context(), caller.ID)
	if err != nil {
		log.Error().Err(err).Str("user_id", caller.ID).Msg("Failed to read the user to start a step-up")
		common.RespondError(w, http.StatusInternalServerError, "Could not start signing in")
		return
	}
	methods, err := h.stepUpMethods(r, u)
	if err != nil {
		log.Error().Err(err).Str("user_id", u.ID).Msg("Failed to list step-up methods")
		common.RespondError(w, http.StatusInternalServerError, "Could not start signing in")
		return
	}
	offered := false
	for _, m := range methods {
		if m.Type == StepUpMethodSSO && m.Provider == input.Provider {
			offered = true
			break
		}
	}
	if !offered {
		common.RespondError(w, http.StatusForbidden, "You cannot confirm it's you with that provider")
		return
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		common.RespondError(w, http.StatusInternalServerError, "Could not start signing in")
		return
	}
	ticket := base64.RawURLEncoding.EncodeToString(buf)
	if err := h.oauthProvider.Store.PutStepUp(r.Context(), ticket, marmotOAuth2.StepUp{UserID: u.ID, Provider: input.Provider, ReturnTo: input.ReturnTo}); err != nil {
		log.Error().Err(err).Msg("Failed to store a step-up ticket")
		common.RespondError(w, http.StatusInternalServerError, "Could not start signing in")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, http.StatusOK, StepUpSSOResponse{
		URL: "/auth/" + url.PathEscape(input.Provider) + "/login?" + url.Values{"step_up": {ticket}}.Encode(),
	})
}

// redirectStepUp is the provider redirect for a step-up: it asks the provider for a fresh sign-in and keeps the ticket in a cookie for the callback.
func (h *Handler) redirectStepUp(w http.ResponseWriter, r *http.Request, provider coreauth.OAuthProvider, ticket string) {
	re, ok := provider.(coreauth.Reauthenticator)
	if !ok {
		common.RespondError(w, http.StatusNotFound, "This provider cannot confirm it's you")
		return
	}
	state := generateRandomState()
	h.setAuthCookie(w, r, oauthStateCookie, state, int(time.Hour.Seconds()))
	h.setAuthCookie(w, r, stepUpCookie, ticket, int(marmotOAuth2.StepUpTTL.Seconds()))
	binding := coreauth.NewLoginBinding()
	h.setLoginBindingCookie(w, r, binding)
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, re.ReauthURL(state, binding), http.StatusTemporaryRedirect)
}

func (h *Handler) setAuthCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly and SameSite are set, Secure follows the root URL so plain HTTP installs keep working
		Name:     name,
		Value:    value,
		Path:     "/auth",
		MaxAge:   maxAge,
		Secure:   h.cookiesAreSecure(r),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// takeStepUpCookie returns the step-up ticket a callback came back with, clearing it, or "" for an ordinary sign-in.
func (h *Handler) takeStepUpCookie(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(stepUpCookie)
	if err != nil || c.Value == "" {
		return ""
	}
	h.clearCookie(w, r, stepUpCookie)
	return c.Value
}

// Why a step-up at a provider failed, for the page that tells the opener.
const (
	stepUpDone      = "done"
	stepUpFailed    = "failed"
	stepUpOtherUser = "other_user"
	stepUpStale     = "stale"
)

// finishStepUp completes a step-up at the provider's callback. The provider must say the person signed in as the same Marmot user who asked, and recently; then they get a login handoff like any sign-in.
func (h *Handler) finishStepUp(w http.ResponseWriter, r *http.Request, provider coreauth.OAuthProvider, ticket, code string, binding coreauth.LoginBinding) {
	var returnTo string
	fail := func(reason string) {
		if returnTo != "" {
			http.Redirect(w, r, withStepUpOutcome(returnTo, reason), http.StatusTemporaryRedirect)
			return
		}
		http.Redirect(w, r, stepUpDonePath+"?"+url.Values{"error": {reason}}.Encode(), http.StatusTemporaryRedirect)
	}
	stepUp, err := h.oauthProvider.Store.TakeStepUp(r.Context(), ticket)
	if err != nil {
		if !errors.Is(err, marmotOAuth2.ErrNoRecord) {
			log.Error().Err(err).Msg("Failed to redeem a step-up ticket")
		}
		fail(stepUpFailed)
		return
	}
	// Checked again on the way out, since the ticket store is not where the path was vetted
	if SafeReturnPath(stepUp.ReturnTo) {
		returnTo = stepUp.ReturnTo
	}
	re, ok := provider.(coreauth.Reauthenticator)
	if !ok || stepUp.Provider != provider.Type() {
		fail(stepUpFailed)
		return
	}
	result, err := re.Reauthenticate(r.Context(), code, binding)
	if errors.Is(err, coreauth.ErrNotLinked) {
		log.Warn().Str("provider", provider.Type()).Str("user_id", stepUp.UserID).Msg("Refused a step-up: the provider account is linked to no Marmot user")
		fail(stepUpOtherUser)
		return
	}
	if err != nil {
		log.Warn().Err(err).Str("provider", provider.Type()).Str("user_id", stepUp.UserID).Msg("Step-up at the provider failed")
		fail(stepUpFailed)
		return
	}
	if result.User.ID != stepUp.UserID {
		log.Warn().Str("provider", provider.Type()).Str("user_id", stepUp.UserID).Msg("Refused a step-up: the provider signed in someone else")
		fail(stepUpOtherUser)
		return
	}
	if !result.User.Active {
		fail(stepUpFailed)
		return
	}
	if err := coreauth.CheckReauthTime(result.AuthTime, h.clock()); err != nil {
		log.Warn().Str("provider", provider.Type()).Str("user_id", stepUp.UserID).Time("auth_time", result.AuthTime).Msg("Refused a step-up: the provider did not ask for a fresh sign-in")
		fail(stepUpStale)
		return
	}
	if err := h.issueLoginHandoff(w, r, result.User.ID, coreauth.AuthMethodSSO); err != nil {
		log.Error().Err(err).Msg("Failed to issue the handoff for a step-up")
		fail(stepUpFailed)
		return
	}
	if returnTo != "" {
		http.Redirect(w, r, withStepUpOutcome(returnTo, stepUpDone), http.StatusTemporaryRedirect)
		return
	}
	http.Redirect(w, r, stepUpDonePath, http.StatusTemporaryRedirect)
}

// stepUpOutcomeParam is the query parameter a step-up's outcome comes back to return_to in: done, or why it failed.
const stepUpOutcomeParam = "step_up"

// returnPathPrefixes are where a step-up never returns to: the server's own endpoints, where a GET can start something.
var returnPathPrefixes = []string{"/api/", "/auth/", "/oauth/", "/mcp"}

// SafeReturnPath reports whether p is a path on this origin a step-up may send the browser back to. It must start with a single slash and carry no scheme, host, backslash or control character, and it must be a page of the app rather than one of the server's endpoints.
func SafeReturnPath(p string) bool {
	if p == "" || len(p) > 2048 || p[0] != '/' {
		return false
	}
	if len(p) > 1 && (p[1] == '/' || p[1] == '\\') {
		return false
	}
	for _, c := range p {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return false
		}
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return false
	}
	// A path that only decodes to a protocol relative one, such as /%2F/example.com
	if strings.HasPrefix(u.Path, "//") || strings.Contains(u.Path, "\\") {
		return false
	}
	lower := strings.ToLower(u.Path)
	for _, prefix := range returnPathPrefixes {
		if strings.HasPrefix(lower, prefix) || lower == strings.TrimSuffix(prefix, "/") {
			return false
		}
	}
	return true
}

// withStepUpOutcome adds the outcome to a path SafeReturnPath accepted, keeping its query and fragment.
func withStepUpOutcome(p, outcome string) string {
	base, fragment, hasFragment := strings.Cut(p, "#")
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	out := base + sep + stepUpOutcomeParam + "=" + url.QueryEscape(outcome)
	if hasFragment {
		out += "#" + fragment
	}
	return out
}

func (h *Handler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// stepUpDoneScript is constant so the page's CSP can allow it by hash. In a popup it tells the opener, on this origin only and on a same-origin BroadcastChannel in case a page on the way cut the opener, and closes; the opener redeems the handoff itself. When the popup was blocked and the sign-in ran in the tab, the page that started it left a path to return to in sessionStorage: this page then redeems the handoff and goes back.
const stepUpDoneScript = `
(function() {
	var error = "";
	try { error = new URLSearchParams(location.search).get("error") || ""; } catch (e) {}
	try { history.replaceState(null, "", location.pathname); } catch (e) {}
	var back = null;
	try { back = sessionStorage.getItem("marmot:step-up-return"); sessionStorage.removeItem("marmot:step-up-return"); } catch (e) {}
	if (back && back.charAt(0) === "/" && back.charAt(1) !== "/" && back.charAt(1) !== "\\") {
		if (error) { location.replace(back); return; }
		fetch("/auth/exchange", { method: "POST", credentials: "same-origin" }).then(function(r) {
			if (!r.ok) { throw new Error("exchange failed"); }
			return r.json();
		}).then(function(data) {
			if (data.access_token) { localStorage.setItem("jwt", data.access_token); }
		}).catch(function() {}).then(function() { location.replace(back); });
		return;
	}
	var msg = { type: "marmot:step-up", ok: !error, error: error };
	try { if (window.opener) { window.opener.postMessage(msg, location.origin); } } catch (e) {}
	try { var ch = new BroadcastChannel("marmot-step-up"); ch.postMessage(msg); ch.close(); } catch (e) {}
	window.close();
})();
`

var stepUpDoneCSP = "default-src 'none'; script-src " + staticfiles.ScriptHash([]byte(stepUpDoneScript)) + "; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var stepUpDoneTmpl = template.Must(template.New("stepup").Parse(`<!DOCTYPE html>
<html>
<head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Marmot</title></head>
<body>
<script>` + stepUpDoneScript + `</script>
</body>
</html>`))

func (h *Handler) handleStepUpDone(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", stepUpDoneCSP)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = stepUpDoneTmpl.Execute(w, nil)
}

// isStepUpRequest reports whether a provider redirect is the start of a step-up.
func isStepUpRequest(r *http.Request) (string, bool) {
	ticket := strings.TrimSpace(r.URL.Query().Get("step_up"))
	return ticket, ticket != ""
}
