package powerbi

import (
	"bytes"
	"context"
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
	// defaultLoginBase and defaultAPIBase are Microsoft's public cloud endpoints. They are fixed: the client secret is only ever sent to Entra ID's own sign-in host.
	defaultLoginBase = "https://login.microsoftonline.com"
	defaultAPIBase   = "https://api.powerbi.com/v1.0/myorg"
	// powerBIScope asks Entra ID for a token for the Power BI service with the permissions granted to the app.
	powerBIScope = "https://analysis.windows.net/powerbi/api/.default"
	// maxRetries bounds how often one request is retried after a 429 or 503.
	maxRetries = 4
	// maxRetryWait caps a Retry-After the service asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a response the plugin reads, well above any scan result of 100 workspaces.
	maxBody = 256 << 20
)

// apiError is a non-2xx answer from Entra ID or Power BI, with the code and message the service gave and nothing from the request.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("Power BI answered %d", e.Status)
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

// client calls the Power BI REST API as a service principal.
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
		"scope":         {powerBIScope},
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

// do sends one API request, retrying 429 and 503 as long as the service asks, and decodes a JSON answer into out when out is not nil. path is relative to the API base and already escaped.
func (c *client) do(ctx context.Context, method, path string, body, out any) (*http.Response, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("encoding the request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return nil, err
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.apiBase+path, reader)
		if err != nil {
			return nil, fmt.Errorf("building the request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.userAgent != "" {
			req.Header.Set("User-Agent", c.userAgent)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, redactPath(path), err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s %s: reading the response: %w", method, redactPath(path), err)
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), attempt)); err != nil {
				return nil, err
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
			return resp, fmt.Errorf("%s %s: %w", method, redactPath(path), e)
		}
		if out != nil && len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return resp, fmt.Errorf("%s %s: decoding the response: %w", method, redactPath(path), err)
			}
		}
		return resp, nil
	}
}

// redactPath drops the query from a path for errors.
func redactPath(path string) string {
	p, _, _ := strings.Cut(path, "?")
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
			tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{powerBIScope}})
			if err != nil {
				return "", time.Time{}, fmt.Errorf("signing in to Entra ID with Marmot's identity: %w", err)
			}
			return tok.Token, tok.ExpiresOn, nil
		}
	}
	return c, nil
}
