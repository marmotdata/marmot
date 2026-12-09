package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
	"golang.org/x/oauth2"
)

// OktaProvider represents the OAuth provider for Okta.
type OktaProvider struct {
	clientID         string
	clientSecret     string
	redirectURL      string
	config           *config.Config
	userService      user.Service
	authService      Service
	teamService      *team.Service
	verifier         *oidc.IDTokenVerifier
	exchangeVerifier *oidc.IDTokenVerifier
	oauthConfig      *oauth2.Config
	oidcProvider     *oidc.Provider
	httpClient       *http.Client
}

// NewOktaProvider creates a new OktaProvider.
func NewOktaProvider(cfg *config.Config, userService user.Service, authService Service, teamService *team.Service) (*OktaProvider, error) {
	providerCfg := cfg.Auth.Okta
	if providerCfg == nil {
		return nil, fmt.Errorf("okta provider config not found")
	}

	p := &OktaProvider{
		clientID:     providerCfg.ClientID,
		clientSecret: providerCfg.ClientSecret,
		redirectURL:  cfg.Server.RootURL + "/auth/okta/callback",
		config:       cfg,
		userService:  userService,
		authService:  authService,
		teamService:  teamService,
	}

	ctx := context.Background()
	if providerCfg.TLS != nil {
		httpClient, err := providerCfg.TLS.HTTPClient()
		if err != nil {
			return nil, fmt.Errorf("configuring TLS for Okta: %w", err)
		}
		if httpClient != nil {
			p.httpClient = httpClient
			ctx = oidc.ClientContext(ctx, httpClient)
		}
	}

	var err error
	p.oidcProvider, err = oidc.NewProvider(ctx, providerCfg.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to create Okta OIDC provider: %w", err)
	}

	p.oauthConfig = &oauth2.Config{
		ClientID:     p.clientID,
		ClientSecret: p.clientSecret,
		RedirectURL:  p.redirectURL,
		Endpoint:     p.oidcProvider.Endpoint(),
		Scopes:       providerCfg.Scopes,
	}

	p.verifier = p.oidcProvider.Verifier(&oidc.Config{
		ClientID: p.clientID,
	})
	p.exchangeVerifier = newExchangeVerifier(p.oidcProvider)

	return p, nil
}

func (p *OktaProvider) GetAuthURL(state string, b LoginBinding) string {
	return p.oauthConfig.AuthCodeURL(state, b.authOptions(true)...)
}

func (p *OktaProvider) HandleCallback(ctx context.Context, code string, b LoginBinding) (*user.User, error) {
	if p.httpClient != nil {
		ctx = oidc.ClientContext(ctx, p.httpClient)
	}

	log.Debug().Str("code_length", fmt.Sprintf("%d", len(code))).Msg("exchanging Okta code for token")

	token, err := b.exchange(ctx, p.oauthConfig, code)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange token: %w", err)
	}
	log.Debug().Str("token_type", token.TokenType).Msg("token exchange successful")

	log.Debug().Msg("fetching user info from Okta")
	userInfo, err := p.getUserInfo(ctx, token, b)
	if err != nil {
		return nil, fmt.Errorf("failed to get user info: %w", err)
	}

	providerUserID, ok := userInfo["sub"].(string)
	if !ok || providerUserID == "" {
		return nil, fmt.Errorf("provider user ID not provided by Okta")
	}

	usr, err := p.userService.GetUserByProviderID(ctx, "okta", providerUserID)
	switch {
	case err == nil:
		log.Debug().Str("user_id", usr.ID).Msg("found existing user")
		profilePicture, _ := userInfo["picture"].(string)
		if profilePicture != "" && usr.ProfilePicture != profilePicture {
			input := user.UpdateUserInput{
				ProfilePicture: &profilePicture,
			}
			if _, err := p.userService.Update(ctx, usr.ID, input); err != nil {
				log.Warn().Err(err).Str("user_id", usr.ID).Msg("failed to update profile picture")
			}
		}
		usr = refreshSSOProfile(ctx, p.userService, usr, "okta", providerUserID, userInfo)
	case errors.Is(err, user.ErrUserNotFound):
		email, ok := userInfo["email"].(string)
		if !ok || email == "" {
			return nil, fmt.Errorf("email not provided by Okta")
		}
		log.Debug().Str("email", email).Msg("got user email from Okta")

		name := user.SSODisplayName(userInfo)
		if name == "" {
			name = email
			log.Debug().Str("email", email).Msg("name not provided, using email as name")
		} else {
			log.Debug().Str("name", name).Str("email", email).Msg("got user name from Okta")
		}

		profilePicture, _ := userInfo["picture"].(string)

		log.Debug().Str("name", name).Str("email", email).Msg("creating new user")
		newUser := user.CreateUserInput{
			Username:          email,
			Name:              name,
			ProfilePicture:    profilePicture,
			OAuthProvider:     "okta",
			OAuthProviderData: userInfo,
			OAuthProviderID:   providerUserID,
			RoleNames:         []string{"user"},
		}

		var created bool
		usr, created, err = p.userService.ProvisionSSO(ctx, newUser)
		if err != nil {
			return nil, fmt.Errorf("failed to create user: %w", err)
		}
		applyNewMemberDefaults(ctx, p.userService, p.teamService, usr, created)
		log.Debug().Str("user_id", usr.ID).Str("name", name).Str("email", email).Msg("created new user")
	default:
		return nil, fmt.Errorf("failed to get user by provider ID: %w", err)
	}

	if p.teamService != nil {
		providerCfg := p.config.Auth.Okta
		if providerCfg != nil {
			groupClaim := "groups"
			if providerCfg.TeamSync.Group.Claim != "" {
				groupClaim = providerCfg.TeamSync.Group.Claim
			}

			groups := extractGroups(userInfo, groupClaim)
			if len(groups) > 0 {
				log.Debug().Strs("groups", groups).Str("user_id", usr.ID).Msg("syncing team memberships from SSO")
				if err := syncSSOGroups(ctx, p.userService, p.teamService, usr.ID, "okta", groups, providerCfg.TeamSync); err != nil {
					log.Error().Err(err).Str("user_id", usr.ID).Msg("failed to sync teams from SSO")
				}
			}
		}
	}

	return usr, nil
}

