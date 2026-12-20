package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// jwtBackdate and jwtLifetime follow GitHub's advice: issued a minute
	// in the past for clock drift, and well inside its ten minute ceiling.
	jwtBackdate = 60 * time.Second
	jwtLifetime = 9 * time.Minute
	// tokenRefreshMargin is how long before it expires an installation
	// token is replaced, so no request starts with one about to lapse.
	tokenRefreshMargin = 5 * time.Minute
	// maxKeyFileBytes bounds the private key file; a real one is ~2 KiB.
	maxKeyFileBytes = 64 << 10
)

// appClock is the clock JWTs and token expiry are measured against,
// swapped in tests.
var appClock = time.Now

// appIDPattern is a GitHub App's numeric ID or its client ID, both of
// which GitHub accepts as the JWT issuer.
var appIDPattern = regexp.MustCompile(`^(?:[0-9]{1,19}|Iv[0-9A-Za-z.]{1,40})$`)

// appKey is the App's private key, re-read whenever its file changes, so a
// rotated Kubernetes Secret takes effect without a restart.
type appKey struct {
	mu      sync.Mutex
	path    string
	modTime time.Time
	size    int64
	key     *rsa.PrivateKey
}

func (k *appKey) load() (*rsa.PrivateKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	info, err := os.Stat(k.path)
	if err != nil {
		return nil, fmt.Errorf("reading the GitHub App private key file: %w", err)
	}
	if k.key != nil && info.ModTime().Equal(k.modTime) && info.Size() == k.size {
		return k.key, nil
	}
	if info.Size() > maxKeyFileBytes {
		return nil, errors.New("the GitHub App private key file is too large to be a key")
	}
	data, err := os.ReadFile(k.path)
	if err != nil {
		return nil, fmt.Errorf("reading the GitHub App private key file: %w", err)
	}
	key, err := parseRSAKey(data)
	if err != nil {
		return nil, err
	}
	k.key, k.modTime, k.size = key, info.ModTime(), info.Size()
	return key, nil
}

// parseRSAKey reads a PEM RSA key in PKCS#1, as GitHub issues it, or
// PKCS#8. Errors never quote the file.
func parseRSAKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("the GitHub App private key file holds no PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the GitHub App private key file is not an RSA private key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the GitHub App private key file is not an RSA private key")
	}
	return key, nil
}

// appJWT signs the short-lived RS256 JWT a GitHub App authenticates as.
func appJWT(key *rsa.PrivateKey, issuer string, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-jwtBackdate).Unix(),
		"exp": now.Add(jwtLifetime).Unix(),
		"iss": issuer,
	})
	if err != nil {
		return "", err
	}
	signing := header + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("signing the GitHub App JWT: %w", err)
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// appAuth mints installation tokens for one GitHub App installation.
type appAuth struct {
	appID          string
	installationID int64
	owner          string
	permissions    map[string]string
	key            *appKey
	// now is the clock, swapped in tests.
	now func() time.Time
}

// cachedToken is an installation token and when it stops working.
type cachedToken struct {
	token     string
	expiresAt time.Time
	slug      string
}

// tokenCache holds installation tokens across calls, since the plugin
// process outlives one discovery run or tool call. It is keyed by
// everything that shapes the token, so a changed config never reuses one.
var tokenCache = struct {
	sync.Mutex
	tokens        map[string]cachedToken
	installations map[string]int64
	keys          map[string]*appKey
}{tokens: map[string]cachedToken{}, installations: map[string]int64{}, keys: map[string]*appKey{}}

// sharedKey returns one appKey per file path, so its cache of the parsed
// key is shared too.
func sharedKey(path string) *appKey {
	tokenCache.Lock()
	defer tokenCache.Unlock()
	if k, ok := tokenCache.keys[path]; ok {
		return k
	}
	k := &appKey{path: path}
	tokenCache.keys[path] = k
	return k
}

