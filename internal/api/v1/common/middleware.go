package common

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/mfa"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
)

// globalK8sValidator is set once at server startup for SA token auth.
var globalK8sValidator *K8sTokenValidator

// SetK8sTokenValidator registers the K8s token validator for use by WithAuth.
func SetK8sTokenValidator(v *K8sTokenValidator) {
	globalK8sValidator = v
}

var globalOAuthManager *auth.OAuthManager

// SetOAuthManager registers the OAuthManager for OIDC token exchange in WithAuth.
func SetOAuthManager(m *auth.OAuthManager) {
	globalOAuthManager = m
}

var globalServiceAccountService serviceaccount.Service

var globalTOTPService *mfa.Service

func SetTOTPService(svc *mfa.Service) { globalTOTPService = svc }

// TOTPEnrollmentPending checks the current server policy against the stored
// factor. SSO sessions and API keys use their own authentication contracts.
func TOTPEnrollmentPending(ctx context.Context, cfg *config.Config, id string, claims *auth.Claims) (bool, error) {
	if !cfg.Auth.TOTP.Required || claims.AuthMethod == auth.AuthMethodSSO {
		return false, nil
	}
	if globalTOTPService == nil {
		return false, mfa.ErrUnavailable
	}
	status, err := globalTOTPService.Status(ctx, id)
	return status.Local && !status.Enabled, err
}

// SetServiceAccountService registers the SA service so WithAuth can fall through to SA key validation.
func SetServiceAccountService(svc serviceaccount.Service) {
	globalServiceAccountService = svc
}

var globalAudience auth.AudienceResolver

// SetAudienceResolver registers what says what a channel's audience may do. Until it is set, a chat token for a channel is refused.
func SetAudienceResolver(a auth.AudienceResolver) { globalAudience = a }

// currentAudience is the registered resolver at the time of each request, since routes may be built before it is registered.
type currentAudience struct{}

func (currentAudience) Audience(ctx context.Context, teamID string) (auth.Principal, error) {
	if globalAudience == nil {
		return nil, auth.ErrAudience
	}
	return globalAudience.Audience(ctx, teamID)
}

// LastSeenToucher records that a member made a request; it throttles its own writes.
type LastSeenToucher interface {
	Touch(userID string)
}

var globalLastSeen LastSeenToucher

// SetLastSeenTracker registers where WithAuth records members' activity.
func SetLastSeenTracker(t LastSeenToucher) {
	globalLastSeen = t
}

// recordLastSeen notes the activity of members signed in as themselves. The anonymous user is shared by everyone, so it is not anybody's activity.
func recordLastSeen(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if t := globalLastSeen; t != nil && !isNotActivity(r.Context()) {
			if u, ok := r.Context().Value(UserContextKey).(*user.User); ok && u.ID != "" && u.Username != "anonymous" {
				t.Touch(u.ID)
			}
		}
		next(w, r)
	}
}

// UpdatePasswordPath is the route passwordChangeGate exempts. RegisterRoutes
// registers the handler under it, so that drift between the two cannot lock a
// user with a pending change out of the only endpoint that can clear it.
const UpdatePasswordPath = "/api/v1/users/update-password" //nolint:gosec // G101: a route path, not a credential

// RequireJWTSession keeps API keys and exchanged IdP tokens out of interactive account changes.
// An empty method accepts any signed Marmot JWT; "local" requires a local login session.
func RequireJWTSession(method string) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			cred, ok := CredentialFromContext(r.Context())
			if !ok || cred.Type != auth.CredentialSession || (method != "" && cred.AuthMethod != method) {
				RespondError(w, http.StatusForbidden, "Interactive session required")
				return
			}
			next(w, r)
		}
	}
}

