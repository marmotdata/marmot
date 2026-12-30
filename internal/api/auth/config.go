package auth

import (
	"net/http"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
)

type AuthConfig struct {
	TOTPEnabled      bool     `json:"totp_enabled,omitempty"`
	TOTPRequired     bool     `json:"totp_required,omitempty"`
	EnabledProviders []string `json:"enabled_providers"`
	// ProviderNames has what to call an enabled provider, by its type, where the configuration names it.
	ProviderNames map[string]string `json:"provider_names,omitempty"`
} // @name AuthConfig

// @Summary Get auth configuration
// @Description Returns the enabled auth providers without sensitive data
// @Tags auth
// @Produce json
// @Success 200 {object} AuthConfig
// @ID getAuthProviders
// @Router /auth-providers [get]
func (h *Handler) getAuthConfig(w http.ResponseWriter, r *http.Request) {
	config := AuthConfig{
		EnabledProviders: h.oauthManager.GetProviderNames(),
		TOTPEnabled:      h.config.Auth.TOTP.Enabled,
		TOTPRequired:     h.config.Auth.TOTP.Required,
	}

	// The other types are brands, whose own names people know them by
	if oidc := h.config.Auth.GenericOIDC; oidc != nil && strings.TrimSpace(oidc.Name) != "" && slices.Contains(config.EnabledProviders, "generic_oidc") {
		config.ProviderNames = map[string]string{"generic_oidc": strings.TrimSpace(oidc.Name)}
	}

	common.RespondJSON(w, http.StatusOK, config)
}

// SSOProvider is an admin-facing view of a configured SSO provider.
type SSOProvider struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	IssuerURL string `json:"issuer_url,omitempty"`
	// Enabled is false when an administrator has switched the provider off in Settings.
	Enabled bool `json:"enabled"`
} // @name SSOProvider

type ssoProvidersResponse struct {
	Providers []SSOProvider `json:"providers"`
} // @name SSOProvidersResponse

// @Summary List configured SSO providers (admin)
// @Description Read-only view of SSO providers wired via server config. Editing is done in config.yaml.
// @Tags auth
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} ssoProvidersResponse
// @ID getSsoProviders
// @Router /api/v1/sso-providers [get]
func (h *Handler) getSSOProviders(w http.ResponseWriter, r *http.Request) {
	out := ssoProvidersResponse{Providers: []SSOProvider{}}
	for _, p := range h.oauthManager.AllProviders() {
		item := SSOProvider{Type: p.Type(), Name: p.Name(), Enabled: h.oauthManager.Enabled(p.Type())}
		if ip, ok := p.(coreauth.IssuerProvider); ok {
			item.IssuerURL = ip.IssuerURL()
		}
		out.Providers = append(out.Providers, item)
	}
	common.RespondJSON(w, http.StatusOK, out)
}
