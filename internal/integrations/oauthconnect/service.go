// Package oauthconnect is one-click OAuth sign-in for community plugins. A plugin declares an oauth2 sign-in in its manifest, an administrator registers an OAuth app for it, and a pipeline's owner connects through Marmot, which runs the authorization code flow with PKCE against its own redirect URI. Marmot keeps the client secret and the refresh token encrypted and writes a fresh access token into the setting the sign-in names before each call, so the plugin only ever holds a short-lived token.
//
// The pipeline's config holds a grant in that setting, signed with a key derived from the instance's encryption key, that names the connection and the plugin and setting it was made for. Grants, tokens and secrets are credentials: nothing here logs them, and no error returned includes them.
package oauthconnect

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
)

const (
	// BasePath is where the browser routes of a connect live, and the path the flow cookie is scoped to.
	BasePath = "/api/v1/integrations/oauth"
	// CallbackPath is the redirect URI an administrator registers with the provider, after this Marmot's address.
	CallbackPath = BasePath + "/callback"
	// GrantPrefix starts every grant, so a token the pipeline's owner pasted is told apart from a connection.
	GrantPrefix = "moa1."

	flowTTL = 10 * time.Minute
	// refreshMargin is how long before it expires an access token is replaced.
	refreshMargin  = 2 * time.Minute
	maxClientField = 4 << 10
	hkdfGrant      = "marmot oauth connect grant v1"
	hkdfSeal       = "marmot oauth connect seal v1"
)

// Errors the API tells apart.
var (
	// ErrUnavailable is returned without an encryption key: client secrets and refresh tokens could not be stored safely.
	ErrUnavailable = errors.New("one-click sign-in needs an encryption key on this Marmot")
	// ErrNoSignIn is returned, wrapped, for a plugin or setting with no approved oauth2 sign-in.
	ErrNoSignIn = errors.New("no such sign-in")
	// ErrNotCovered is returned, wrapped, when a sign-in's URLs are not covered by the plugin's approved network rules.
	ErrNotCovered = errors.New("sign-in URLs are not covered by the approved network rules")
	// ErrNotSetUp is returned, wrapped, for a sign-in no administrator has registered an OAuth app for.
	ErrNotSetUp = errors.New("sign-in is not set up")
	// ErrFlow is returned, wrapped, for a connect that was not started here, was tampered with or expired.
	ErrFlow = errors.New("this sign-in was not started here, or it expired")
	// ErrProvider is returned, wrapped, when the provider refused or failed.
	ErrProvider = errors.New("the sign-in provider did not issue a token")
	// ErrConnection is returned, wrapped, for a grant that is not valid here any more.
	ErrConnection = errors.New("the pipeline's sign-in is not valid on this Marmot")
)

// Approvals is where the approved permissions of community plugins are read; *approvals.Manager satisfies it.
type Approvals interface {
	ApprovedPermissions(ctx context.Context, id string) (pluginsdk.Permissions, error)
}

// Config configures a Service.
type Config struct {
	DB            *pgxpool.Pool
	Encryptor     *crypto.Encryptor
	EncryptionKey []byte
	Approvals     Approvals
	// AllowPrivateHosts lets a sign-in's token URL be on a private, local or loopback address, as plugins.community.allow_private_hosts does for plugins.
	AllowPrivateHosts bool
	// HTTPClient replaces the client the token URL is called with, for tests; by default only addresses HostReachable allows are dialled.
	HTTPClient *http.Client
	Now        func() time.Time
}

// Service runs one-click OAuth sign-in for community plugins.
type Service struct {
	cfg   Config
	store *store
	keys  *keys
	http  *http.Client
	now   func() time.Time
}