// passwordChangeGate blocks every request from a user whose
// must_change_password is still set, except the password change itself.
// Without it the forced change would only exist in the login UI: a token
// obtained with an initial password would work on the whole API without the
// password ever being changed.
func passwordChangeGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := r.Context().Value(UserContextKey).(*user.User)
		// Every route is registered under a trailing-slash variant too, so the
		// exemption has to match the same two spellings the mux does.
		if ok && u.MustChangePassword && strings.TrimSuffix(r.URL.Path, "/") != UpdatePasswordPath {
			RespondError(w, http.StatusForbidden, "Password change required")
			return
		}
		next(w, r)
	}
}

// WithAuth middleware handles API key, JWT, and K8s ServiceAccount token authentication.
func WithAuth(userService user.Service, authService auth.Service, cfg *config.Config) func(http.HandlerFunc) http.HandlerFunc {
	resolver := auth.NewResolver(userService, auth.WithAudience(currentAudience{}))
	k8sValidator := globalK8sValidator
	return func(next http.HandlerFunc) http.HandlerFunc {
		next = passwordChangeGate(next)
		next = recordLastSeen(next)
		return func(w http.ResponseWriter, r *http.Request) {
			apiKey := r.Header.Get("X-API-Key")

			if apiKey != "" {
				u, err := userService.ValidateAPIKey(r.Context(), apiKey)
				if err == nil {
					ctx := setPrincipalContext(r.Context(), auth.NewUserPrincipal(u))
					ctx = withCredential(ctx, auth.Credential{Type: auth.CredentialUserAPIKey, Lookup: user.APIKeyLookup(apiKey)})
					next(w, r.WithContext(ctx))
					return
				}

				if errors.Is(err, user.ErrUserInactive) {
					setWWWAuthenticate(w, r, cfg)
					RespondError(w, http.StatusUnauthorized, "User account is inactive")
					return
				}

				if errors.Is(err, user.ErrInvalidAPIKey) {
					if principal, ok := serviceAccountPrincipal(r.Context(), apiKey); ok {
						ctx := setPrincipalContext(r.Context(), principal)
						ctx = withCredential(ctx, auth.Credential{Type: auth.CredentialServiceAccountAPIKey, Lookup: serviceaccount.APIKeyLookup(apiKey)})
						next(w, r.WithContext(ctx))
						return
					}
				}

				log.Debug().Err(err).
					Str("endpoint", r.URL.Path).
					Str("method", r.Method).
					Msg("Failed to validate API key")
				setWWWAuthenticate(w, r, cfg)
				RespondError(w, http.StatusUnauthorized, "Invalid API key")
				return
			}

			authHeader := r.Header.Get("Authorization")
			if authHeader != "" && strings.HasPrefix(authHeader, "Bearer ") {
				tokenString := strings.TrimPrefix(authHeader, "Bearer ")

				// Try JWT validation first
				claims, err := authService.ValidateToken(r.Context(), tokenString)
				if err == nil {
					p, err := resolver.Resolve(r.Context(), claims)
					if err != nil {
						setWWWAuthenticate(w, r, cfg)
						if errors.Is(err, auth.ErrUserInactive) {
							RespondError(w, http.StatusUnauthorized, "User account is inactive")
						} else {
							RespondError(w, http.StatusUnauthorized, "Invalid token")
						}
						return
					}
					if p.AsUser() != nil {
						pending, gateErr := TOTPEnrollmentPending(r.Context(), cfg, p.ID(), claims)
						if gateErr != nil {
							RespondError(w, http.StatusServiceUnavailable, "Two-factor policy unavailable")
							return
						}
						if pending {
							RespondError(w, http.StatusUnauthorized, "Two-factor enrollment required")
							return
						}
					}
					if auth.IsNarrowed(p) && !openToChannels(r, p) {
						RespondError(w, http.StatusForbidden, "This is not available in a channel. Ask in a direct message or open Marmot")
						return
					}
					kind := auth.CredentialSession
					if claims.ClientID == auth.ChatClientID {
						kind = auth.CredentialChat
						if !chatMay(r) {
							RespondError(w, http.StatusForbidden, "This is only done in Marmot itself")
							return
						}
					}
					ctx := setPrincipalContext(r.Context(), p)
					ctx = withCredential(ctx, auth.Credential{Type: kind, AuthMethod: claims.AuthMethod})
					next(w, r.WithContext(ctx))
					return
				}
				// A Marmot token that verified but was signed out is not retried as anything else. One whose sign-out state could not be read is refused with a 500, since a 401 would send the client round a sign-in that cannot help.
				if errors.Is(err, auth.ErrTokenCheck) {
					log.Error().Err(err).Str("endpoint", r.URL.Path).Msg("Failed to check token sign-out")
					RespondError(w, http.StatusInternalServerError, "Could not check your sign-in")
					return
				}
				// Nor is a chat token, which must not be sent on to anything that would check it elsewhere.
				if errors.Is(err, auth.ErrTokenRevoked) || errors.Is(err, auth.ErrChatToken) {
					setWWWAuthenticate(w, r, cfg)
					RespondError(w, http.StatusUnauthorized, "Invalid token")
					return
				}

				// Try K8s ServiceAccount token validation
				if k8sValidator != nil {
					ns, sa, k8sErr := k8sValidator.Validate(r.Context(), tokenString)
					if k8sErr == nil && sa == cfg.Operator.ServiceAccount && ns == cfg.Operator.Namespace {
						log.Debug().
							Str("namespace", ns).
							Str("service_account", sa).
							Str("endpoint", r.URL.Path).
							Msg("Authenticated via K8s ServiceAccount token")
						ctx := setPrincipalContext(r.Context(), auth.NewOperatorPrincipal())
						ctx = withCredential(ctx, auth.Credential{Type: auth.CredentialKubernetes})
						next(w, r.WithContext(ctx))
						return
					}
				}

				if oauthMgr := globalOAuthManager; oauthMgr != nil {
					if exchUser := tryOIDCExchange(r.Context(), oauthMgr, tokenString); exchUser != nil {
						if !exchUser.Active {
							setWWWAuthenticate(w, r, cfg)
							RespondError(w, http.StatusUnauthorized, "User account is inactive")
							return
						}
						log.Debug().
							Str("user_id", exchUser.ID).
							Str("endpoint", r.URL.Path).
							Msg("Authenticated via OIDC token exchange")
						ctx := setPrincipalContext(r.Context(), auth.NewUserPrincipal(exchUser))
						ctx = withCredential(ctx, auth.Credential{Type: auth.CredentialOIDC})
						next(w, r.WithContext(ctx))
						return
					}
				}

				// Fall back to API key in Bearer header, then to a service-account key
				u, err := userService.ValidateAPIKey(r.Context(), tokenString)
				if err == nil {
					ctx := setPrincipalContext(r.Context(), auth.NewUserPrincipal(u))
					ctx = withCredential(ctx, auth.Credential{Type: auth.CredentialUserAPIKey, Lookup: user.APIKeyLookup(tokenString)})
					next(w, r.WithContext(ctx))
					return
				}

				if errors.Is(err, user.ErrUserInactive) {
					setWWWAuthenticate(w, r, cfg)
					RespondError(w, http.StatusUnauthorized, "User account is inactive")
					return
				}

				if errors.Is(err, user.ErrInvalidAPIKey) {
					if principal, ok := serviceAccountPrincipal(r.Context(), tokenString); ok {
						ctx := setPrincipalContext(r.Context(), principal)
						ctx = withCredential(ctx, auth.Credential{Type: auth.CredentialServiceAccountAPIKey, Lookup: serviceaccount.APIKeyLookup(tokenString)})
						next(w, r.WithContext(ctx))
						return
					}
				}

				log.Error().Err(err).
					Str("endpoint", r.URL.Path).
					Str("method", r.Method).
					Msg("Failed to validate bearer token as JWT or API key")
				setWWWAuthenticate(w, r, cfg)
				RespondError(w, http.StatusUnauthorized, "Invalid token")
				return
			}

			// Check if anonymous auth is enabled
			if cfg.Auth.Anonymous.Enabled {
				anonymousUser := GetAnonymousUser(cfg.Auth.Anonymous.Role)
				ctx := setPrincipalContext(r.Context(), auth.NewUserPrincipal(anonymousUser))
				ctx = WithAnonymousContext(ctx, cfg.Auth.Anonymous.Role)
				log.Trace().
					Str("endpoint", r.URL.Path).
					Str("method", r.Method).
					Str("role", cfg.Auth.Anonymous.Role).
					Msg("Anonymous access granted")
				next(w, r.WithContext(ctx))
				return
			}

			setWWWAuthenticate(w, r, cfg)
			RespondError(w, http.StatusUnauthorized, "Authentication required")
		}
	}
}

