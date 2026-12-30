package sharepoint

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// defaultLoginBase and defaultAPIBase are Microsoft's public cloud endpoints. They are fixed: the client secret is only ever sent to Entra ID's own sign-in host, and the token only to Graph.
	defaultLoginBase = "https://login.microsoftonline.com"
	defaultAPIBase   = "https://graph.microsoft.com/v1.0"
	// graphScope asks Entra ID for a Graph token with the permissions granted to the app.
	graphScope = "https://graph.microsoft.com/.default"
	// maxRetries bounds how often one request is retried after a 429, 503 or 504.
	maxRetries = 4
	// maxRetryWait caps a Retry-After the service asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a JSON response the plugin reads.
	maxBody = 64 << 20
	// maxPages bounds how many pages one listing follows, so a listing that never ends cannot loop forever.
	maxPages = 10000
)

// apiError is a non-2xx answer from Entra ID or Graph, with the code and message the service gave and nothing from the request.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("Microsoft Graph answered %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client calls Microsoft Graph.
type client struct {
	http      *http.Client
	loginBase string
	apiBase   string
	tenantID  string
	clientID  string
	secret    string
	userAgent string
	// sleep waits between retries; tests replace it.
	sleep func(context.Context, time.Duration) error

	// tokenSource, when set, gives tokens in place of the client credentials grant: a token Marmot set or one from a federated Azure credential.
	tokenSource func(context.Context) (string, time.Time, error)

	mu      sync.Mutex
	token   string
	expires time.Time
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// selected reports whether the app has Sites.Selected and nothing that lets it into sites nobody shared with it. Its token names its permissions, and one that can't be read counts as having more.
func (c *client) selected(ctx context.Context) (bool, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return false, err
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false, nil
	}
	var claims struct {
		Roles []string `json:"roles"`
		// Scopes are what an app may do for a person who signed in, who sees more than was shared with the app.
		Scopes string `json:"scp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Scopes != "" {
		return false, nil
	}
	only := false
	for _, r := range claims.Roles {
		on, _, _ := strings.Cut(r, ".")
		switch {
		case r == "Sites.Selected":
			only = true
		case strings.HasSuffix(r, ".Selected"):
		case on == "Sites" || on == "Files" || on == "Group" || on == "Directory":
			return false, nil
		}
	}
	return only, nil
}

// accessToken returns a cached token, or signs in with the client credentials grant when it is missing or about to expire.
func (c *client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	if c.tokenSource != nil {
		token, expires, err := c.tokenSource(ctx)
		if err != nil {
			return "", err
		}
		c.token, c.expires = token, expires.Add(-time.Minute)
		return c.token, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.clientID},
		"client_secret": {c.secret},
		"scope":         {graphScope},
	}
	endpoint := c.loginBase + "/" + url.PathEscape(c.tenantID) + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("building the sign-in request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("signing in to Entra ID: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("reading the sign-in response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		// error_description is left out: it can echo the request.
		return "", fmt.Errorf("signing in to Entra ID: %w", &apiError{Status: resp.StatusCode, Code: e.Error})
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", fmt.Errorf("signing in to Entra ID: the response carried no access token")
	}
	c.token = tok.AccessToken
	// A minute early, so a token never expires in flight.
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	return c.token, nil
}

// request is one Graph call: a path relative to the API base and already escaped, or an absolute link Graph gave that starts with the API base.
type request struct {
	method  string
	path    string
	body    any
	raw     []byte
	rawType string
	headers map[string]string
	// limit bounds the answer read; zero is maxBody.
	limit int64
}

// do sends one request, retrying 429, 503 and 504 as long as the service asks, and decodes a JSON answer into out when out is not nil.
func (c *client) do(ctx context.Context, method, path string, body, out any) (*http.Response, error) {
	resp, raw, err := c.send(ctx, request{method: method, path: path, body: body})
	if err != nil {
		return resp, err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp, fmt.Errorf("%s %s: decoding the response: %w", method, redactPath(path), err)
		}
	}
	return resp, nil
}

// target resolves a path or a link Graph returned. A link must stay on the API base, so the token is never sent anywhere else.
func (c *client) target(path string) (string, error) {
	if strings.HasPrefix(path, "/") {
		return c.apiBase + path, nil
	}
	if strings.HasPrefix(path, c.apiBase+"/") {
		return path, nil
	}
	return "", fmt.Errorf("Microsoft Graph returned a link outside %s", c.apiBase)
}

func (c *client) send(ctx context.Context, r request) (*http.Response, []byte, error) {
	payload, contentType := r.raw, r.rawType
	if r.body != nil {
		var err error
		if payload, err = json.Marshal(r.body); err != nil {
			return nil, nil, fmt.Errorf("encoding the request: %w", err)
		}
		contentType = "application/json"
	}
	endpoint, err := c.target(r.path)
	if err != nil {
		return nil, nil, err
	}
	limit := r.limit
	if limit == 0 {
		limit = maxBody
	}
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return nil, nil, err
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, r.method, endpoint, reader)
		if err != nil {
			return nil, nil, fmt.Errorf("building the request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range r.headers {
			req.Header.Set(k, v)
		}
		if c.userAgent != "" {
			req.Header.Set("User-Agent", c.userAgent)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, nil, fmt.Errorf("%s %s: %w", r.method, redactPath(r.path), err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
		resp.Body.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s %s: reading the response: %w", r.method, redactPath(r.path), err)
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout
		if retryable && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), attempt)); err != nil {
				return nil, nil, err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			e := &apiError{Status: resp.StatusCode}
			var body struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(raw, &body) == nil {
				e.Code, e.Message = body.Error.Code, body.Error.Message
			}
			return resp, raw, fmt.Errorf("%s %s: %w", r.method, redactPath(r.path), e)
		}
		return resp, raw, nil
	}
}

// list follows a collection's @odata.nextLink to the end and returns every element.
func list[T any](ctx context.Context, c *client, path string) ([]T, error) {
	var all []T
	next := path
	for page := 0; next != ""; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("GET %s: more than %d pages", redactPath(path), maxPages)
		}
		var out struct {
			Value    []T    `json:"value"`
			NextLink string `json:"@odata.nextLink"`
		}
		if _, err := c.do(ctx, http.MethodGet, next, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Value...)
		next = out.NextLink
	}
	return all, nil
}

// redactPath drops the query from a path, and the host from a link, for errors.
func redactPath(path string) string {
	p, _, _ := strings.Cut(path, "?")
	if u, err := url.Parse(p); err == nil && u.Host != "" {
		return u.Path
	}
	return p
}

// retryAfter reads a Retry-After in seconds, or backs off exponentially when there is none.
func retryAfter(header string, attempt int) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && n >= 0 {
		return min(time.Duration(n)*time.Second, maxRetryWait)
	}
	return min(time.Duration(1<<attempt)*time.Second, maxRetryWait)
}

func newClient(ctx context.Context, config *Config, s *Source, userAgent string) (*client, error) {
	login, api := defaultLoginBase, defaultAPIBase
	if s != nil && s.loginBase != "" {
		login = s.loginBase
	}
	if s != nil && s.apiBase != "" {
		api = s.apiBase
	}
	hc := pluginsdk.HTTPClient(ctx)
	hc.Timeout = requestTimeout
	c := &client{
		http:      hc,
		loginBase: login,
		apiBase:   api,
		tenantID:  config.TenantID,
		clientID:  config.ClientID,
		secret:    config.ClientSecret,
		userAgent: userAgent,
		sleep:     sleepCtx,
	}
	switch config.signIn() {
	case signInToken:
		token := config.AccessToken
		// Marmot sets a fresh token before every call, so it is trusted for the call's length.
		c.tokenSource = func(context.Context) (string, time.Time, error) { return token, time.Now().Add(time.Hour), nil }
	case signInConnection:
		return nil, errConnectionNotExchanged
	case signInFederated:
		cred, err := config.azureCredentials().Credential(ctx)
		if err != nil {
			return nil, err
		}
		c.tokenSource = func(ctx context.Context) (string, time.Time, error) {
			tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{graphScope}})
			if err != nil {
				return "", time.Time{}, fmt.Errorf("signing in to Entra ID with Marmot's identity: %w", err)
			}
			return tok.Token, tok.ExpiresOn, nil
		}
	}
	return c, nil
}
