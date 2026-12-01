package users

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/mfa"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/rs/zerolog/log"
)

type UpdatePasswordRequest struct {
	// Required unless the account is waiting on a forced password change or the session was signed in within the last hour.
	CurrentPassword string `json:"current_password,omitempty"`
	NewPassword     string `json:"new_password" validate:"required,min=8"`
} // @name UpdatePasswordRequest

type LoginRequest struct {
	Username string `json:"username" validate:"required"`
	Password string `json:"password" validate:"required"`
} // @name LoginRequest

type TokenResponse struct {
	RequiresTOTP           bool   `json:"requires_totp,omitempty"`
	RequiresTOTPEnrollment bool   `json:"requires_totp_enrollment,omitempty"`
	MFAToken               string `json:"mfa_token,omitempty"`
	AccessToken            string `json:"access_token,omitempty"`
	TokenType              string `json:"token_type,omitempty"`
	ExpiresIn              int64  `json:"expires_in,omitempty"`
	RequiresPasswordChange bool   `json:"requires_password_change"`
} // @name TokenResponse

type OAuthLinkRequest struct {
	UserID         string                 `json:"user_id" validate:"required"`
	Provider       string                 `json:"provider" validate:"required"`
	ProviderUserID string                 `json:"provider_user_id" validate:"required"`
	UserInfo       map[string]interface{} `json:"user_info" validate:"required"`
} // @name OAuthLinkRequest

// @Summary Login user
// @Description Authenticate a user with username/email and password
// @Tags users
// @Accept json
// @Produce json
// @Param credentials body LoginRequest true "Login credentials"
// @Success 200 {object} TokenResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 400 {object} common.ErrorResponse
// @ID postUsersLogin
// @Router /api/v1/users/login [post]
func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var input LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	authenticatedUser, err := h.userService.Authenticate(r.Context(), input.Username, input.Password)
	if err != nil {
		// errors.Is, not ==: these are bare today, but the rest of core/user
		// wraps its sentinels and a value comparison would silently rot.
		if errors.Is(err, user.ErrInvalidPassword) || errors.Is(err, user.ErrUnauthorized) {
			common.RespondError(w, http.StatusUnauthorized, "Invalid credentials")
			return
		}
		if errors.Is(err, user.ErrPasswordSignInDisabled) {
			common.RespondError(w, http.StatusForbidden, "Password sign-in is turned off. Sign in with single sign-on.")
			return
		}
		log.Error().Err(err).Str("username", input.Username).Msg("Authentication failed")
		common.RespondError(w, http.StatusInternalServerError, "Authentication failed")
		return
	}

	h.completeLocalLogin(w, r, authenticatedUser)
}