// serviceAccountPrincipal validates apiKey as a service account key, returning false when no service account service is registered or the key is not one.
func serviceAccountPrincipal(ctx context.Context, apiKey string) (auth.Principal, bool) {
	if globalServiceAccountService == nil {
		return nil, false
	}
	sa, err := globalServiceAccountService.ValidateAPIKey(ctx, apiKey)
	if err != nil {
		return nil, false
	}
	roleNames := make([]string, 0, len(sa.Roles))
	permKeys := make([]string, 0)
	for _, r := range sa.Roles {
		roleNames = append(roleNames, r.Name)
		for _, p := range r.Permissions {
			permKeys = append(permKeys, p.ResourceType+":"+p.Action)
		}
	}
	return auth.NewServiceAccountPrincipal(sa.ID, sa.Name, roleNames, permKeys), true
}

// withCredential records which credential authenticated the request, for features that must end as soon as it is revoked.
func withCredential(ctx context.Context, c auth.Credential) context.Context {
	return context.WithValue(ctx, credentialContextKey, c)
}

// CredentialFromContext returns the credential that authenticated the request.
func CredentialFromContext(ctx context.Context) (auth.Credential, bool) {
	c, ok := ctx.Value(credentialContextKey).(auth.Credential)
	return c, ok
}

func setPrincipalContext(ctx context.Context, p auth.Principal) context.Context {
	if p == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, PrincipalContextKey, p)
	if u := p.AsUser(); u != nil {
		ctx = context.WithValue(ctx, UserContextKey, u)
	}
	return ctx
}