// New returns the service, or nil without an encryption key.
func New(cfg Config) *Service {
	if cfg.DB == nil || cfg.Encryptor == nil || len(cfg.EncryptionKey) == 0 || cfg.Approvals == nil {
		return nil
	}
	k, err := newKeys(cfg.EncryptionKey)
	if err != nil {
		return nil
	}
	s := &Service{cfg: cfg, store: &store{db: cfg.DB, enc: cfg.Encryptor}, keys: k, http: cfg.HTTPClient, now: cfg.Now}
	if s.http == nil {
		s.http = newHTTPClient(cfg.AllowPrivateHosts)
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// SignIn is one oauth2 sign-in a plugin declares and whether it can be used.
type SignIn struct {
	TokenField   string   `json:"token_field"`
	AuthorizeURL string   `json:"authorize_url"`
	TokenURL     string   `json:"token_url"`
	Scopes       []string `json:"scopes"`
	// Configured is set once an administrator registered an OAuth app; ClientID is that app's public ID.
	Configured bool   `json:"configured"`
	ClientID   string `json:"client_id,omitempty"`
	// Problem says why the sign-in cannot be used, empty when it can.
	Problem string `json:"problem,omitempty"`
} // @name CommunityPluginSignIn

// signIns returns the approved oauth2 sign-ins of a plugin.
func (s *Service) signIns(ctx context.Context, pluginID string) (pluginsdk.Permissions, []pluginsdk.HostSignIn, error) {
	if !plugin.IsCommunityID(pluginID) {
		return pluginsdk.Permissions{}, nil, fmt.Errorf("%w: %s is not a community plugin", ErrNoSignIn, pluginID)
	}
	perms, err := s.cfg.Approvals.ApprovedPermissions(ctx, pluginID)
	if err != nil {
		return pluginsdk.Permissions{}, nil, err
	}
	var out []pluginsdk.HostSignIn
	for _, si := range perms.SignIn {
		if si.Type == pluginsdk.HostSignInOAuth2 {
			out = append(out, si)
		}
	}
	return perms, out, nil
}

// signIn returns the approved oauth2 sign-in of a plugin that writes into field, refusing one whose URLs the approved network rules do not cover.
func (s *Service) signIn(ctx context.Context, pluginID, field string) (pluginsdk.HostSignIn, error) {
	perms, all, err := s.signIns(ctx, pluginID)
	if err != nil {
		return pluginsdk.HostSignIn{}, err
	}
	for _, si := range all {
		if si.TokenField == field {
			if err := covered(perms, si); err != nil {
				return pluginsdk.HostSignIn{}, err
			}
			return si, nil
		}
	}
	return pluginsdk.HostSignIn{}, fmt.Errorf("%w: %s declares no oauth2 sign-in that writes %s", ErrNoSignIn, pluginID, field)
}

// covered refuses a sign-in whose authorize or token URL is not https at a host and port a fixed network rule of the approved permissions names. The plugin SDK checks this when the manifest is parsed; Marmot checks it again against what was approved, since it is Marmot that sends the client secret there.
func covered(perms pluginsdk.Permissions, si pluginsdk.HostSignIn) error {
	for name, raw := range map[string]string{"authorize_url": si.AuthorizeURL, "token_url": si.TokenURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" {
			return fmt.Errorf("%w: %s %q is not an https URL", ErrNotCovered, name, raw)
		}
		port := 443
		if p := u.Port(); p != "" {
			if port, err = strconv.Atoi(p); err != nil {
				return fmt.Errorf("%w: %s %q has a port that is not a number", ErrNotCovered, name, raw)
			}
		}
		if !(pluginsdk.Permissions{Network: perms.Network}).Allows(nil, u.Hostname(), port) {
			return fmt.Errorf("%w: the %s is at %s:%d, which no approved network rule names", ErrNotCovered, name, u.Hostname(), port)
		}
	}
	return nil
}

// SignIns lists a plugin's oauth2 sign-ins and whether each is set up.
func (s *Service) SignIns(ctx context.Context, pluginID string) ([]SignIn, error) {
	perms, all, err := s.signIns(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	out := make([]SignIn, 0, len(all))
	for _, si := range all {
		item := SignIn{TokenField: si.TokenField, AuthorizeURL: si.AuthorizeURL, TokenURL: si.TokenURL, Scopes: append([]string{}, si.Scopes...)}
		if err := covered(perms, si); err != nil {
			item.Problem = err.Error()
		}
		app, err := s.store.app(ctx, pluginID, si.TokenField)
		if err != nil {
			return nil, err
		}
		if app != nil {
			item.Configured, item.ClientID = true, app.clientID
		}
		out = append(out, item)
	}
	return out, nil
}

// SetApp registers the OAuth app an administrator created at the provider for one of a plugin's sign-ins. The client secret is stored encrypted and never returned. Changing the app ends the connections made through the old one.
func (s *Service) SetApp(ctx context.Context, pluginID, field, clientID, clientSecret, actor string) error {
	if _, err := s.signIn(ctx, pluginID, field); err != nil {
		return err
	}
	clientID, clientSecret = strings.TrimSpace(clientID), strings.TrimSpace(clientSecret)
	if clientID == "" || clientSecret == "" || len(clientID) > maxClientField || len(clientSecret) > maxClientField {
		return fmt.Errorf("%w: a client ID and a client secret are both needed", ErrNotSetUp)
	}
	return s.store.putApp(ctx, pluginID, field, clientID, clientSecret, actor)
}

// DeleteApp removes the OAuth app of a sign-in and every connection made through it.
func (s *Service) DeleteApp(ctx context.Context, pluginID, field string) error {
	return s.store.deleteApp(ctx, pluginID, field)
}

// flow is what a connect carries between leaving for the provider and coming back, sealed into a cookie: the browser holds it but can neither read nor change it.
type flow struct {
	State       string `json:"st"`
	Verifier    string `json:"v"`
	User        string `json:"u"`
	PluginID    string `json:"p"`
	Field       string `json:"f"`
	RedirectURI string `json:"r"`
}

// Started is a connect under way: the provider page to open, and the sealed cookie that must come back with it.
type Started struct {
	URL    string
	Cookie string
}

// Start begins a connect for a plugin's sign-in on behalf of user, coming back to redirectURI. The PKCE verifier and the state stay in the sealed cookie; only the challenge goes to the provider.
func (s *Service) Start(ctx context.Context, pluginID, field, user, redirectURI string) (*Started, error) {
	si, err := s.signIn(ctx, pluginID, field)
	if err != nil {
		return nil, err
	}
	app, err := s.store.app(ctx, pluginID, field)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, fmt.Errorf("%w: an administrator registers an OAuth app for %s's %s sign-in first", ErrNotSetUp, pluginID, field)
	}
	state, err := randomToken()
	if err != nil {
		return nil, err
	}
	verifier, err := randomToken()
	if err != nil {
		return nil, err
	}
	cookie, err := s.keys.seal(purposeFlow, flow{State: state, Verifier: verifier, User: user, PluginID: pluginID, Field: field, RedirectURI: redirectURI}, flowTTL, s.now())
	if err != nil {
		return nil, err
	}
	authorize, err := url.Parse(si.AuthorizeURL)
	if err != nil {
		return nil, err
	}
	challenge := sha256.Sum256([]byte(verifier))
	q := authorize.Query()
	q.Set("response_type", "code")
	q.Set("client_id", app.clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	q.Set("code_challenge_method", "S256")
	if len(si.Scopes) > 0 {
		q.Set("scope", strings.Join(si.Scopes, " "))
	}
	authorize.RawQuery = q.Encode()
	return &Started{URL: authorize.String(), Cookie: cookie}, nil
}

// CheckState reports whether state is the one the sealed cookie was started with, for the callback page, which has no signed-in user to check.
func (s *Service) CheckState(cookie, state string) bool {
	var f flow
	if err := s.keys.open(purposeFlow, cookie, &f, s.now()); err != nil {
		return false
	}
	return state != "" && subtle.ConstantTimeCompare([]byte(f.State), []byte(state)) == 1
}

// Connected is a finished connect: the grant to save in the pipeline's setting, and what it is for.
type Connected struct {
	// Grant is a credential: it goes into the plugin's TokenField setting and is never shown.
	Grant      string `json:"grant"`
	PluginID   string `json:"plugin_id"`
	TokenField string `json:"token_field"`
} // @name CommunityPluginConnected

// Finish completes a connect the same user started: the state must match the sealed cookie, then the code is traded at the token URL with the PKCE verifier and the client secret. The refresh token and the first access token are stored encrypted; only a grant naming the connection is returned.
func (s *Service) Finish(ctx context.Context, cookie, code, state, user string) (*Connected, error) {
	var f flow
	if err := s.keys.open(purposeFlow, cookie, &f, s.now()); err != nil {
		return nil, ErrFlow
	}
	if code == "" || state == "" || subtle.ConstantTimeCompare([]byte(f.State), []byte(state)) != 1 || subtle.ConstantTimeCompare([]byte(f.User), []byte(user)) != 1 {
		return nil, ErrFlow
	}
	si, err := s.signIn(ctx, f.PluginID, f.Field)
	if err != nil {
		return nil, err
	}
	app, err := s.store.app(ctx, f.PluginID, f.Field)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, fmt.Errorf("%w: the OAuth app of %s's %s sign-in was removed while connecting", ErrNotSetUp, f.PluginID, f.Field)
	}
	tok, err := s.exchange(ctx, si.TokenURL, app, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {f.RedirectURI},
		"code_verifier": {f.Verifier},
	})
	if err != nil {
		return nil, err
	}
	id, err := s.store.putConnection(ctx, f.PluginID, f.Field, app.clientID, tok, s.now(), user)
	if err != nil {
		return nil, err
	}
	grant, err := s.keys.signGrant(grantClaims{Connection: id, PluginID: f.PluginID, Field: f.Field})
	if err != nil {
		return nil, err
	}
	return &Connected{Grant: grant, PluginID: f.PluginID, TokenField: f.Field}, nil
}

