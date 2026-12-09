package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
	"golang.org/x/oauth2"
)

type KeycloakProvider struct {
	clientID         string
	clientSecret     string
	redirectURL      string
	issuerURL        string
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

func NewKeycloakProvider(cfg *config.Config, userService user.Service, authService Service, teamService *team.Service) (*KeycloakProvider, error) {
	providerCfg := cfg.Auth.Keycloak
	if providerCfg == nil {
		return nil, fmt.Errorf("keycloak provider config not found")
	}

	issuerURL := strings.TrimRight(providerCfg.URL, "/") + "/realms/" + providerCfg.Realm

	p := &KeycloakProvider{
		clientID:     providerCfg.ClientID,
		clientSecret: providerCfg.ClientSecret,
		redirectURL:  cfg.Server.RootURL + "/auth/keycloak/callback",
		issuerURL:    issuerURL,
		config:       cfg,
		userService:  userService,
		authService:  authService,
		teamService:  teamService,
	}

	ctx := context.Background()
	if providerCfg.TLS != nil {
		httpClient, err := providerCfg.TLS.HTTPClient()
		if err != nil {
			return nil, fmt.Errorf("configuring TLS for Keycloak: %w", err)
		}
		if httpClient != nil {
			p.httpClient = httpClient
			ctx = oidc.ClientContext(ctx, httpClient)
		}
	}

	var err error
	p.oidcProvider, err = oidc.NewProvider(ctx, issuerURL)
	if err != nil {
		return nil, fmt.Errorf("failed to create Keycloak OIDC provider: %w", err)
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

func (p *KeycloakProvider) GetAuthURL(state string, b LoginBinding) string {
	return p.oauthConfig.AuthCodeURL(state, b.authOptions(true)...)
}

func (p *KeycloakProvider) HandleCallback(ctx context.Context, code string, b LoginBinding) (*user.User, error) {
	if p.httpClient != nil {
		ctx = oidc.ClientContext(ctx, p.httpClient)
	}

	log.Debug().Str("code_length", fmt.Sprintf("%d", len(code))).Msg("exchanging Keycloak code for token")

	token, err := b.exchange(ctx, p.oauthConfig, code)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange token: %w", err)
	}
	log.Debug().Str("token_type", token.TokenType).Msg("token exchange successful")

	log.Debug().Msg("fetching user info from Keycloak")
	userInfo, err := p.getUserInfo(ctx, token, b)
	if err != nil {
		return nil, fmt.Errorf("failed to get user info: %w", err)
	}

	providerUserID, ok := userInfo["sub"].(string)
	if !ok || providerUserID == "" {
		return nil, fmt.Errorf("provider user ID not provided by Keycloak")
	}

	usr, err := p.userService.GetUserByProviderID(ctx, "keycloak", providerUserID)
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
		usr = refreshSSOProfile(ctx, p.userService, usr, "keycloak", providerUserID, userInfo)
	case errors.Is(err, user.ErrUserNotFound):
		email, ok := userInfo["email"].(string)
		if !ok || email == "" {
			return nil, fmt.Errorf("email not provided by Keycloak")
		}
		log.Debug().Str("email", email).Msg("got user email from Keycloak")

		name := user.SSODisplayName(userInfo)
		if name == "" {
			name = email
			log.Debug().Str("email", email).Msg("name not provided, using email as name")
		} else {
			log.Debug().Str("name", name).Str("email", email).Msg("got user name from Keycloak")
		}

		profilePicture, _ := userInfo["picture"].(string)

		log.Debug().Str("name", name).Str("email", email).Msg("creating new user")
		newUser := user.CreateUserInput{
			Username:          email,
			Name:              name,
			ProfilePicture:    profilePicture,
			OAuthProvider:     "keycloak",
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
		providerCfg := p.config.Auth.Keycloak
		if providerCfg != nil {
			groupClaim := "groups"
			if providerCfg.TeamSync.Group.Claim != "" {
				groupClaim = providerCfg.TeamSync.Group.Claim
			}

			groups := extractGroups(userInfo, groupClaim)
			if len(groups) > 0 {
				log.Debug().Strs("groups", groups).Str("user_id", usr.ID).Msg("syncing team memberships from SSO")
				if err := syncSSOGroups(ctx, p.userService, p.teamService, usr.ID, "keycloak", groups, providerCfg.TeamSync); err != nil {
					log.Error().Err(err).Str("user_id", usr.ID).Msg("failed to sync teams from SSO")
				}
			}
		}
	}

	return usr, nil
}

func (p *KeycloakProvider) getUserInfo(ctx context.Context, token *oauth2.Token, b LoginBinding) (map[string]interface{}, error) {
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

	for key, value := range claims {
		userInfo[key] = value
	}

	return userInfo, nil
}

func (p *KeycloakProvider) ExchangeToken(ctx context.Context, rawIDToken string) (*user.User, error) {
	cfg := p.config.Auth.Keycloak
	var teamSync config.TeamSyncConfig
	if cfg != nil {
		teamSync = cfg.TeamSync
	}
	return exchangeIDToken(ctx, oidcExchangeParams{
		providerType:     "keycloak",
		providerName:     "Keycloak",
		verifier:         p.exchangeVerifier,
		allowedAudiences: exchangeAudiences(cfg),
		httpClient:       p.httpClient,
		userService:      p.userService,
		teamService:      p.teamService,
		teamSync:         teamSync,
	}, rawIDToken)
}

func (p *KeycloakProvider) ExchangeAccessToken(ctx context.Context, accessToken string) (*user.User, error) {
	params := accessTokenParams("keycloak", "Keycloak", p.config.Auth.Keycloak, p.oidcProvider, p.exchangeVerifier)
	params.httpClient = p.httpClient
	params.userService = p.userService
	params.teamService = p.teamService
	return exchangeAccessToken(ctx, params, accessToken)
}

func (p *KeycloakProvider) IssuerURL() string {
	return p.issuerURL
}

func (p *KeycloakProvider) Name() string {
	return "Keycloak"
}

func (p *KeycloakProvider) Type() string {
	return "keycloak"
}
