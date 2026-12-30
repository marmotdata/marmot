package ui

import (
	"net/http"
	"slices"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	config               *config.Config
	encryptionConfigured bool
	setup                *user.Setup
	otherSignIn          bool
}

func NewHandler(config *config.Config, encryptionConfigured bool) *Handler {
	return &Handler{
		config:               config,
		encryptionConfigured: encryptionConfigured,
	}
}

// WithSetup has the configuration name the command for a setup link while the first administrator has no password. otherSignIn says that people can get in without a password.
func (h *Handler) WithSetup(s *user.Setup, otherSignIn bool) *Handler {
	h.setup, h.otherSignIn = s, otherSignIn
	return h
}

func (h *Handler) Routes() []common.Route {
	return []common.Route{
		{
			Path:    "/api/v1/ui/config",
			Method:  http.MethodGet,
			Handler: h.getUIConfig,
		},
	}
}

type UIConfigResponse struct {
	Banner               BannerResponse `json:"banner"`
	EncryptionConfigured bool           `json:"encryption_configured"`
	AllowUnencrypted     bool           `json:"allow_unencrypted"`
	DefaultLanguage      string         `json:"default_language"`
	// SetupCommand prints a setup link, and is given only while the first administrator has no password and needs one.
	SetupCommand string `json:"setup_command,omitempty"`
	// SetupRequired is true when nobody at all can get in before the setup link is used.
	SetupRequired bool `json:"setup_required,omitempty"`
	// SetupPage is given only while admin_missing is true. It is open when the password can be set without a link, expired when the time to do so is over, and address when it cannot be at the address of this request.
	SetupPage string `json:"setup_page,omitempty" enums:"open,expired,address"`
	// AdminMissing is true while the first administrator has no password and nobody else is an active administrator.
	AdminMissing bool `json:"admin_missing,omitempty"`
	// SignInHosts has which of the hosted AI clients the console offers may be signed in from, so that it says when an admin has to allow one first. Other allowed hosts are not told.
	SignInHosts []string `json:"sign_in_hosts" example:"claude.ai"`
} // @name UIConfigResponse

type BannerResponse struct {
	Enabled     bool   `json:"enabled"`
	Dismissible bool   `json:"dismissible"`
	Variant     string `json:"variant"`
	Message     string `json:"message"`
	ID          string `json:"id"`
} // @name BannerResponse

// @Summary Get UI configuration
// @Description Get UI configuration including banner settings
// @Tags ui
// @Produce json
// @Success 200 {object} UIConfigResponse
// @ID getUIConfig
// @Router /api/v1/ui/config [get]
func (h *Handler) getUIConfig(w http.ResponseWriter, r *http.Request) {
	response := UIConfigResponse{
		Banner: BannerResponse{
			Enabled:     h.config.UI.Banner.Enabled,
			Dismissible: h.config.UI.Banner.Dismissible,
			Variant:     h.config.UI.Banner.Variant,
			Message:     h.config.UI.Banner.Message,
			ID:          h.config.UI.Banner.ID,
		},
		EncryptionConfigured: h.encryptionConfigured,
		// allow_unencrypted only means plaintext storage when no key is set, since a configured key always encrypts
		AllowUnencrypted: h.config.Server.AllowUnencrypted && h.config.Server.EncryptionKey == "",
		DefaultLanguage:  h.config.UI.DefaultLanguage,
		SignInHosts:      []string{},
	}
	for _, host := range []string{"claude.ai", "www.cursor.com"} {
		allowed := h.config.Auth.DCR.AllowedRedirectHosts
		if slices.Contains(allowed, host) || slices.Contains(allowed, host+":443") {
			response.SignInHosts = append(response.SignInHosts, host)
		}
	}

	if h.setup != nil {
		pending, err := h.setup.Pending(r.Context())
		if err != nil {
			log.Error().Err(err).Msg("Failed to check whether Marmot is set up")
		}
		if pending {
			response.SetupCommand = h.config.Auth.SetupLinkCommand
			alone, err := h.setup.Alone(r.Context())
			if err != nil {
				log.Error().Err(err).Msg("Failed to check for other accounts")
			}
			response.SetupRequired = alone && !h.otherSignIn
			response.AdminMissing, err = h.setup.AdminMissing(r.Context())
			if err != nil {
				log.Error().Err(err).Msg("Failed to check for an administrator")
			}
			response.SetupPage = h.setupPage(r)
		}
	}

	common.RespondJSON(w, http.StatusOK, response)
}

func (h *Handler) setupPage(r *http.Request) string {
	if !h.config.FirstVisitorSetup() {
		return ""
	}
	left, known, err := h.setup.Open(r.Context())
	switch {
	case err != nil:
		log.Error().Err(err).Msg("Failed to check whether the setup page is open")
		return ""
	case !known:
		return ""
	case left <= 0:
		return "expired"
	case !common.PageMayPost(r, h.config.Server.RootURL):
		return "address"
	}
	return "open"
}
