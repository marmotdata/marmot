// Package githubapp connects GitHub pipelines through a GitHub App the instance's administrators set up, Marmot holding the App's key itself. It is the open source counterpart of the Marmot Cloud broker and runs the same flow in process: the user signs in to GitHub, Marmot lists the installations and repositories that user can reach, and the pipeline gets a grant this instance alone can trade for a one-hour installation token limited to those repositories.
package githubapp

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/rs/zerolog/log"
)

const (
	// BasePath is where every route of the App's own flow lives, and the path its cookies are scoped to.
	BasePath = "/api/v1/integrations/github/app"
	// returnPath is the connect callback the browser ends on, served by the shared connect handler.
	returnPath = "/api/v1/integrations/github/callback"
	// flowTTL bounds every step of a connect, as the broker's does.
	flowTTL = 10 * time.Minute
	// cacheMargin is how long before expiry a cached token is replaced.
	cacheMargin = 30 * time.Minute

	defaultAPIURL = "https://api.github.com"
	defaultWebURL = "https://github.com"
)

var (
	// readPermissions are what discovery's token holds.
	readPermissions = map[string]string{
		"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read",
	}
	// appPermissions are what an App created from Marmot's manifest asks for: readPermissions and what the tools that read need besides.
	appPermissions = map[string]string{
		"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read", "checks": "read", "statuses": "read", "actions": "read",
	}
	// writePermissions are what a write token needs. An App only has them when an owner grants them on GitHub and each installation accepts.
	writePermissions = map[string]string{
		"metadata": "read", "issues": "read", "contents": "write", "pull_requests": "write",
	}
	// writeExtras are added to a write token at the level the installation holds, up to the one here: the issue tools need Issues write and the workflow run tools Actions, so an owner who grants them gets those tools, and an App granted neither keeps the pull request tools. A read token never holds them.
	writeExtras = map[string]string{"issues": "write", "actions": "write"}
	// levels orders the access levels writeExtras can grant.
	levels = map[string]int{"read": 1, "write": 2}
)

// gitHub is githubClient, narrowed for tests.
type gitHub interface {
	mint(ctx context.Context, installation int64, repoIDs []int64, permissions map[string]string) (*InstallationToken, error)
	exchange(ctx context.Context, code, verifier, redirectURI string) (string, error)
	user(ctx context.Context, userToken string) (*account, error)
	userInstallations(ctx context.Context, userToken string) ([]Installation, error)
	app(ctx context.Context) (*appInfo, error)
	installation(ctx context.Context, id int64) (*installationInfo, error)
	repository(ctx context.Context, token, owner, name string) (*ghRepo, error)
	repositories(ctx context.Context, token string) ([]ghRepo, error)
	collaborator(ctx context.Context, token, owner, name, login string) (*collaborator, error)
	revoke(ctx context.Context, token string) error
}

// Service is the instance's GitHub App: a githubconnect.Provider, the routes of its browser flow and the settings that set it up.
type Service struct {
	store  *store
	keys   *keys
	apiURL string
	webURL string
	http   *http.Client
	now    func() time.Time
	// newClient builds the GitHub client for an App; tests replace it.
	newClient func(rec *record, sec *secrets) (gitHub, error)

	mu     sync.Mutex
	client gitHub
	// clientFor is the stored record the cached client was built from, so a changed App builds a new one.
	clientFor record

	cache *tokenCache
	tools toolState

	// AllowUser, when set, says whether a user may still set up the App; creating one from a manifest asks it again when GitHub sends the browser back, which can be up to an hour later.
	AllowUser func(ctx context.Context, userID string) (bool, error)
}

// New returns the service, or nil when the instance has no encryption key: the App's key could not be stored safely, nor grants signed.
func New(settingsStore settings.Store, enc *crypto.Encryptor, encryptionKey []byte) *Service {
	if settingsStore == nil || enc == nil {
		return nil
	}
	k, err := newKeys(encryptionKey)
	if err != nil {
		log.Warn().Err(err).Msg("GitHub App connections are unavailable")
		return nil
	}
	s := &Service{
		store:  &store{settings: settingsStore, enc: enc},
		keys:   k,
		apiURL: defaultAPIURL,
		webURL: defaultWebURL,
		http:   newHTTPClient(),
		now:    time.Now,
		cache:  newTokenCache(10000),
	}
	s.newClient = func(rec *record, sec *secrets) (gitHub, error) {
		key, err := parsePrivateKey(sec.privateKey)
		if err != nil {
			return nil, err
		}
		return newGitHubClient(s.apiURL, s.webURL, strconv.FormatInt(rec.AppID, 10), rec.ClientID, sec.clientSecret, key)
	}
	return s
}

