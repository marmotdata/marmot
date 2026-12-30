package githubapp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// manifestCookieName binds GitHub's redirect after creating an App to the browser and user that asked for it.
const manifestCookieName = "marmot_github_app_manifest"

// SettingsPath is the page an administrator sets the App up on, where creating one from a manifest returns to.
const SettingsPath = "/settings/integrations"

// manifestTTL is how long someone has to finish creating the App on GitHub.
const manifestTTL = 20 * time.Minute

var (
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	// ErrNoApp is returned when an operation needs an App and none is set up.
	ErrNoApp = errors.New("no GitHub App is set up")
)

// View is the App as the settings page shows it. It carries nothing secret.
type View struct {
	Configured bool   `json:"configured"`
	AppID      int64  `json:"app_id,omitempty"`
	Slug       string `json:"slug,omitempty"`
	Name       string `json:"name,omitempty"`
	Owner      string `json:"owner,omitempty"`
	HTMLURL    string `json:"html_url,omitempty"`
	InstallURL string `json:"install_url,omitempty"`
	// SettingsURL lists the GitHub Apps the owner has, where an owner of the App chooses Edit and then Permissions & events to change what it may do. Empty when GitHub cannot say who owns it.
	SettingsURL string    `json:"settings_url,omitempty"`
	SetUpAt     time.Time `json:"set_up_at,omitzero"`
} // @name GitHubAppView

// View returns the App set up now.
func (s *Service) View(ctx context.Context) (*View, error) {
	rec, err := s.store.get(ctx)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return &View{}, nil
	}
	ownerType := rec.OwnerType
	if ownerType == "" {
		// Apps set up before Marmot kept the owner's type: ask GitHub, and leave the link out if it cannot say.
		if _, gh, err := s.current(ctx); err == nil && gh != nil {
			if info, err := gh.app(ctx); err == nil && info != nil {
				ownerType = info.Owner.Type
			}
		}
	}
	return &View{
		Configured: true, AppID: rec.AppID, Slug: rec.Slug, Name: rec.Name, Owner: rec.Owner,
		HTMLURL: rec.HTMLURL, InstallURL: s.installURL(rec), SettingsURL: s.appSettingsURL(rec.Owner, ownerType), SetUpAt: rec.SetUpAt,
	}, nil
}

// manifestState is the sealed cookie a manifest flow starts with.
type manifestState struct {
	State string `json:"st"`
	User  string `json:"u"`
	Root  string `json:"r"`
}

// ManifestStart is what the browser posts to GitHub to create the App: a form with the manifest, sent to URL.
type ManifestStart struct {
	URL      string `json:"url"`
	Manifest string `json:"manifest"`
} // @name GitHubAppManifestStart

// StartManifest prepares creating an App on GitHub for this Marmot, at root, owned by the organisation owner or, when empty, by the user's own GitHub account. It sets the cookie GitHub's redirect back is checked against.
func (s *Service) StartManifest(w http.ResponseWriter, root, owner, name, userID string) (*ManifestStart, error) {
	root = strings.TrimRight(root, "/")
	u, err := url.Parse(root)
	if err != nil || u.Host == "" || u.Path != "" {
		return nil, errors.New("marmot's public URL is not known; set server.root_url")
	}
	// GitHub hands the new App's private key back to this address, so it must not travel in the clear.
	if !secureOrigin(u) {
		return nil, errors.New("creating a GitHub App needs Marmot to be served over https")
	}
	if owner != "" && !ownerPattern.MatchString(owner) {
		return nil, errors.New("that is not a GitHub organisation name")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Marmot " + u.Hostname()
	}
	// GitHub's own limit on App names.
	if len([]rune(name)) > 34 {
		name = string([]rune(name)[:34])
	}
	state, err := randomToken()
	if err != nil {
		return nil, err
	}
	manifest, err := json.Marshal(map[string]any{
		"name":                     name,
		"url":                      root,
		"redirect_url":             root + BasePath + "/created",
		"callback_urls":            []string{root + BasePath + "/oauth"},
		"setup_url":                root + BasePath + "/setup",
		"setup_on_update":          true,
		"public":                   false,
		"request_oauth_on_install": false,
		// Marmot never listens for GitHub's events, so the hook is off; GitHub still wants an address for it.
		"hook_attributes": map[string]any{"url": root, "active": false},
		// Read only: most pipelines only read, and an owner grants write on GitHub when a feature needs it.
		"default_permissions": appPermissions,
		"default_events":      []string{},
	})
	if err != nil {
		return nil, err
	}
	cookie, err := s.keys.sealValue(purposeManifest, manifestState{State: state, User: userID, Root: root}, manifestTTL, s.now())
	if err != nil {
		return nil, err
	}
	setCookie(w, root, manifestCookieName, cookie, int(manifestTTL.Seconds()))
	target := s.webURL + "/settings/apps/new"
	if owner != "" {
		target = s.webURL + "/organizations/" + url.PathEscape(owner) + "/settings/apps/new"
	}
	return &ManifestStart{URL: target + "?state=" + url.QueryEscape(state), Manifest: string(manifest)}, nil
}

