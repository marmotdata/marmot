package auth

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/marmotdata/marmot/internal/core/user"
	"golang.org/x/oauth2"
)

// Reauthenticator is a provider that can make a signed-in person prove who they are again, rather than let a session they already hold at the provider answer for them. Confirming it's you before a sensitive action goes through it.
type Reauthenticator interface {
	// ReauthURL is the authorization URL for a fresh authentication.
	ReauthURL(state string, b LoginBinding) string
	// Reauthenticate redeems the code and returns the Marmot user already linked to the account. It never creates a user or changes one: confirming is not signing up.
	Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error)
}

// Every provider that can sign people in can also confirm it's them, and these fail the build if a signature drifts so one silently stops being a Reauthenticator.
var (
	_ Reauthenticator = (*GenericOIDCProvider)(nil)
	_ Reauthenticator = (*OktaProvider)(nil)
	_ Reauthenticator = (*KeycloakProvider)(nil)
	_ Reauthenticator = (*Auth0Provider)(nil)
	_ Reauthenticator = (*GoogleProvider)(nil)
	_ Reauthenticator = (*GitLabProvider)(nil)
	_ Reauthenticator = (*SlackProvider)(nil)
	_ Reauthenticator = (*GitHubProvider)(nil)
)

// Reauthentication is who just authenticated at a provider, and when.
type Reauthentication struct {
	User *user.User
	// AuthTime is when the provider says the person authenticated, or zero when it does not say.
	AuthTime time.Time
}

// ReauthFreshness is how long before the callback the provider may say the person authenticated. The authentication was asked for moments earlier with max_age=0, so anything older means the provider reused a session instead of asking.
const ReauthFreshness = 2 * time.Minute

var (
	// ErrNotLinked means the account at the provider belongs to no Marmot user.
	ErrNotLinked = errors.New("this account is not linked to a Marmot user")
	// ErrStaleAuthentication means the provider answered with an authentication older than ReauthFreshness, or one dated in the future.
	ErrStaleAuthentication = errors.New("the identity provider did not ask for a fresh sign-in")
)

// CheckReauthTime holds a provider's auth_time to ReauthFreshness. A provider that does not report one is relied on to have honoured prompt=login.
func CheckReauthTime(authTime, now time.Time) error {
	if authTime.IsZero() {
		return nil
	}
	if now.Sub(authTime) > ReauthFreshness || authTime.After(now.Add(time.Minute)) {
		return ErrStaleAuthentication
	}
	return nil
}

// oidcReauth is a fresh authentication against an OIDC provider: prompt=login and max_age=0 ask it to authenticate the person now, and the signed ID token says when it did.
type oidcReauth struct {
	providerType string
	oauthConfig  *oauth2.Config
	verifier     *oidc.IDTokenVerifier
	httpClient   *http.Client
	users        user.Service
}

func (o oidcReauth) url(state string, b LoginBinding) string {
	return o.oauthConfig.AuthCodeURL(state, b.authOptions(true,
		oauth2.SetAuthURLParam("prompt", "login"),
		oauth2.SetAuthURLParam("max_age", "0"),
	)...)
}