// GrantPrefix implements githubconnect.Provider.
func (s *Service) GrantPrefix() string { return GrantPrefix }

// Configured implements githubconnect.AppProvider.
func (s *Service) Configured(ctx context.Context) (bool, error) {
	rec, err := s.store.get(ctx)
	return rec != nil, err
}

// current returns the App set up now and a client acting as it, or nil when there is none.
func (s *Service) current(ctx context.Context) (*record, gitHub, error) {
	rec, err := s.store.get(ctx)
	if err != nil || rec == nil {
		return nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil && s.clientFor == *rec {
		return rec, s.client, nil
	}
	sec, err := s.store.secrets(rec)
	if err != nil {
		return nil, nil, err
	}
	gh, err := s.newClient(rec, sec)
	if err != nil {
		return nil, nil, err
	}
	s.client, s.clientFor = gh, *rec
	return rec, gh, nil
}

// session is what a connect started with, sealed into the URL the browser opens.
type session struct {
	AppID       int64  `json:"app"`
	ReturnURL   string `json:"ret"`
	ClientState string `json:"cs"`
	Write       bool   `json:"w,omitempty"`
}

// origin returns the scheme and host of a URL that must be this Marmot's connect callback, or false.
func origin(returnURL string) (string, bool) {
	u, err := url.Parse(returnURL)
	if err != nil || !secureOrigin(u) || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Path != returnPath || u.RawPath != "" {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// Session implements githubconnect.Provider. The URL is this Marmot's own start page, which signs the user in to GitHub.
func (s *Service) Session(ctx context.Context, returnURL, clientState string, write bool) (string, error) {
	rec, _, err := s.current(ctx)
	if err != nil {
		return "", err
	}
	if rec == nil {
		return "", githubconnect.ErrNotAvailable
	}
	base, ok := origin(returnURL)
	if !ok {
		return "", errors.New("the return URL is not this Marmot's GitHub callback")
	}
	sealed, err := s.keys.sealValue(purposeSession, session{AppID: rec.AppID, ReturnURL: returnURL, ClientState: clientState, Write: write}, flowTTL, s.now())
	if err != nil {
		return "", err
	}
	return base + BasePath + "/connect?s=" + url.QueryEscape(sealed), nil
}

// result is what the browser carries back to the connect callback once the user has chosen an installation.
type result struct {
	AppID       int64  `json:"app"`
	ID          int64  `json:"id"`
	Account     string `json:"a"`
	AccountType string `json:"t"`
	Read        []byte `json:"r"`
	Write       []byte `json:"w,omitempty"`
	// PersonID and Person are who signed in to GitHub to connect, by the id and login they have there.
	PersonID int64  `json:"pid"`
	Person   string `json:"p"`
}

// Redeem implements githubconnect.Provider.
func (s *Service) Redeem(ctx context.Context, code string) (*githubconnect.Redemption, error) {
	var res result
	if err := s.keys.open(purposeResult, code, &res, s.now()); err != nil {
		return nil, &githubconnect.Error{Op: "redeem", Status: http.StatusBadRequest, Message: "invalid or expired code"}
	}
	rec, _, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.AppID != res.AppID {
		return nil, &githubconnect.Error{Op: "redeem", Status: http.StatusConflict, Message: "the GitHub App changed while connecting; connect again"}
	}
	read, err := unpackIDs(res.Read)
	if err != nil || len(read) == 0 {
		return nil, &githubconnect.Error{Op: "redeem", Status: http.StatusBadRequest, Message: "invalid or expired code"}
	}
	write, err := unpackIDs(res.Write)
	if err != nil {
		return nil, &githubconnect.Error{Op: "redeem", Status: http.StatusBadRequest, Message: "invalid or expired code"}
	}
	grant, err := s.keys.signGrant(Grant{
		AppID: res.AppID, Installation: res.ID, Account: res.Account,
		Read: read, Write: write, IssuedAt: s.now().Unix(), PersonID: res.PersonID, Person: res.Person,
	})
	if err != nil {
		return nil, err
	}
	return &githubconnect.Redemption{
		Grant:             grant,
		Installation:      githubconnect.Installation{ID: res.ID, Account: res.Account, AccountType: res.AccountType},
		Repositories:      len(read),
		WriteRepositories: len(write),
	}, nil
}

// Token implements githubconnect.Provider.
func (s *Service) Token(ctx context.Context, grant string, write bool) (*githubconnect.Token, error) {
	g, err := s.keys.verifyGrant(grant)
	if err != nil {
		return nil, &githubconnect.Error{Op: "mint token", Status: http.StatusForbidden, Message: "the GitHub connection is not valid on this Marmot; connect to GitHub again"}
	}
	rec, gh, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.AppID != g.AppID {
		return nil, &githubconnect.Error{Op: "mint token", Status: http.StatusForbidden, Message: "the GitHub App this pipeline was connected with is no longer set up; connect to GitHub again"}
	}
	repos := g.Read
	if write {
		if len(g.Write) == 0 {
			return nil, &githubconnect.Error{Op: "mint token", Status: http.StatusForbidden, Message: "this connection does not allow changes"}
		}
		repos = g.Write
	}
	key := cacheKey(grant, write)
	if tok, ok := s.cache.get(key, s.now()); ok {
		return &githubconnect.Token{Value: tok.Token, ExpiresAt: tok.ExpiresAt, AppSlug: rec.Slug}, nil
	}
	perms := readPermissions
	if write {
		perms = writeSet(ctx, gh, g.Installation)
	}
	tok, err := gh.mint(ctx, g.Installation, repos, perms)
	if err != nil {
		var ae *apiError
		// GitHub refuses a token asking for more than the installation holds, so a refused write token may be an App that was only given read.
		if write && errors.As(err, &ae) && !ae.Limited && (ae.Status == http.StatusUnprocessableEntity || ae.Status == http.StatusForbidden) {
			if why := s.checkWrite(ctx, gh, rec, g.Installation); why != nil {
				return nil, why.err()
			}
		}
		return nil, mintError(err)
	}
	s.cache.put(key, tok, s.now())
	return &githubconnect.Token{Value: tok.Token, ExpiresAt: tok.ExpiresAt, AppSlug: rec.Slug}, nil
}

// mintError says why GitHub issued no token. A rate limit passes by itself, so it is never taken for a connection that is gone, though GitHub answers both with 403.
func mintError(err error) *githubconnect.Error {
	var ae *apiError
	if !errors.As(err, &ae) {
		return &githubconnect.Error{Op: "mint token", Status: http.StatusBadGateway, Message: "GitHub did not answer; try again in a moment", Reason: githubconnect.ReasonNoAnswer}
	}
	switch {
	case ae.Limited:
		return &githubconnect.Error{Op: "mint token", Status: http.StatusTooManyRequests, Message: "GitHub takes no more requests from this App for now; try again in a few minutes", Reason: githubconnect.ReasonLimited, RetryAfter: ae.Wait}
	case ae.Status == http.StatusNotFound || ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden:
		return &githubconnect.Error{Op: "mint token", Status: http.StatusForbidden, Message: "the GitHub App is no longer installed or no longer grants access; connect to GitHub again", Reason: githubconnect.ReasonConnectAgain}
	case ae.Status == http.StatusUnprocessableEntity:
		return &githubconnect.Error{Op: "mint token", Status: http.StatusConflict, Message: "some repositories are no longer available to the GitHub App; connect to GitHub again", Reason: githubconnect.ReasonConnectAgain}
	}
	return &githubconnect.Error{Op: "mint token", Status: http.StatusBadGateway, Message: "GitHub did not answer; try again in a moment", Reason: githubconnect.ReasonNoAnswer}
}

// writeSet is writePermissions with each of writeExtras the installation holds, at its level there but no higher than writeExtras allows. When GitHub cannot say what the installation holds it is writePermissions alone.
func writeSet(ctx context.Context, gh gitHub, installation int64) map[string]string {
	perms := maps.Clone(writePermissions)
	inst, err := gh.installation(ctx, installation)
	if err != nil || inst == nil {
		return perms
	}
	for name, most := range writeExtras {
		level := inst.Permissions[name]
		if levels[level] > levels[most] {
			level = most
		}
		if levels[level] > levels[perms[name]] {
			perms[name] = level
		}
	}
	return perms
}

// secureOrigin reports whether GitHub may send credentials back to u: https, or plain http on this machine, which GitHub and browsers allow for development.
func secureOrigin(u *url.URL) bool {
	if u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