func (a *appAuth) cacheKey(c *client, installation int64, keyFingerprint string) string {
	perms := slices.Sorted(maps.Keys(a.permissions))
	var b strings.Builder
	for _, p := range perms {
		b.WriteString(p + "=" + a.permissions[p] + ",")
	}
	return strings.Join([]string{c.base.String(), a.appID, strconv.FormatInt(installation, 10), keyFingerprint, b.String()}, "|")
}

func keyFingerprint(key *rsa.PrivateKey) string {
	sum := sha256.Sum256(key.N.Bytes())
	return hex.EncodeToString(sum[:8])
}

// token returns a cached installation token, minting a new one when there
// is none or it expires within tokenRefreshMargin.
func (a *appAuth) token(ctx context.Context, c *client) (cachedToken, error) {
	key, err := a.key.load()
	if err != nil {
		return cachedToken{}, err
	}
	now := a.now()
	fp := keyFingerprint(key)
	installation, err := a.installation(ctx, c, key, fp, now)
	if err != nil {
		return cachedToken{}, err
	}
	ck := a.cacheKey(c, installation, fp)
	tokenCache.Lock()
	cached, ok := tokenCache.tokens[ck]
	tokenCache.Unlock()
	if ok && now.Add(tokenRefreshMargin).Before(cached.expiresAt) {
		return cached, nil
	}

	jwt, err := appJWT(key, a.appID, now)
	if err != nil {
		return cachedToken{}, err
	}
	var body any
	if len(a.permissions) > 0 {
		body = map[string]any{"permissions": a.permissions}
	}
	path := "/app/installations/" + strconv.FormatInt(installation, 10) + "/access_tokens"
	var resp struct {
		Token       string            `json:"token"`
		ExpiresAt   time.Time         `json:"expires_at"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := c.sendJSON(ctx, "Bearer "+jwt, http.MethodPost, path, body, &resp); err != nil {
		if statusOf(err) == http.StatusUnprocessableEntity && len(a.permissions) > 0 {
			return cachedToken{}, fmt.Errorf("the GitHub App installation lacks a permission the enabled features need (%s); grant it on the App, or turn off limit_permissions: %w", describePermissions(a.permissions), err)
		}
		return cachedToken{}, fmt.Errorf("creating a GitHub App installation token: %w", err)
	}
	if resp.Token == "" || resp.ExpiresAt.IsZero() {
		return cachedToken{}, errors.New("creating a GitHub App installation token: GitHub returned no token")
	}
	slug, err := a.slug(ctx, c, jwt, fp)
	if err != nil {
		return cachedToken{}, err
	}
	t := cachedToken{token: resp.Token, expiresAt: resp.ExpiresAt, slug: slug}
	tokenCache.Lock()
	tokenCache.tokens[ck] = t
	tokenCache.Unlock()
	return t, nil
}

// installation is the configured installation ID, or the one GitHub has for
// the owner, found once and remembered.
func (a *appAuth) installation(ctx context.Context, c *client, key *rsa.PrivateKey, fp string, now time.Time) (int64, error) {
	if a.installationID != 0 {
		return a.installationID, nil
	}
	ck := strings.Join([]string{c.base.String(), a.appID, fp, strings.ToLower(a.owner)}, "|")
	tokenCache.Lock()
	id, ok := tokenCache.installations[ck]
	tokenCache.Unlock()
	if ok {
		return id, nil
	}
	jwt, err := appJWT(key, a.appID, now)
	if err != nil {
		return 0, err
	}
	var inst struct {
		ID int64 `json:"id"`
	}
	err = c.sendJSON(ctx, "Bearer "+jwt, http.MethodGet, "/orgs/"+url.PathEscape(a.owner)+"/installation", nil, &inst)
	if isNotFound(err) {
		err = c.sendJSON(ctx, "Bearer "+jwt, http.MethodGet, "/users/"+url.PathEscape(a.owner)+"/installation", nil, &inst)
	}
	if isNotFound(err) {
		return 0, fmt.Errorf("the GitHub App is not installed on %s: install it there, or set installation_id", a.owner)
	}
	if err != nil {
		return 0, fmt.Errorf("finding the GitHub App installation for %s: %w", a.owner, err)
	}
	if inst.ID <= 0 {
		return 0, fmt.Errorf("finding the GitHub App installation for %s: GitHub returned no ID", a.owner)
	}
	tokenCache.Lock()
	tokenCache.installations[ck] = inst.ID
	tokenCache.Unlock()
	return inst.ID, nil
}

// slug is the App's own slug, whose bot writes the plugin's comments, so
// delete_comment can tell them apart without app_slug being set.
func (a *appAuth) slug(ctx context.Context, c *client, jwt, fp string) (string, error) {
	var app struct {
		Slug string `json:"slug"`
	}
	if err := c.sendJSON(ctx, "Bearer "+jwt, http.MethodGet, "/app", nil, &app); err != nil {
		return "", fmt.Errorf("reading the GitHub App: %w", err)
	}
	if app.Slug == "" {
		return "", errors.New("reading the GitHub App: GitHub returned no slug")
	}
	return app.Slug, nil
}

func describePermissions(p map[string]string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(p)) {
		parts = append(parts, k+": "+p[k])
	}
	return strings.Join(parts, ", ")
}

// sendJSON sends one request with an explicit Authorization header, for
// the App endpoints that take the JWT rather than an installation token.
// It is never retried: a JWT lives minutes, and a token request is a write.
func (c *client) sendJSON(ctx context.Context, auth, method, path string, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding the request to %s: %w", path, err)
		}
	}
	_, _, err := c.sendAuth(ctx, auth, method, c.url(path, nil), path, data, out)
	return err
}

// discoveryPermissions are what discovery reads, narrowed by what it is
// set to include.
func (c *Config) discoveryPermissions() map[string]string {
	if !c.limitPermissions() {
		return nil
	}
	p := map[string]string{"metadata": "read", "contents": "read"}
	if c.IncludePullRequests {
		p["pull_requests"] = "read"
	}
	if c.IncludeIssues {
		p["issues"] = "read"
	}
	return p
}

// toolPermissions are what the tools read and, when the runner lets them
// change any repository, write.
func (c *Config) toolPermissions() map[string]string {
	if !c.limitPermissions() {
		return nil
	}
	p := map[string]string{
		"metadata": "read", "contents": "read", "pull_requests": "read",
		"issues": "read", "checks": "read", "statuses": "read",
	}
	if len(c.Tools.Repos) > 0 {
		p["contents"], p["pull_requests"], p["issues"] = "write", "write", "write"
		// GitHub refuses a push that touches .github/workflows without it.
		if c.Tools.AllowCIChanges {
			p["workflows"] = "write"
		}
	}
	return p
}

// toolPermissionsFor is toolPermissions for one tool: the Actions tools
// also ask for Actions, read to look and write to change runs when the
// runner allows workflows, and no other tool asks for it, so an App
// installed without Actions keeps every other tool.
func (c *Config) toolPermissionsFor(tool string) map[string]string {
	p := c.toolPermissions()
	if p == nil || !isActionsTool(tool) {
		return p
	}
	p["actions"] = "read"
	if isActionsWrite(tool) && len(c.Tools.Repos) > 0 && len(c.Tools.Workflows) > 0 {
		p["actions"] = "write"
	}
	return p
}

// triggerPermissions are what a trigger reads.
func (c *Config) triggerPermissions(trigger string) map[string]string {
	if !c.limitPermissions() {
		return nil
	}
	p := map[string]string{"metadata": "read"}
	switch trigger {
	case triggerWorkflowRunFailed:
		p["actions"] = "read"
	case triggerIssueOpened:
		p["issues"] = "read"
	case triggerPullRequestOpened:
		p["pull_requests"] = "read"
	}
	return p
}

func (c *Config) limitPermissions() bool {
	return c.LimitPermissions
}

// appAuthFor builds the App authenticator for a config in App mode, asking
// for perms (nil for everything the installation holds).
func (c *Config) appAuthFor(perms map[string]string) *appAuth {
	return &appAuth{
		appID:          c.AppID,
		installationID: c.InstallationID,
		owner:          c.Owner,
		permissions:    perms,
		key:            sharedKey(c.AppPrivateKeyFile),
		now:            appClock,
	}
}