// RequirePermission middleware checks if the authenticated principal has the required permission.
// It supports both user principals (via UserContextKey) and non-user principals like service
// accounts (via PrincipalContextKey).
func RequirePermission(userService user.Service, resourceType, action string) func(http.HandlerFunc) http.HandlerFunc {
	return RequirePermissionOr(userService, resourceType, action, permissionDenied)
}

// permissionDenied is what a refused caller reads where nothing better is said.
const permissionDenied = "Permission denied"

// RequirePermissionOr is RequirePermission with its own words for a caller whose roles lack the permission, for a route whose callers cannot tell from its path what is missing.
func RequirePermissionOr(userService user.Service, resourceType, action, refusal string) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			// What follows reads the person's own permissions, which are only half of what a narrowed one needs.
			if BeyondAudience(r.Context(), resourceType, action) {
				RespondError(w, http.StatusForbidden, permissionDenied)
				return
			}

			usr, userOk := r.Context().Value(UserContextKey).(*user.User)

			if userOk {
				// handle anonymous users
				if usr.Username == "anonymous" {
					anonymousCtx, ok := GetAnonymousContext(r.Context())
					if ok {
						hasRolePermission, err := checkAnonymousPermission(userService, anonymousCtx.RoleName, resourceType, action)
						if err != nil {
							RespondError(w, http.StatusInternalServerError, "Failed to check permissions")
							return
						}
						if !hasRolePermission {
							RespondError(w, http.StatusForbidden, refusal)
							return
						}
						next(w, r)
						return
					}
				}

				hasPermission, err := userService.HasPermission(r.Context(), usr.ID, resourceType, action)
				if err != nil {
					RespondError(w, http.StatusInternalServerError, "Failed to check permissions")
					return
				}
				if !hasPermission {
					RespondError(w, http.StatusForbidden, refusal)
					return
				}
				next(w, r)
				return
			}

			// Non-user principal (e.g. service account) — use the Principal interface directly.
			p, principalOk := PrincipalFromContext(r.Context())
			if !principalOk {
				RespondError(w, http.StatusUnauthorized, "Authentication required")
				return
			}

			if !p.HasPermission(resourceType, action) {
				RespondError(w, http.StatusForbidden, refusal)
				return
			}

			next(w, r)
		}
	}
}

