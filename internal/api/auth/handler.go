package auth

import (
	"net/http"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/mfa"
	"github.com/marmotdata/marmot/internal/core/user"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	authService   auth.Service
	userService   user.Service
	oauthManager  *auth.OAuthManager
	oauthProvider *marmotOAuth2.Provider
	config        *config.Config
	// now is the clock a step-up's freshness is judged by; nil is the wall clock.
	now func() time.Time
	mfa *mfa.Service
}

// WithMFA lets a password step-up ask for the second factor a password sign-in would.
func (h *Handler) WithMFA(s *mfa.Service) *Handler {
	h.mfa = s
	return h
}

func NewHandler(authService auth.Service, oauthManager *auth.OAuthManager, userService user.Service, config *config.Config, oauthProvider *marmotOAuth2.Provider) *Handler {
	return &Handler{
		authService:   authService,
		userService:   userService,
		oauthManager:  oauthManager,
		oauthProvider: oauthProvider,
		config:        config,
	}
}

// cookiesAreSecure reports whether the cookies this handler sets should carry
// the Secure flag. It follows the configured root URL rather than a forwarded
// header, so a proxy that forgets to set one does not silently downgrade them.
func (h *Handler) cookiesAreSecure(r *http.Request) bool {
	if root := h.config.Server.RootURL; root != "" {
		return strings.HasPrefix(root, "https://")
	}
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

func (h *Handler) Routes() []common.Route {
	return append(h.stepUpRoutes(), []common.Route{
		{
			Path:    "/.well-known/oauth-protected-resource",
			Method:  http.MethodGet,
			Handler: h.handleProtectedResourceMetadata,
		},
		{
			Path:    "/.well-known/oauth-authorization-server",
			Method:  http.MethodGet,
			Handler: h.handleASMetadata,
		},
		{
			Path:    "/auth-providers",
			Method:  http.MethodGet,
			Handler: h.getAuthConfig,
		},
		{
			Path:    "/api/v1/sso-providers",
			Method:  http.MethodGet,
			Handler: h.getSSOProviders,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
			},
		},
		{
			Path:    "/auth/callback",
			Method:  http.MethodGet,
			Handler: h.handleAuthCallback,
		},
		{
			Path:    "/auth/exchange",
			Method:  http.MethodPost,
			Handler: h.handleLoginExchange,
		},
		{
			Path:    "/auth/{provider}/login",
			Method:  http.MethodGet,
			Handler: h.handleOAuthLogin,
		},
		{
			Path:    "/auth/{provider}/callback",
			Method:  http.MethodGet,
			Handler: h.handleOAuthCallback,
		},
		{
			Path:    "/oauth/authorize",
			Method:  http.MethodGet,
			Handler: h.handleAuthorize,
		},
		{
			Path:    "/oauth/register",
			Method:  http.MethodPost,
			Handler: h.handleDCR,
			// Registration is unauthenticated, so it is limited per address when rate limiting is on; the store caps what is left behind either way.
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithRateLimit(h.config, 20, 60),
			},
		},
		{
			Path:    "/oauth/authorize/complete",
			Method:  http.MethodPost,
			Handler: h.handleAuthorizeComplete,
		},
		{
			Path:    "/oauth/authorize/pending",
			Method:  http.MethodGet,
			Handler: h.handleAuthorizePending,
		},
		{
			Path:    "/oauth/authorize/cancel",
			Method:  http.MethodPost,
			Handler: h.handleAuthorizeCancel,
		},
		{
			Path:    "/oauth/token",
			Method:  http.MethodPost,
			Handler: h.handleToken,
		},
		{
			Path:    "/api/v1/users/me/connected-apps",
			Method:  http.MethodGet,
			Handler: h.listConnectedApps,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
			},
		},
		{
			Path:    "/api/v1/users/me/connected-apps/{client_id}",
			Method:  http.MethodDelete,
			Handler: h.revokeConnectedApp,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
			},
		},
	}...)
}
