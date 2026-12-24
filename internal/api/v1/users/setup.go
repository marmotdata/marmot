package users

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/user"
)

// WithSetup lets the first administrator's password be set with a setup link. Without it the route answers 404.
func (h *Handler) WithSetup(s *user.Setup) *Handler {
	h.setup = s
	return h
}

// SetupRequest is the code of a setup link and the password it sets.
type SetupRequest struct {
	Code        string `json:"code"`
	NewPassword string `json:"new_password"`
} // @name SetupRequest

func (h *Handler) setupRoute() common.Route {
	return common.Route{
		Path:    "/api/v1/users/setup",
		Method:  http.MethodPost,
		Handler: h.claimSetup,
		// Public, because nobody can sign in before it is used: the code is the credential. Tries have no limit, as 256 bits cannot be guessed and behind Docker every caller has one address, so a limit would let any page or program keep the owner out.
	}
}

// @Summary Set the first password
// @Description Sets the first administrator's password with the code of a setup link and signs them in. The code works once, for 15 minutes. Only a Marmot started with auth.setup_link has this, until the password is set.
// @Tags users
// @Accept json
// @Produce json
// @Param body body SetupRequest true "The code and the new password"
// @Success 200 {object} TokenResponse
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 410 {object} common.ErrorResponse
// @ID postUsersSetup
// @Router /api/v1/users/setup [post]
func (h *Handler) claimSetup(w http.ResponseWriter, r *http.Request) {
	if h.setup == nil {
		common.RespondError(w, http.StatusNotFound, "This Marmot is not set up with a link")
		return
	}
	var req SetupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	id, err := h.setup.Claim(r.Context(), req.Code, req.NewPassword)
	switch {
	case errors.Is(err, user.ErrSetupDone):
		common.RespondError(w, http.StatusNotFound, "Marmot is already set up. Sign in instead.")
		return
	case errors.Is(err, user.ErrSetupCode):
		common.RespondError(w, http.StatusGone, "This setup link does not work any more. Get a new one with: "+h.config.Auth.SetupLinkCommand)
		return
	case err != nil:
		if respondUserError(w, err) {
			return
		}
		log.Error().Err(err).Msg("Failed to set the first password")
		common.RespondError(w, http.StatusInternalServerError, "The password could not be set")
		return
	}
	log.Info().Msg("The first administrator's password was set with a setup link")
	u, err := h.userService.Get(r.Context(), id)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the first administrator")
		common.RespondError(w, http.StatusInternalServerError, "The password is set. Sign in with it.")
		return
	}
	// Same path as a password sign-in, so a required second factor is enrolled before any session.
	h.completeLocalLogin(w, r, u)
}