// checkAnonymousPermission verifies if the anonymous role has the required permission
func checkAnonymousPermission(userService user.Service, roleName, resourceType, action string) (bool, error) {
	permissions, err := userService.GetPermissionsByRoleName(context.Background(), roleName)
	if err != nil {
		return false, err
	}

	for _, perm := range permissions {
		if perm.ResourceType == resourceType && perm.Action == action {
			return true, nil
		}
	}

	return false, nil
}

// RequireEncryption middleware blocks requests when encryption is not configured
func RequireEncryption(configured bool) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !configured {
				RespondError(w, http.StatusServiceUnavailable,
					"Encryption key not configured. Set MARMOT_SERVER_ENCRYPTION_KEY to enable this feature.")
				return
			}
			next(w, r)
		}
	}
}

// GetAuthenticatedUser returns the current authenticated user
func GetAuthenticatedUser(ctx context.Context) (*user.User, bool) {
	user, ok := ctx.Value(UserContextKey).(*user.User)
	return user, ok
}

// setWWWAuthenticate tells an app where to sign in. Without a root URL it does so only for an address of this machine, so a forged Host cannot point an app anywhere else.
func setWWWAuthenticate(w http.ResponseWriter, r *http.Request, cfg *config.Config) {
	root, derived := PublicRootURL(r, cfg)
	if root == "" || derived && !isLoopback(root) {
		return
	}
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, root))
}

// tryOIDCExchange tries a JWT from each registered OIDC provider first as an ID token, then as an access token, and each provider accepts either only when it signed the token for Marmot's client ID or an allowed audience.
func tryOIDCExchange(ctx context.Context, oauthMgr *auth.OAuthManager, tokenString string) *user.User {
	if !looksLikeOIDCToken(tokenString) {
		return nil
	}

	for _, provider := range oauthMgr.GetProviders() {
		te, ok := provider.(auth.TokenExchanger)
		if !ok {
			continue
		}
		usr, err := te.ExchangeToken(ctx, tokenString)
		if err != nil {
			log.Debug().Err(err).
				Str("provider", provider.Type()).
				Msg("OIDC ID token exchange failed, trying next")
			continue
		}
		return usr
	}

	issuer := extractIssuer(tokenString)
	for _, provider := range oauthMgr.GetProviders() {
		if ip, ok := provider.(auth.IssuerProvider); ok && issuer != "" {
			if ip.IssuerURL() != issuer {
				continue
			}
		}
		ate, ok := provider.(auth.AccessTokenExchanger)
		if !ok {
			continue
		}
		usr, err := ate.ExchangeAccessToken(ctx, tokenString)
		if err != nil {
			log.Debug().Err(err).
				Str("provider", provider.Type()).
				Msg("OIDC access token exchange failed")
			continue
		}
		return usr
	}

	return nil
}

// extractIssuer returns the iss claim from a JWT without verification.
func extractIssuer(token string) string {
	parts := strings.SplitN(token, ".", 3)
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	return claims.Issuer
}

// looksLikeOIDCToken returns true for JWTs with an iss claim (Marmot's own JWTs have none).
func looksLikeOIDCToken(token string) bool {
	return extractIssuer(token) != ""
}
