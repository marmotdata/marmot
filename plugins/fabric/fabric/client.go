package fabric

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
	defaultAPIBase   = "https://api.fabric.microsoft.com/v1"
	// fabricScope asks Entra ID for a token for the Fabric API with the permissions granted to the app.
	fabricScope = "https://api.fabric.microsoft.com/.default"
	// maxRetries bounds how often one request is retried after a 429 or 503.
	maxRetries = 4
	// maxRetryWait caps a Retry-After the service asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a response the plugin reads, well above any page or item definition it asks for.
	maxBody = 64 << 20
	// maxPages bounds how many pages one listing follows, so a service that keeps handing out tokens cannot hold a run forever.
	maxPages = 1000
)

// apiError is a non-2xx answer from Entra ID or Fabric, with the code and message the service gave and nothing from the request.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("Fabric answered %d", e.Status)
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

// client calls the Fabric REST API as a service principal.
type client struct {
	http      *http.Client
	loginBase string
	apiBase   string
	tenantID  string
	clientID  string
	secret    string
	userAgent string
	// sleep waits between retries and polls; tests replace it.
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
		"scope":         {fabricScope},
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
			// Fabric's error response carries errorCode and message at the top level.
			e := &apiError{Status: resp.StatusCode}
			var body struct {
				ErrorCode string `json:"errorCode"`
				Message   string `json:"message"`
			}
			if json.Unmarshal(raw, &body) == nil {
				e.Code, e.Message = body.ErrorCode, body.Message
			}
			return resp, fmt.Errorf("%s %s: %w", method, redactPath(path), e)
		}
		if out != nil && resp.StatusCode != http.StatusAccepted && len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return resp, fmt.Errorf("%s %s: decoding the response: %w", method, redactPath(path), err)
			}
		}
		return resp, nil
	}
}

// page is the paging part of every Fabric list response.
type page struct {
	ContinuationToken string `json:"continuationToken"`
}

// list follows a paginated listing, a GET or for a few reads a POST, calling each with every page's raw body. The continuation token is added to the same path, never the continuationUri the service sends, so the plugin only calls the API base it was given.
func (c *client) list(ctx context.Context, method, path string, each func(raw json.RawMessage) error) error {
	token := ""
	for range maxPages {
		p := path
		if token != "" {
			sep := "?"
			if strings.Contains(p, "?") {
				sep = "&"
			}
			p += sep + "continuationToken=" + url.QueryEscape(token)
		}
		var raw json.RawMessage
		if _, err := c.do(ctx, method, p, nil, &raw); err != nil {
			return err
		}
		if err := each(raw); err != nil {
			return fmt.Errorf("%s %s: decoding the response: %w", method, redactPath(path), err)
		}
		var pg page
		_ = json.Unmarshal(raw, &pg)
		if pg.ContinuationToken == "" || pg.ContinuationToken == token {
			return nil
		}
		token = pg.ContinuationToken
	}
	return fmt.Errorf("%s %s: more than %d pages", method, redactPath(path), maxPages)
}

// listValues follows a listing whose pages hold their entries under key, value for most listings and data for tables.
func listValues[T any](ctx context.Context, c *client, method, path, key string) ([]T, error) {
	var out []T
	err := c.list(ctx, method, path, func(raw json.RawMessage) error {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			return err
		}
		if len(body[key]) == 0 {
			return nil
		}
		var entries []T
		if err := json.Unmarshal(body[key], &entries); err != nil {
			return err
		}
		out = append(out, entries...)
		return nil
	})
	return out, err
}

// operationState is a long running operation's state.
type operationState struct {
	Status string `json:"status"`
	Error  *struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
	} `json:"error"`
}

// longRunning sends a POST that may answer 200 with the result or 202 with an operation to poll, and decodes the result into out either way. It polls the operation by the ID in x-ms-operation-id under the API base, never the Location URL.
func (c *client) longRunning(ctx context.Context, path string, body, out any, poll, timeout time.Duration) error {
	resp, err := c.do(ctx, http.MethodPost, path, body, out)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusAccepted {
		return nil
	}
	id := resp.Header.Get("x-ms-operation-id")
	if !uuidPattern.MatchString(id) {
		return fmt.Errorf("POST %s: Fabric accepted the request but named no operation to follow", redactPath(path))
	}
	id = lower(id)
	deadline := time.Now().Add(timeout)
	wait := poll
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		wait = min(max(poll, time.Duration(n)*time.Second), maxRetryWait)
	}
	for {
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
		var st operationState
		if _, err := c.do(ctx, http.MethodGet, "/operations/"+id, nil, &st); err != nil {
			return err
		}
		switch st.Status {
		case "Succeeded":
			if out == nil {
				return nil
			}
			_, err := c.do(ctx, http.MethodGet, "/operations/"+id+"/result", nil, out)
			return err
		case "Failed", "Undefined":
			msg := "operation " + id + " failed"
			if st.Error != nil {
				msg += ": " + st.Error.ErrorCode + " " + st.Error.Message
			}
			return fmt.Errorf("POST %s: %s", redactPath(path), msg)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("POST %s: operation %s did not finish within %s", redactPath(path), id, timeout)
		}
		wait = poll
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
			tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{fabricScope}})
			if err != nil {
				return "", time.Time{}, fmt.Errorf("signing in to Entra ID with Marmot's identity: %w", err)
			}
			return tok.Token, tok.ExpiresOn, nil
		}
	}
	return c, nil
}
