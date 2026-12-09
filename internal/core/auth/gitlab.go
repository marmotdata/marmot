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

type GitLabProvider struct {
	clientID         string
	clientSecret     string
	redirectURL      string
	gitlabURL        string
	config           *config.Config
	userService      user.Service
	verifier         *oidc.IDTokenVerifier
	exchangeVerifier *oidc.IDTokenVerifier
	oauthConfig      *oauth2.Config
	oidcProvider     *oidc.Provider
	httpClient       *http.Client
	teamService      *team.Service
}

func NewGitLabProvider(cfg *config.Config, userService user.Service) (*GitLabProvider, error) {
	providerCfg := cfg.Auth.GitLab
	if providerCfg == nil {
		return nil, fmt.Errorf("gitlab provider config not found")
	}

	gitlabURL := providerCfg.URL
	if gitlabURL == "" {
		gitlabURL = "https://gitlab.com"
	}

	p := &GitLabProvider{
		clientID:     providerCfg.ClientID,
		clientSecret: providerCfg.ClientSecret,
		redirectURL:  cfg.Server.RootURL + "/auth/gitlab/callback",
		gitlabURL:    gitlabURL,
		config:       cfg,
		userService:  userService,
	}

	ctx := context.Background()
	if providerCfg.TLS != nil {
		httpClient, err := providerCfg.TLS.HTTPClient()
		if err != nil {
			return nil, fmt.Errorf("configuring TLS for GitLab: %w", err)
		}
		if httpClient != nil {
			p.httpClient = httpClient
			ctx = oidc.ClientContext(ctx, httpClient)
		}
	}

	oidcProvider, err := oidc.NewProvider(ctx, gitlabURL)
	if err != nil {
		return nil, fmt.Errorf("failed to create GitLab OIDC provider: %w", err)
	}
	p.oidcProvider = oidcProvider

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

func (p *GitLabProvider) GetAuthURL(state string, b LoginBinding) string {
	return p.oauthConfig.AuthCodeURL(state, b.authOptions(true)...)
}

func (p *GitLabProvider) HandleCallback(ctx context.Context, code string, b LoginBinding) (*user.User, error) {
	if p.httpClient != nil {
		ctx = oidc.ClientContext(ctx, p.httpClient)
	}

	log.Debug().Str("code_length", fmt.Sprintf("%d", len(code))).Msg("exchanging GitLab code for token")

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
		return nil, fmt.Errorf("provider user ID not provided by GitLab")
	}

	usr, err := p.userService.GetUserByProviderID(ctx, "gitlab", providerUserID)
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
		usr = refreshSSOProfile(ctx, p.userService, usr, "gitlab", providerUserID, userInfoClaims)
		return usr, nil
	}

	if !errors.Is(err, user.ErrUserNotFound) {
		return nil, fmt.Errorf("failed to get user by provider ID: %w", err)
	}

	email, ok := userInfoClaims["email"].(string)
	if !ok || email == "" {
		return nil, fmt.Errorf("email not provided by GitLab")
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
		OAuthProvider:     "gitlab",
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

func (p *GitLabProvider) ExchangeToken(ctx context.Context, rawIDToken string) (*user.User, error) {
	return exchangeIDToken(ctx, oidcExchangeParams{
		providerType:     "gitlab",
		providerName:     "GitLab",
		verifier:         p.exchangeVerifier,
		allowedAudiences: exchangeAudiences(p.config.Auth.GitLab),
		httpClient:       p.httpClient,
		userService:      p.userService,
	}, rawIDToken)
}

func (p *GitLabProvider) ExchangeAccessToken(ctx context.Context, accessToken string) (*user.User, error) {
	params := accessTokenParams("gitlab", "GitLab", p.config.Auth.GitLab, p.oidcProvider, p.exchangeVerifier)
	params.httpClient = p.httpClient
	params.userService = p.userService
	return exchangeAccessToken(ctx, params, accessToken)
}

func (p *GitLabProvider) IssuerURL() string {
	return p.gitlabURL
}

func (p *GitLabProvider) Name() string {
	return "GitLab"
}

func (p *GitLabProvider) Type() string {
	return "gitlab"
}

// SetTeamService lets new members created through this provider join the default team.
func (p *GitLabProvider) SetTeamService(t *team.Service) {
	p.teamService = t
}