func (h *Handler) completeLocalLogin(w http.ResponseWriter, r *http.Request, u *user.User) {
	if h.config.Auth.TOTP.Enabled {
		if h.mfa == nil {
			h.respondMFAError(w, mfa.ErrUnavailable)
			return
		}
		status, err := h.mfa.Status(r.Context(), u.ID)
		if err != nil {
			h.respondMFAError(w, err)
			return
		}
		purpose := ""
		switch {
		case u.MustChangePassword:
			purpose = mfa.PurposePasswordChange
		case status.Enabled:
			purpose = mfa.PurposeTOTP
		case h.config.Auth.TOTP.Required && status.Local:
			purpose = mfa.PurposeEnrollment
		}
		if purpose != "" {
			token, err := h.mfa.IssueChallenge(r.Context(), u.ID, purpose)
			if err != nil {
				h.respondMFAError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			common.RespondJSON(w, http.StatusOK, TokenResponse{MFAToken: token, RequiresTOTP: purpose == mfa.PurposeTOTP, RequiresTOTPEnrollment: purpose == mfa.PurposeEnrollment, RequiresPasswordChange: u.MustChangePassword})
			return
		}
	}
	h.issueSession(w, r, u)
}

func (h *Handler) issueSession(w http.ResponseWriter, r *http.Request, authenticatedUser *user.User) {
	theme := ""
	if authenticatedUser.Preferences != nil {
		if themeVal, ok := authenticatedUser.Preferences["theme"].(string); ok {
			theme = themeVal
		}
	}

	extraClaims := map[string]interface{}{
		"theme":       theme,
		"auth_method": "local",
	}

	token, err := h.authService.GenerateToken(r.Context(), authenticatedUser, extraClaims)
	if err != nil {
		log.Error().Err(err).Str("user_id", authenticatedUser.ID).Msg("Failed to generate token")
		common.RespondError(w, http.StatusInternalServerError, "Failed to generate token")
		return
	}

	response := TokenResponse{
		AccessToken:            token,
		TokenType:              "Bearer",
		ExpiresIn:              24 * 60 * 60,
		RequiresPasswordChange: authenticatedUser.MustChangePassword,
	}

	common.RespondJSON(w, http.StatusOK, response)
}

// @Summary Sign out
// @Description Revokes the bearer token the request is sent with, so a copy of it stops working before it expires. Only that token is revoked: the person's other sessions and API keys are untouched. A token that is already invalid has nothing left to revoke, so that is a 204 too.
// @Tags users
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postUsersSignOut
// @Router /api/v1/users/sign-out [post]
func (h *Handler) signOut(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	if err := h.authService.RevokeToken(r.Context(), token); err != nil && !errors.Is(err, auth.ErrInvalidToken) {
		log.Error().Err(err).Msg("Failed to revoke token on sign-out")
		common.RespondError(w, http.StatusInternalServerError, "Could not sign you out")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// @Summary Link OAuth account
// @Description Link an OAuth account to an existing user
// @Tags users
// @Accept json
// @Produce json
// @Param link body OAuthLinkRequest true "OAuth account link request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 "OK"
// @Failure 400 {object} common.ErrorResponse
// @ID postUsersOauthLink
// @Router /api/v1/users/oauth/link [post]
func (h *Handler) linkOAuthAccount(w http.ResponseWriter, r *http.Request) {
	var input OAuthLinkRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	err := h.userService.LinkOAuthAccount(r.Context(), input.UserID, input.Provider, input.ProviderUserID, input.UserInfo)
	if err != nil {
		log.Error().Err(err).
			Str("user_id", input.UserID).
			Str("provider", input.Provider).
			Msg("Failed to link OAuth account")
		common.RespondError(w, http.StatusInternalServerError, "Failed to link OAuth account")
		return
	}

	w.WriteHeader(http.StatusOK)
}

// @Summary Unlink OAuth account
// @Description Unlink an OAuth account from a user
// @Tags users
// @Accept json
// @Produce json
// @Param id path string true "User ID"
// @Param provider path string true "OAuth provider"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204 "No Content"
// @Failure 400 {object} common.ErrorResponse
// @ID deleteUsersOauthUnlinkIDProvider
// @Router /api/v1/users/oauth/unlink/{id}/{provider} [delete]
func (h *Handler) unlinkOAuthAccount(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/users/oauth/unlink/"), "/")
	if len(parts) != 2 {
		common.RespondError(w, http.StatusBadRequest, "Invalid path")
		return
	}

	userID := parts[0]
	provider := parts[1]

	err := h.userService.UnlinkOAuthAccount(r.Context(), userID, provider)
	if err != nil {
		log.Error().Err(err).
			Str("user_id", userID).
			Str("provider", provider).
			Msg("Failed to unlink OAuth account")
		common.RespondError(w, http.StatusInternalServerError, "Failed to unlink OAuth account")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// @Summary Sign a user out of all sessions
// @Description Rejects every token issued to the user before now. Their password and API keys are untouched, so this is the response to a leaked or overexposed token rather than a lost credential.
// @Tags users
// @Produce json
// @Param id path string true "User ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 404 {object} common.ErrorResponse
// @ID postUsersIDSignOutAll
// @Router /api/v1/users/sign-out-all/{id} [post]
func (h *Handler) signOutAllSessions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		http.NotFound(w, r)
		return
	}

	if err := h.userService.InvalidateSessions(r.Context(), id); err != nil {
		if errors.Is(err, user.ErrUserNotFound) {
			common.RespondError(w, http.StatusNotFound, "User not found")
			return
		}
		log.Error().Err(err).Str("user_id", id).Msg("Failed to invalidate sessions")
		common.RespondError(w, http.StatusInternalServerError, "Failed to sign out sessions")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// @Summary Update user password
// @Description Update current user's password. current_password is required unless the account is waiting on a forced password change or the session token was issued by a sign-in within the last hour, such as one from POST /api/v1/auth/step-up/password. A recent sign-in does not apply to API keys.
// @Tags users
// @Accept json
// @Produce json
// @Param request body UpdatePasswordRequest true "Password update request"
// @Security BearerAuth
// @Success 200 {object} TokenResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @ID postUsersUpdatePassword
// @Router /api/v1/users/update-password [post]
func (h *Handler) updatePassword(w http.ResponseWriter, r *http.Request) {
	var input UpdatePasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	usr, ok := common.GetAuthenticatedUser(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	// With two-factor on, a forced change belongs to the sign-in challenge, which still asks for the second factor afterwards.
	if h.config.Auth.TOTP.Enabled && usr.MustChangePassword {
		common.RespondError(w, http.StatusForbidden, "Sign in again to change your password")
		return
	}

	updatedUser, err := h.userService.UpdatePassword(r.Context(), usr.ID, input.CurrentPassword, input.NewPassword, user.PasswordChangeOptions{
		RecentSignIn: common.SignedInRecently(r, h.authService, time.Now()),
	})
	if err != nil {
		if respondUserError(w, err) {
			return
		}
		log.Error().Err(err).Str("user_id", usr.ID).Msg("Failed to update password")
		common.RespondError(w, http.StatusInternalServerError, "Failed to update password")
		return
	}

	h.issueSession(w, r, updatedUser)
}

// @Summary Require a local user to change their password at next login
// @Tags users
// @Produce json
// @Param id path string true "User ID"
// @Security BearerAuth
// @Success 204
// @Failure 403 {object} common.ErrorResponse
// @ID requirePasswordChange
// @Router /api/v1/users/password/require-change/{id} [post]
func (h *Handler) requirePasswordChange(w http.ResponseWriter, r *http.Request) {
	actor, ok := common.GetAuthenticatedUser(r.Context())
	id := r.PathValue("id")
	if !ok || actor.ID == id || h.mfa == nil {
		common.RespondError(w, 403, "Cannot require password change")
		return
	}
	target, err := h.userService.Get(r.Context(), id)
	if err != nil {
		common.RespondError(w, 404, "User not found")
		return
	}
	status, err := h.mfa.Status(r.Context(), id)
	if err != nil {
		h.respondMFAError(w, err)
		return
	}
	if !status.Local || len(target.Identities) > 0 {
		common.RespondError(w, 409, "Local password account required")
		return
	}
	if err := h.userService.RequirePasswordChange(r.Context(), id); err != nil {
		common.RespondError(w, 500, "Could not require password change")
		return
	}
	w.WriteHeader(204)
}
