package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// maxRepos is GitHub's limit on repository_ids when minting a token.
	maxRepos = 500
	// maxInstallations bounds the work one callback does on the user's behalf.
	maxInstallations = 25
	perPage          = 100
	maxResponse      = 8 << 20
)

// githubClient talks to GitHub as the App and, during a callback, as the
// user who is connecting. It never logs a token, a code or a response body.
type githubClient struct {
	http         *http.Client
	apiURL       string // https://api.github.com
	webURL       string // https://github.com
	appID        string
	clientID     string
	clientSecret string
	signer       jose.Signer
	now          func() time.Time
}

func parsePrivateKey(pemBytes []byte) (crypto.Signer, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("private key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("private key is neither PKCS#1 nor PKCS#8")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("GitHub App keys are RSA")
	}
	return rk, nil
}

func newGitHubClient(apiURL, webURL, appID, clientID, clientSecret string, key crypto.Signer) (*githubClient, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, err
	}
	return &githubClient{
		http: &http.Client{
			Timeout: 15 * time.Second,
			// GitHub's API does not redirect the calls made here; refusing
			// redirects keeps a token from following one to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		apiURL:       strings.TrimSuffix(apiURL, "/"),
		webURL:       strings.TrimSuffix(webURL, "/"),
		appID:        appID,
		clientID:     clientID,
		clientSecret: clientSecret,
		signer:       signer,
		now:          time.Now,
	}, nil
}

// appJWT authenticates as the App for ten minutes at most, as GitHub
// requires; iat is backdated a minute for clock drift, as GitHub advises.
func (c *githubClient) appJWT() (string, error) {
	now := c.now()
	return jwt.Signed(c.signer).Claims(jwt.Claims{
		Issuer:   c.appID,
		IssuedAt: jwt.NewNumericDate(now.Add(-60 * time.Second)),
		Expiry:   jwt.NewNumericDate(now.Add(9 * time.Minute)),
	}).Serialize()
}

// apiError is a GitHub response that was not a success. Status is kept so
// callers can tell a revoked installation from an outage; the body is not.
type apiError struct {
	Status int
	Op     string
	// Limited is a 403 or 429 for asking too much, which GitHub also uses 403 for.
	Limited bool
	// Wait is how long a Limited answer asks to be left alone, zero when it does not say.
	Wait time.Duration
}

func (e *apiError) Error() string { return fmt.Sprintf("github %s: status %d", e.Op, e.Status) }

func (c *githubClient) do(ctx context.Context, op, method, rawURL, bearer string, body any, out any) (http.Header, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL never carries a secret, but the error is reduced anyway.
		return nil, fmt.Errorf("github %s: request failed", op)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		said, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
		return nil, &apiError{Status: resp.StatusCode, Op: op, Limited: rateLimited(resp, said), Wait: waitOf(resp.Header, c.now())}
	}
	if out != nil {
		dec := json.NewDecoder(io.LimitReader(resp.Body, maxResponse))
		if err := dec.Decode(out); err != nil {
			return nil, fmt.Errorf("github %s: decode response", op)
		}
	}
	return resp.Header, nil
}

// rateLimited reports whether GitHub refused a request for coming too soon. The secondary limits do not always send a header, and then only the message says it.
func rateLimited(resp *http.Response, said []byte) bool {
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return true
	case http.StatusForbidden:
		return resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" || bytes.Contains(bytes.ToLower(said), []byte("rate limit"))
	}
	return false
}

// waitOf is how long an answer asks to be left alone: Retry-After, or until the hourly limit starts afresh once it is used up.
func waitOf(h http.Header, now time.Time) time.Duration {
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s > 0 {
		return min(time.Duration(s)*time.Second, time.Hour)
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if at, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return min(max(time.Unix(at, 0).Sub(now), 0), time.Hour)
		}
	}
	return 0
}

// InstallationToken is a token minted for an installation, with what GitHub says it covers.
type InstallationToken struct {
	Token        string            `json:"token"`
	ExpiresAt    time.Time         `json:"expires_at"`
	Permissions  map[string]string `json:"permissions"`
	Repositories []ghRepo          `json:"repositories"`
}

// mint creates an installation token limited to repoIDs and permissions.
func (c *githubClient) mint(ctx context.Context, installation int64, repoIDs []int64, permissions map[string]string) (*InstallationToken, error) {
	if len(repoIDs) == 0 || len(repoIDs) > maxRepos {
		return nil, errors.New("repository count out of range")
	}
	appToken, err := c.appJWT()
	if err != nil {
		return nil, err
	}
	var tok InstallationToken
	u := c.apiURL + "/app/installations/" + strconv.FormatInt(installation, 10) + "/access_tokens"
	if _, err := c.do(ctx, "mint", http.MethodPost, u, appToken, map[string]any{
		"repository_ids": repoIDs,
		"permissions":    permissions,
	}, &tok); err != nil {
		return nil, err
	}
	if tok.Token == "" || tok.ExpiresAt.IsZero() {
		return nil, errors.New("github mint: empty token")
	}
	return &tok, nil
}

