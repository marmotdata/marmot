package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
	"golang.org/x/oauth2"
)

type SlackProvider struct {
	clientID         string
	clientSecret     string
	redirectURL      string
	config           *config.Config
	userService      user.Service
	verifier         *oidc.IDTokenVerifier
	exchangeVerifier *oidc.IDTokenVerifier
	oauthConfig      *oauth2.Config
	oidcProvider     *oidc.Provider
	teamService      *team.Service
}

func NewSlackProvider(cfg *config.Config, userService user.Service) (*SlackProvider, error) {
	providerCfg := cfg.Auth.Slack
	if providerCfg == nil {
		return nil, fmt.Errorf("slack provider config not found")
	}

	ctx := context.Background()
	oidcProvider, err := oidc.NewProvider(ctx, "https://slack.com")
	if err != nil {
		return nil, fmt.Errorf("failed to create Slack OIDC provider: %w", err)
	}

	p := &SlackProvider{
		clientID:     providerCfg.ClientID,
		clientSecret: providerCfg.ClientSecret,
		redirectURL:  cfg.Server.RootURL + "/auth/slack/callback",
		config:       cfg,
		userService:  userService,
		oidcProvider: oidcProvider,
	}

	p.verifier = oidcProvider.Verifier(&oidc.Config{
		ClientID: p.clientID,
	})
	p.exchangeVerifier = newExchangeVerifier(oidcProvider)

	p.oauthConfig = &oauth2.Config{
		ClientID:     p.clientID,
		ClientSecret: p.clientSecret,
		RedirectURL:  p.redirectURL,
		Endpoint:     oidcProvider.Endpoint(),
		Scopes:       providerCfg.Scopes,
	}

	return p, nil
}

func (p *SlackProvider) GetAuthURL(state string, b LoginBinding) string {
	return p.oauthConfig.AuthCodeURL(state, b.authOptions(true)...)
}

func (p *SlackProvider) HandleCallback(ctx context.Context, code string, b LoginBinding) (*user.User, error) {
	log.Debug().Str("code_length", fmt.Sprintf("%d", len(code))).Msg("exchanging Slack code for token")

	token, err := b.exchange(ctx, p.oauthConfig, code)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange token: %w", err)
	}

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

	userInfo, err := p.oidcProvider.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil {
		return nil, fmt.Errorf("failed to get user info: %w", err)
	}

	var userInfoClaims map[string]interface{}
	if err := userInfo.Claims(&userInfoClaims); err != nil {
		return nil, fmt.Errorf("failed to parse user info claims: %w", err)
	}

	for key, value := range claims {
		userInfoClaims[key] = value
	}

	providerUserID, ok := userInfoClaims["sub"].(string)
	if !ok || providerUserID == "" {
		return nil, fmt.Errorf("provider user ID not provided by Slack")
	}

	usr, err := p.userService.GetUserByProviderID(ctx, "slack", providerUserID)
	if err == nil {
		profilePicture, _ := userInfoClaims["picture"].(string)
		if profilePicture != "" && usr.ProfilePicture != profilePicture {
			input := user.UpdateUserInput{
				ProfilePicture: &profilePicture,
			}
			if _, err := p.userService.Update(ctx, usr.ID, input); err != nil {
				log.Warn().Err(err).Str("user_id", usr.ID).Msg("failed to update profile picture")
			}
		}
		usr = refreshSSOProfile(ctx, p.userService, usr, "slack", providerUserID, userInfoClaims)
		return usr, nil
	}

	if !errors.Is(err, user.ErrUserNotFound) {
		return nil, fmt.Errorf("failed to get user by provider ID: %w", err)
	}

	email, ok := userInfoClaims["email"].(string)
	if !ok || email == "" {
		return nil, fmt.Errorf("email not provided by Slack")
	}

	name := user.SSODisplayName(userInfoClaims)
	if name == "" {
		name = email
	}

	profilePicture, _ := userInfoClaims["picture"].(string)

	newUser := user.CreateUserInput{
		Username:          email,
		Name:              name,
		ProfilePicture:    profilePicture,
		OAuthProvider:     "slack",
		OAuthProviderData: userInfoClaims,
		OAuthProviderID:   providerUserID,
		RoleNames:         []string{"user"},
	}

	var created bool
	usr, created, err = p.userService.ProvisionSSO(ctx, newUser)
	if err != nil {
		return nil, fmt.Errorf("failed to create user: %w", err)
	}
	applyNewMemberDefaults(ctx, p.userService, p.teamService, usr, created)

	return usr, nil
}

func (p *SlackProvider) ExchangeToken(ctx context.Context, rawIDToken string) (*user.User, error) {
	return exchangeIDToken(ctx, oidcExchangeParams{
		providerType:     "slack",
		providerName:     "Slack",
		verifier:         p.exchangeVerifier,
		allowedAudiences: exchangeAudiences(p.config.Auth.Slack),
		userService:      p.userService,
	}, rawIDToken)
}

func (p *SlackProvider) ExchangeAccessToken(ctx context.Context, accessToken string) (*user.User, error) {
	params := accessTokenParams("slack", "Slack", p.config.Auth.Slack, p.oidcProvider, p.exchangeVerifier)
	params.userService = p.userService
	return exchangeAccessToken(ctx, params, accessToken)
}

func (p *SlackProvider) IssuerURL() string {
	return "https://slack.com"
}

func (p *SlackProvider) Name() string {
	return "Slack"
}

func (p *SlackProvider) Type() string {
	return "slack"
}

// SetTeamService lets new members created through this provider join the default team.
func (p *SlackProvider) SetTeamService(t *team.Service) {
	p.teamService = t
}