func (o oidcReauth) complete(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	if o.httpClient != nil {
		ctx = oidc.ClientContext(ctx, o.httpClient)
	}
	token, err := b.exchange(ctx, o.oauthConfig, code)
	if err != nil {
		return nil, fmt.Errorf("exchanging code: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errors.New("no id_token in the token response")
	}
	idToken, err := o.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("verifying ID token: %w", err)
	}
	if err := b.checkIDToken(idToken, o.oauthConfig.ClientID); err != nil {
		return nil, err
	}
	// Only the signed ID token says when the person authenticated: UserInfo is unsigned.
	var claims struct {
		AuthTime any `json:"auth_time"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return nil, fmt.Errorf("reading ID token claims: %w", err)
	}
	authTime, err := parseAuthTime(claims.AuthTime)
	if err != nil {
		return nil, err
	}
	usr, err := linkedUser(ctx, o.users, o.providerType, idToken.Subject)
	if err != nil {
		return nil, err
	}
	return &Reauthentication{User: usr, AuthTime: authTime}, nil
}

// parseAuthTime reads auth_time, seconds since the epoch, which some providers send as a string.
func parseAuthTime(v any) (time.Time, error) {
	var secs float64
	switch t := v.(type) {
	case nil:
		return time.Time{}, nil
	case float64:
		secs = t
	case string:
		f, err := strconv.ParseFloat(t, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("auth_time %q is not a number: %w", t, err)
		}
		secs = f
	default:
		return time.Time{}, fmt.Errorf("auth_time has type %T, not a number", v)
	}
	if secs <= 0 || math.IsInf(secs, 0) || math.IsNaN(secs) {
		return time.Time{}, errors.New("auth_time is not a time")
	}
	return time.Unix(int64(secs), 0).UTC(), nil
}

// linkedUser is the Marmot user an account at a provider is linked to.
func linkedUser(ctx context.Context, users user.Service, providerType, providerUserID string) (*user.User, error) {
	if providerUserID == "" {
		return nil, errors.New("the provider did not say who signed in")
	}
	usr, err := users.GetUserByProviderID(ctx, providerType, providerUserID)
	if errors.Is(err, user.ErrUserNotFound) || (err == nil && usr == nil) {
		return nil, ErrNotLinked
	}
	if err != nil {
		return nil, fmt.Errorf("finding the linked user: %w", err)
	}
	return usr, nil
}

func (p *Auth0Provider) reauth() oidcReauth {
	return oidcReauth{providerType: "auth0", oauthConfig: p.oauthConfig, verifier: p.verifier, httpClient: p.httpClient, users: p.userService}
}

// ReauthURL implements Reauthenticator.
func (p *Auth0Provider) ReauthURL(state string, b LoginBinding) string {
	return p.reauth().url(state, b)
}

// Reauthenticate implements Reauthenticator.
func (p *Auth0Provider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	return p.reauth().complete(ctx, code, b)
}

func (p *KeycloakProvider) reauth() oidcReauth {
	return oidcReauth{providerType: "keycloak", oauthConfig: p.oauthConfig, verifier: p.verifier, httpClient: p.httpClient, users: p.userService}
}

// ReauthURL implements Reauthenticator.
func (p *KeycloakProvider) ReauthURL(state string, b LoginBinding) string {
	return p.reauth().url(state, b)
}

// Reauthenticate implements Reauthenticator.
func (p *KeycloakProvider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	return p.reauth().complete(ctx, code, b)
}

func (p *OktaProvider) reauth() oidcReauth {
	return oidcReauth{providerType: "okta", oauthConfig: p.oauthConfig, verifier: p.verifier, httpClient: p.httpClient, users: p.userService}
}

// ReauthURL implements Reauthenticator.
func (p *OktaProvider) ReauthURL(state string, b LoginBinding) string {
	return p.reauth().url(state, b)
}

// Reauthenticate implements Reauthenticator.
func (p *OktaProvider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	return p.reauth().complete(ctx, code, b)
}

func (p *GenericOIDCProvider) reauth() oidcReauth {
	return oidcReauth{providerType: "generic_oidc", oauthConfig: p.oauthConfig, verifier: p.verifier, httpClient: p.httpClient, users: p.userService}
}

// ReauthURL implements Reauthenticator.
func (p *GenericOIDCProvider) ReauthURL(state string, b LoginBinding) string {
	return p.reauth().url(state, b)
}

// Reauthenticate implements Reauthenticator.
func (p *GenericOIDCProvider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	return p.reauth().complete(ctx, code, b)
}

func (p *GoogleProvider) reauth() oidcReauth {
	return oidcReauth{providerType: "google", oauthConfig: p.oauthConfig, verifier: p.verifier, users: p.userService}
}

// ReauthURL implements Reauthenticator.
func (p *GoogleProvider) ReauthURL(state string, b LoginBinding) string {
	return p.reauth().url(state, b)
}

// Reauthenticate implements Reauthenticator.
func (p *GoogleProvider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	return p.reauth().complete(ctx, code, b)
}

func (p *GitLabProvider) reauth() oidcReauth {
	return oidcReauth{providerType: "gitlab", oauthConfig: p.oauthConfig, verifier: p.verifier, httpClient: p.httpClient, users: p.userService}
}

// ReauthURL implements Reauthenticator.
func (p *GitLabProvider) ReauthURL(state string, b LoginBinding) string {
	return p.reauth().url(state, b)
}

// Reauthenticate implements Reauthenticator.
func (p *GitLabProvider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	return p.reauth().complete(ctx, code, b)
}

func (p *SlackProvider) reauth() oidcReauth {
	return oidcReauth{providerType: "slack", oauthConfig: p.oauthConfig, verifier: p.verifier, users: p.userService}
}

// ReauthURL implements Reauthenticator.
func (p *SlackProvider) ReauthURL(state string, b LoginBinding) string {
	return p.reauth().url(state, b)
}

// Reauthenticate implements Reauthenticator.
func (p *SlackProvider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	return p.reauth().complete(ctx, code, b)
}

// ReauthURL implements Reauthenticator. GitHub has no way to demand a fresh sign-in, so the account picker is the most it can be asked for; this is as strong as signing in to Marmot with GitHub.
func (p *GitHubProvider) ReauthURL(state string, b LoginBinding) string {
	return p.oauthConfig.AuthCodeURL(state, b.authOptions(false, oauth2.SetAuthURLParam("prompt", "select_account"))...)
}

// Reauthenticate implements Reauthenticator. GitHub reports no authentication time.
func (p *GitHubProvider) Reauthenticate(ctx context.Context, code string, b LoginBinding) (*Reauthentication, error) {
	token, err := b.exchange(ctx, p.oauthConfig, code)
	if err != nil {
		return nil, fmt.Errorf("exchanging code: %w", err)
	}
	info, err := p.getUserInfo(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("getting user info: %w", err)
	}
	id, ok := info["id"].(float64)
	if !ok {
		return nil, errors.New("GitHub did not say who signed in")
	}
	usr, err := linkedUser(ctx, p.userService, "github", strconv.FormatInt(int64(id), 10))
	if err != nil {
		return nil, err
	}
	return &Reauthentication{User: usr}, nil
}