// exchange trades an authorization code and its PKCE verifier for a user
// token. The token is returned to the caller only; it is never stored.
func (c *githubClient) exchange(ctx context.Context, code, verifier, redirectURI string) (string, error) {
	form := url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webURL+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", errors.New("github exchange: request failed")
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return "", errors.New("github exchange: decode response")
	}
	// GitHub answers a bad code with 200 and an error field.
	if resp.StatusCode != http.StatusOK || out.Error != "" || out.AccessToken == "" {
		return "", fmt.Errorf("github exchange: refused (%s)", sanitizeCode(out.Error))
	}
	return out.AccessToken, nil
}

// sanitizeCode keeps GitHub's error code readable in a log without letting
// it carry anything else.
func sanitizeCode(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, s)
}

// Installation is one installation of the App the user can reach, with the
// repositories in it they can reach and what they can do in each.
type Installation struct {
	ID          int64        `json:"id"`
	Account     string       `json:"account"`
	AccountType string       `json:"account_type"`
	Repos       []Repository `json:"repos"`
	// TooMany means the user can reach more repositories than one grant can
	// hold; the installation is shown but cannot be chosen.
	TooMany bool `json:"too_many,omitempty"`
}

type Repository struct {
	ID       int64  `json:"id"`
	FullName string `json:"name"`
	Push     bool   `json:"push"`
}