// getUserInfo fetches the user's information from Okta.
func (p *OktaProvider) getUserInfo(ctx context.Context, token *oauth2.Token, b LoginBinding) (map[string]interface{}, error) {
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, fmt.Errorf("no id_token field in oauth2 token")
	}

	idToken, err := p.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("failed to verify ID token: %w", err)
	}
	if err := b.checkIDToken(idToken, p.oauthConfig.ClientID); err != nil {
		return nil, err
	}

	var claims map[string]interface{}
	if err := idToken.Claims(&claims); err != nil {
		return nil, fmt.Errorf("failed to parse ID token claims: %w", err)
	}

	oidcUserInfo, err := p.oidcProvider.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil {
		return nil, fmt.Errorf("failed to fetch user info: %w", err)
	}

	var userInfo map[string]interface{}
	if err := oidcUserInfo.Claims(&userInfo); err != nil {
		return nil, fmt.Errorf("failed to parse user info claims: %w", err)
	}

	// Merge the claims from the ID token into the userInfo map
	for key, value := range claims {
		userInfo[key] = value
	}

	return userInfo, nil
}

func (p *OktaProvider) ExchangeToken(ctx context.Context, rawIDToken string) (*user.User, error) {
	cfg := p.config.Auth.Okta
	var teamSync config.TeamSyncConfig
	if cfg != nil {
		teamSync = cfg.TeamSync
	}
	return exchangeIDToken(ctx, oidcExchangeParams{
		providerType:     "okta",
		providerName:     "Okta",
		verifier:         p.exchangeVerifier,
		allowedAudiences: exchangeAudiences(cfg),
		httpClient:       p.httpClient,
		userService:      p.userService,
		teamService:      p.teamService,
		teamSync:         teamSync,
	}, rawIDToken)
}

func (p *OktaProvider) ExchangeAccessToken(ctx context.Context, accessToken string) (*user.User, error) {
	params := accessTokenParams("okta", "Okta", p.config.Auth.Okta, p.oidcProvider, p.exchangeVerifier)
	params.httpClient = p.httpClient
	params.userService = p.userService
	params.teamService = p.teamService
	return exchangeAccessToken(ctx, params, accessToken)
}

func (p *OktaProvider) IssuerURL() string {
	return trimIssuer(p.config.Auth.Okta.URL)
}

// Name returns the name of the provider.
func (p *OktaProvider) Name() string {
	return "Okta"
}

// Type returns the type of the provider.
func (p *OktaProvider) Type() string {
	return "okta"
}