// HandleCreated is where GitHub sends the browser once the App exists. The code in the URL is traded for the App's credentials, which are stored, and the browser goes back to the settings page.
func (s *Service) HandleCreated(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(manifestCookieName)
	var ms manifestState
	if err != nil || s.keys.open(purposeManifest, c.Value, &ms, s.now()) != nil {
		s.page(w, http.StatusBadRequest, "This setup has expired", "Go back to Marmot's settings and create the GitHub App again.")
		return
	}
	clearCookie(w, ms.Root, manifestCookieName)
	back := func(outcome string) {
		http.Redirect(w, r, ms.Root+SettingsPath+"?github="+outcome, http.StatusSeeOther)
	}
	q := r.URL.Query()
	code := q.Get("code")
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(ms.State)) != 1 || code == "" || len(code) > 256 {
		back("failed")
		return
	}
	if s.AllowUser != nil {
		if ok, err := s.AllowUser(r.Context(), ms.User); err != nil || !ok {
			log.Warn().Err(err).Str("user_id", ms.User).Msg("Refused a GitHub App created by someone who can no longer set it up")
			back("failed")
			return
		}
	}
	conv, err := convertManifest(r.Context(), s.http, s.apiURL, code)
	if err != nil {
		log.Warn().Err(err).Msg("Converting a GitHub App manifest failed")
		back("failed")
		return
	}
	rec := record{
		AppID: conv.ID, Slug: conv.Slug, Name: conv.Name, Owner: conv.Owner.Login, OwnerType: conv.Owner.Type,
		HTMLURL: conv.HTMLURL, ClientID: conv.ClientID, SetUpAt: s.now().UTC(),
	}
	if err := s.save(r.Context(), rec, secrets{clientSecret: conv.ClientSecret, privateKey: []byte(conv.PEM)}, ms.User); err != nil {
		log.Error().Err(err).Msg("Saving the new GitHub App failed")
		back("failed")
		return
	}
	log.Info().Int64("app_id", conv.ID).Str("slug", conv.Slug).Str("user_id", ms.User).Msg("Created a GitHub App for connecting pipelines")
	back("created")
}

// ExistingApp is an App someone already has, entered by hand.
type ExistingApp struct {
	AppID        string `json:"app_id"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	PrivateKey   string `json:"private_key"`
} // @name GitHubExistingApp

// SaveExisting checks an App's credentials against GitHub and stores them.
func (s *Service) SaveExisting(ctx context.Context, in ExistingApp, userID string) (*View, error) {
	appID, err := strconv.ParseInt(strings.TrimSpace(in.AppID), 10, 64)
	if err != nil || appID <= 0 {
		return nil, errors.New("the App ID is the number on the App's settings page")
	}
	clientID := strings.TrimSpace(in.ClientID)
	clientSecret := strings.TrimSpace(in.ClientSecret)
	if clientID == "" || clientSecret == "" {
		return nil, errors.New("the client ID and a client secret are both needed")
	}
	sec := secrets{clientSecret: clientSecret, privateKey: []byte(strings.TrimSpace(in.PrivateKey))}
	rec := record{AppID: appID, ClientID: clientID}
	gh, err := s.newClient(&rec, &sec)
	if err != nil {
		return nil, errors.New("the private key is not a GitHub App key; paste the whole .pem file")
	}
	info, err := gh.app(ctx)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusNotFound) {
			return nil, errors.New("GitHub did not accept the private key for that App ID")
		}
		return nil, errors.New("GitHub could not be reached to check the App; try again")
	}
	rec.Slug, rec.Name, rec.Owner, rec.OwnerType, rec.HTMLURL, rec.SetUpAt = info.Slug, info.Name, info.Owner.Login, info.Owner.Type, info.HTMLURL, s.now().UTC()
	if err := s.save(ctx, rec, sec, userID); err != nil {
		return nil, err
	}
	log.Info().Int64("app_id", appID).Str("slug", info.Slug).Str("user_id", userID).Msg("Set up an existing GitHub App for connecting pipelines")
	return s.View(ctx)
}

// Remove forgets the App. Pipelines connected through it stop working until they are connected again or given a token.
func (s *Service) Remove(ctx context.Context, userID string) error {
	if err := s.store.remove(ctx, userID); err != nil {
		return err
	}
	s.forget()
	log.Info().Str("user_id", userID).Msg("Removed the GitHub App for connecting pipelines")
	return nil
}

func (s *Service) save(ctx context.Context, rec record, sec secrets, by string) error {
	if err := s.store.put(ctx, rec, sec, by); err != nil {
		return err
	}
	s.forget()
	return nil
}

// forget drops the cached client and tokens, which belong to the App that was set up before.
func (s *Service) forget() {
	s.mu.Lock()
	s.client, s.clientFor = nil, record{}
	s.mu.Unlock()
	s.cache.clear()
	s.tools.clear()
}