type ghInstallation struct {
	ID      int64 `json:"id"`
	AppID   int64 `json:"app_id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
}

type ghRepo struct {
	ID          int64  `json:"id"`
	FullName    string `json:"full_name"`
	Private     bool   `json:"private"`
	Permissions struct {
		Pull bool `json:"pull"`
		Push bool `json:"push"`
	} `json:"permissions"`
}

// userInstallations lists the App's installations the user can reach and,
// in each, the repositories GitHub says the user has explicit access to.
// Only repositories the user can pull are kept. GitHub lists an
// installation to anyone who can reach one of its repositories, so the
// repositories, not the installation, are what a grant may cover.
func (c *githubClient) userInstallations(ctx context.Context, userToken string) ([]Installation, error) {
	appID, err := strconv.ParseInt(c.appID, 10, 64)
	if err != nil {
		return nil, errors.New("app id is not numeric")
	}
	var all []ghInstallation
	for page := 1; ; page++ {
		var resp struct {
			TotalCount    int              `json:"total_count"`
			Installations []ghInstallation `json:"installations"`
		}
		u := fmt.Sprintf("%s/user/installations?per_page=%d&page=%d", c.apiURL, perPage, page)
		if _, err := c.do(ctx, "list installations", http.MethodGet, u, userToken, nil, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Installations...)
		if len(resp.Installations) < perPage || len(all) >= resp.TotalCount || page >= 3 {
			break
		}
	}
	var out []Installation
	for _, gi := range all {
		// The endpoint is scoped to the App the user token was issued for;
		// the check is kept so a misconfigured client id cannot widen it.
		if gi.AppID != appID || gi.ID <= 0 {
			continue
		}
		if len(out) >= maxInstallations {
			break
		}
		inst := Installation{ID: gi.ID, Account: gi.Account.Login, AccountType: gi.Account.Type}
		repos, tooMany, err := c.userRepos(ctx, userToken, gi.ID)
		if err != nil {
			return nil, err
		}
		inst.Repos, inst.TooMany = repos, tooMany
		out = append(out, inst)
	}
	return out, nil
}

func (c *githubClient) userRepos(ctx context.Context, userToken string, installation int64) ([]Repository, bool, error) {
	var repos []Repository
	seen := 0
	for page := 1; ; page++ {
		var resp struct {
			TotalCount   int      `json:"total_count"`
			Repositories []ghRepo `json:"repositories"`
		}
		u := fmt.Sprintf("%s/user/installations/%d/repositories?per_page=%d&page=%d", c.apiURL, installation, perPage, page)
		if _, err := c.do(ctx, "list repositories", http.MethodGet, u, userToken, nil, &resp); err != nil {
			return nil, false, err
		}
		if resp.TotalCount > maxRepos {
			return nil, true, nil
		}
		for _, r := range resp.Repositories {
			if r.ID > 0 && r.Permissions.Pull {
				repos = append(repos, Repository{ID: r.ID, FullName: r.FullName, Push: r.Permissions.Push})
			}
		}
		seen += len(resp.Repositories)
		if len(resp.Repositories) < perPage || seen >= resp.TotalCount || page*perPage >= maxRepos {
			break
		}
	}
	return repos, false, nil
}

// account is a person's account on GitHub.
type account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// user reads whose token userToken is.
func (c *githubClient) user(ctx context.Context, userToken string) (*account, error) {
	var out account
	if _, err := c.do(ctx, "read user", http.MethodGet, c.apiURL+"/user", userToken, nil, &out); err != nil {
		return nil, err
	}
	if out.ID <= 0 || out.Login == "" {
		return nil, errors.New("github read user: empty answer")
	}
	return &out, nil
}

func (c *githubClient) repoURL(owner, name string) string {
	return c.apiURL + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// repository reads one repository by its name now. GitHub answers a former name with a redirect, which is an error here.
func (c *githubClient) repository(ctx context.Context, token, owner, name string) (*ghRepo, error) {
	var out ghRepo
	if _, err := c.do(ctx, "read repository", http.MethodGet, c.repoURL(owner, name), token, nil, &out); err != nil {
		return nil, err
	}
	if out.ID <= 0 || out.FullName == "" {
		return nil, errors.New("github read repository: empty answer")
	}
	return &out, nil
}

// repositories lists what an installation token reaches.
func (c *githubClient) repositories(ctx context.Context, token string) ([]ghRepo, error) {
	var out []ghRepo
	for page := 1; page*perPage <= maxRepos; page++ {
		var resp struct {
			TotalCount   int      `json:"total_count"`
			Repositories []ghRepo `json:"repositories"`
		}
		u := fmt.Sprintf("%s/installation/repositories?per_page=%d&page=%d", c.apiURL, perPage, page)
		if _, err := c.do(ctx, "list repositories", http.MethodGet, u, token, nil, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Repositories...)
		if len(resp.Repositories) < perPage || len(out) >= resp.TotalCount {
			break
		}
	}
	return out, nil
}

// collaborator is what a person may do in a repository, counting their teams and the organisation.
type collaborator struct {
	Permission string  `json:"permission"`
	User       account `json:"user"`
}

func (c *githubClient) collaborator(ctx context.Context, token, owner, name, login string) (*collaborator, error) {
	var out collaborator
	if _, err := c.do(ctx, "read collaborator", http.MethodGet, c.repoURL(owner, name)+"/collaborators/"+url.PathEscape(login)+"/permission", token, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// revoke ends an installation token, which signs the request itself.
func (c *githubClient) revoke(ctx context.Context, token string) error {
	_, err := c.do(ctx, "revoke", http.MethodDelete, c.apiURL+"/installation/token", token, nil, nil)
	return err
}

// userAgent is what GitHub sees calling, as it asks every client to say.
const userAgent = "marmot"

// appInfo is what GitHub says about the App its key belongs to.
type appInfo struct {
	ID      int64  `json:"id"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	HTMLURL string `json:"html_url"`
	Owner   struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"owner"`
	// Permissions are what the App asks of every installation, such as contents read or write.
	Permissions map[string]string `json:"permissions"`
}

// installationInfo is what GitHub says about one installation of the App, with the permissions its account has accepted.
type installationInfo struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	Permissions map[string]string `json:"permissions"`
}

// installation reads one installation as the App.
func (c *githubClient) installation(ctx context.Context, id int64) (*installationInfo, error) {
	appToken, err := c.appJWT()
	if err != nil {
		return nil, err
	}
	var out installationInfo
	if _, err := c.do(ctx, "read installation", http.MethodGet, c.apiURL+"/app/installations/"+strconv.FormatInt(id, 10), appToken, nil, &out); err != nil {
		return nil, err
	}
	if out.ID <= 0 {
		return nil, errors.New("github read installation: empty answer")
	}
	return &out, nil
}

// app reads the App as itself, which also proves the key and the App id belong together.
func (c *githubClient) app(ctx context.Context) (*appInfo, error) {
	appToken, err := c.appJWT()
	if err != nil {
		return nil, err
	}
	var out appInfo
	if _, err := c.do(ctx, "read app", http.MethodGet, c.apiURL+"/app", appToken, nil, &out); err != nil {
		return nil, err
	}
	if out.ID <= 0 || out.Slug == "" {
		return nil, errors.New("github read app: empty answer")
	}
	return &out, nil
}

// manifestConversion is what GitHub hands back once someone has created an App from a manifest: everything needed to act as it.
type manifestConversion struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	PEM           string `json:"pem"`
	WebhookSecret string `json:"webhook_secret"`
	Owner         struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"owner"`
}

// convertManifest trades the one-time code GitHub sent the browser back with for the new App's credentials. The code is the only authentication the call needs, and works once, within an hour.
func convertManifest(ctx context.Context, httpClient *http.Client, apiURL, code string) (*manifestConversion, error) {
	c := &githubClient{http: httpClient, apiURL: strings.TrimSuffix(apiURL, "/")}
	var out manifestConversion
	if _, err := c.do(ctx, "convert manifest", http.MethodPost, c.apiURL+"/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &out); err != nil {
		return nil, err
	}
	if out.ID <= 0 || out.Slug == "" || out.ClientID == "" || out.ClientSecret == "" || out.PEM == "" {
		return nil, errors.New("github convert manifest: incomplete answer")
	}
	return &out, nil
}

// newHTTPClient refuses redirects, so a token never follows one to another host.
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