// Inject writes a fresh access token into each oauth2 sign-in setting of a decrypted, in-memory community plugin config that holds a grant, refreshing it at the token URL when it is about to expire, and returns the settings it set so the caller can redact them. A setting holding anything else, such as a token its owner pasted, is left alone. perms are the plugin's approved permissions.
//
// The config must never be persisted after this: it holds a live credential.
func (s *Service) Inject(ctx context.Context, pluginID string, perms pluginsdk.Permissions, config map[string]any) ([]string, error) {
	var set []string
	for _, si := range perms.SignIn {
		if si.Type != pluginsdk.HostSignInOAuth2 {
			continue
		}
		raw, _ := config[si.TokenField].(string)
		if !strings.HasPrefix(raw, GrantPrefix) {
			continue
		}
		if s == nil {
			return nil, fmt.Errorf("%w: %v", ErrConnection, ErrUnavailable)
		}
		if err := covered(perms, si); err != nil {
			return nil, err
		}
		g, err := s.keys.verifyGrant(raw)
		if err != nil || g.PluginID != pluginID || g.Field != si.TokenField {
			return nil, fmt.Errorf("%w: connect %s's %s sign-in again", ErrConnection, pluginID, si.TokenField)
		}
		token, err := s.accessToken(ctx, g, si)
		if err != nil {
			return nil, err
		}
		githubconnect.SetConfigKey(config, si.TokenField, token)
		set = append(set, si.TokenField)
	}
	return set, nil
}

