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

// SetupRequest is the password to set and the code of the setup link that lets it, which a Marmot in its first minutes does without.
type SetupRequest struct {
	Code        string `json:"code,omitempty"`
	NewPassword string `json:"new_password"`
} // @name SetupRequest

func (h *Handler) setupRoute() common.Route {
	return common.Route{
		Path:    "/api/v1/users/setup",
		Method:  http.MethodPost,
		Handler: h.claimSetup,
		// Public, because nobody can sign in before it is used: the code is the credential, and without one Marmot has to be new and the page its own. Tries have no limit, as 256 bits cannot be guessed and behind Docker every caller has one address, so a limit would let any page or program keep the owner out.
	}
}

// @Summary Set the first password
// @Description Sets the first administrator's password and signs them in. It takes the code of a setup link, which works once, for 15 minutes. A new Marmot takes the password without a code for the first 30 minutes, from its own pages only. It answers 404 once the password is set, and 409 without a code once somebody else is an administrator.
// @Tags users
// @Accept json
// @Produce json
// @Param body body SetupRequest true "The new password, and the code if there is one"
// @Success 200 {object} TokenResponse
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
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
	address, forwardedFor := common.Origin(r)
	var id string
	var err error
	switch {
	case req.Code != "":
		id, err = h.setup.Claim(r.Context(), req.Code, req.NewPassword)
	case !h.config.FirstVisitorSetup():
		err = user.ErrSetupClosed
	default:
		if refused := common.CheckOwnPage(r, h.config.Server.RootURL); refused != nil {
			log.Warn().Err(refused).Str("address", address).Str("forwarded_for", forwardedFor).Msg("Refused to set the first administrator's password")
			common.RespondError(w, http.StatusForbidden, "Marmot does not know this address as its own, so it needs a setup link. Get one with: "+h.config.Auth.SetupLinkCommand)
			return
		}
		id, err = h.setup.ClaimOpen(r.Context(), req.NewPassword)
	}
	switch {
	case errors.Is(err, user.ErrSetupDone):
		common.RespondError(w, http.StatusNotFound, "Marmot is already set up. Sign in instead.")
		return
	case errors.Is(err, user.ErrSetupOtherAdmin):
		common.RespondError(w, http.StatusConflict, "Someone else is an administrator now, so the password was not set. Sign in with your own account, or get a setup link for admin with: "+h.config.Auth.SetupLinkCommand)
		return
	case errors.Is(err, user.ErrSetupCode):
		common.RespondError(w, http.StatusGone, "This setup link does not work any more. Get a new one with: "+h.config.Auth.SetupLinkCommand)
		return
	case errors.Is(err, user.ErrSetupClosed):
		common.RespondError(w, http.StatusGone, "Setting the first password needs a setup link. Get one with: "+h.config.Auth.SetupLinkCommand)
		return
	case err != nil:
		if respondUserError(w, err) {
			return
		}
		log.Error().Err(err).Msg("Failed to set the first password")
		common.RespondError(w, http.StatusInternalServerError, "The password could not be set")
		return
	}
	log.Info().Bool("setup_link", req.Code != "").Str("address", address).Str("forwarded_for", forwardedFor).Msg("The first administrator's password was set")
	u, err := h.userService.Get(r.Context(), id)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the first administrator")
		common.RespondError(w, http.StatusInternalServerError, "The password is set. Sign in with it.")
		return
	}
	// Same path as a password sign-in, so a required second factor is enrolled before any session.
	h.completeLocalLogin(w, r, u)
}