// accessToken returns a stored access token that is good for a while yet, or refreshes it. The connection's row is locked while refreshing, so two replicas never spend one refresh token twice.
func (s *Service) accessToken(ctx context.Context, g *grantClaims, si pluginsdk.HostSignIn) (string, error) {
	var token string
	err := s.store.withConnection(ctx, g.Connection, g.PluginID, g.Field, s.now(), func(c *connection) (*tokenResponse, error) {
		app, err := s.store.app(ctx, g.PluginID, g.Field)
		if err != nil {
			return nil, err
		}
		if app == nil || app.clientID != c.clientID {
			return nil, fmt.Errorf("%w: the OAuth app of %s's %s sign-in changed; connect again", ErrConnection, g.PluginID, g.Field)
		}
		if c.accessToken != "" && c.expiresAt != nil && s.now().Add(refreshMargin).Before(*c.expiresAt) {
			token = c.accessToken
			return nil, nil
		}
		if c.refreshToken == "" {
			if c.accessToken != "" && c.expiresAt == nil {
				token = c.accessToken
				return nil, nil
			}
			return nil, fmt.Errorf("%w: the provider gave no refresh token and the access token expired; connect %s's %s sign-in again", ErrConnection, g.PluginID, g.Field)
		}
		tok, err := s.exchange(ctx, si.TokenURL, app, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.refreshToken}})
		if err != nil {
			return nil, err
		}
		if tok.RefreshToken == "" {
			tok.RefreshToken = c.refreshToken
		}
		token = tok.AccessToken
		return tok, nil
	})
	return token, err
}
