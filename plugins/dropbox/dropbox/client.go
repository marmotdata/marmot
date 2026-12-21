package dropbox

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

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Dropbox publishes no Go SDK (its official SDKs are for Python, JavaScript, .NET, Java, Swift and Objective-C, and the Go one is a community project), so the plugin calls the handful of Dropbox API v2 routes it needs with this small typed client.

const (
	// defaultAPIBase and defaultContentBase are Dropbox's RPC and content hosts. They are fixed: the token and the app secret are only ever sent to them.
	defaultAPIBase     = "https://api.dropboxapi.com"
	defaultContentBase = "https://content.dropboxapi.com"
	// maxRetries bounds how often one request is retried after a 429 or a 5xx Dropbox asks to retry.
	maxRetries = 4
	// maxRetryWait caps a wait the service asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a JSON response the plugin reads.
	maxBody = 64 << 20
	// maxPages bounds how many pages one listing follows, so a listing that never ends cannot loop forever.
	maxPages = 10000
)

// apiError is a non-2xx answer from Dropbox, with the error summary the service gave and nothing from the request.
type apiError struct {
	Status  int
	Summary string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("Dropbox answered %d", e.Status)
	if e.Summary != "" {
		msg += ": " + e.Summary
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

// summaryOf returns the error summary of a Dropbox error, such as path/not_found/.., or "".
func summaryOf(err error) string {
	var e *apiError
	if errors.As(err, &e) {
		return e.Summary
	}
	return ""
}

// client calls the Dropbox API.
type client struct {
	http         *http.Client
	apiBase      string
	contentBase  string
	appKey       string
	appSecret    string
	refreshToken string
	userAgent    string
	// staticToken is a token Marmot or a person set; it is used as it is.
	staticToken string
	// pathRoot is the Dropbox-API-Path-Root header value, set when paths are read from a team space.
	pathRoot string
	// sleep waits between retries; tests replace it.
	sleep func(context.Context, time.Duration) error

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

func newClient(ctx context.Context, config *Config, s *Source, userAgent string) (*client, error) {
	api, content := defaultAPIBase, defaultContentBase
	if s != nil && s.apiBase != "" {
		api = s.apiBase
	}
	if s != nil && s.contentBase != "" {
		content = s.contentBase
	}
	if config.signIn() == signInConnection {
		return nil, errConnectionNotExchanged
	}
	hc := pluginsdk.HTTPClient(ctx)
	hc.Timeout = requestTimeout
	return &client{
		http:         hc,
		apiBase:      api,
		contentBase:  content,
		appKey:       config.AppKey,
		appSecret:    config.AppSecret,
		refreshToken: config.RefreshToken,
		staticToken:  config.Token,
		userAgent:    userAgent,
		sleep:        sleepCtx,
	}, nil
}

// accessToken returns the token set in the config, or a cached one traded for the refresh token, trading again when it is missing or about to expire.
func (c *client) accessToken(ctx context.Context) (string, error) {
	if c.staticToken != "" {
		return c.staticToken, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.refreshToken},
		"client_id":     {c.appKey},
	}
	if c.appSecret != "" {
		form.Set("client_secret", c.appSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase+"/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("building the sign-in request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("signing in to Dropbox: %w", err)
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
		return "", fmt.Errorf("signing in to Dropbox: %w", &apiError{Status: resp.StatusCode, Summary: oneLine(e.Error)})
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", errors.New("signing in to Dropbox: the response carried no access token")
	}
	c.token = tok.AccessToken
	// A minute early, so a token never expires in flight.
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	return c.token, nil
}

// rpc calls an RPC route on the API host with a JSON argument, and decodes the JSON answer into out when out is not nil. A nil arg sends null, as routes without an argument expect.
func (c *client) rpc(ctx context.Context, route string, arg, out any) error {
	payload := []byte("null")
	if arg != nil {
		var err error
		if payload, err = json.Marshal(arg); err != nil {
			return fmt.Errorf("encoding the request: %w", err)
		}
	}
	raw, _, err := c.send(ctx, c.apiBase+"/2/"+route, route, payload, nil, maxBody)
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s: decoding the response: %w", route, err)
		}
	}
	return nil
}

// content calls a content-download route on the content host, with its argument in the Dropbox-API-Arg header, and returns at most limit bytes of the body and whether there was more.
func (c *client) content(ctx context.Context, route string, arg any, limit int64, headers map[string]string) ([]byte, bool, error) {
	header, err := apiArg(arg)
	if err != nil {
		return nil, false, err
	}
	h := map[string]string{"Dropbox-API-Arg": header}
	for k, v := range headers {
		h[k] = v
	}
	raw, more, err := c.send(ctx, c.contentBase+"/2/"+route, route, nil, h, limit)
	return raw, more, err
}

// apiArg encodes a Dropbox-API-Arg header value: JSON with every character outside ASCII escaped, as HTTP headers must be.
func apiArg(arg any) (string, error) {
	raw, err := json.Marshal(arg)
	if err != nil {
		return "", fmt.Errorf("encoding the request: %w", err)
	}
	var b strings.Builder
	for _, r := range string(raw) {
		if r < 0x80 && r != 0x7f {
			b.WriteRune(r)
			continue
		}
		if r > 0xffff {
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			continue
		}
		fmt.Fprintf(&b, `\u%04x`, r)
	}
	return b.String(), nil
}

// send posts one request, retrying 429, 500, 502, 503 and 504 as long as the service asks. It returns at most limit bytes of the answer and whether there was more.
func (c *client) send(ctx context.Context, endpoint, route string, payload []byte, headers map[string]string, limit int64) ([]byte, bool, error) {
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return nil, false, err
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, reader)
		if err != nil {
			return nil, false, fmt.Errorf("building the request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.pathRoot != "" {
			req.Header.Set("Dropbox-API-Path-Root", c.pathRoot)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if c.userAgent != "" {
			req.Header.Set("User-Agent", c.userAgent)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", route, err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if err != nil {
			return nil, false, fmt.Errorf("%s: reading the response: %w", route, err)
		}
		more := int64(len(raw)) > limit
		if more {
			raw = raw[:limit]
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusInternalServerError ||
			resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout
		if retryable && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), raw, attempt)); err != nil {
				return nil, false, err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			e := &apiError{Status: resp.StatusCode}
			var body struct {
				Summary string `json:"error_summary"`
			}
			// A 400 is plain text that can echo the request, so only a JSON error summary is kept.
			if json.Unmarshal(raw, &body) == nil {
				e.Summary = oneLine(body.Summary)
			}
			return nil, false, fmt.Errorf("%s: %w", route, e)
		}
		return raw, more, nil
	}
}

// retryAfter reads a Retry-After in seconds, or the retry_after of a too_many_requests body, or backs off exponentially when there is neither.
func retryAfter(header string, body []byte, attempt int) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && n >= 0 {
		return min(time.Duration(n)*time.Second, maxRetryWait)
	}
	var e struct {
		Error struct {
			RetryAfter *int64 `json:"retry_after"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.RetryAfter != nil && *e.Error.RetryAfter >= 0 {
		return min(time.Duration(*e.Error.RetryAfter)*time.Second, maxRetryWait)
	}
	return min(time.Duration(1<<attempt)*time.Second, maxRetryWait)
}

// usePathRoot reads the account's root and, when the account belongs to a team with a team space, sends every later request relative to the team space. Only the root's namespace IDs are decoded from the account: never its name, email or anything else.
func (c *client) usePathRoot(ctx context.Context) error {
	var out struct {
		RootInfo struct {
			Tag             string `json:".tag"`
			RootNamespaceID string `json:"root_namespace_id"`
			HomeNamespaceID string `json:"home_namespace_id"`
		} `json:"root_info"`
	}
	if err := c.rpc(ctx, "users/get_current_account", nil, &out); err != nil {
		return fmt.Errorf("reading the account's root: %w", err)
	}
	r := out.RootInfo
	if r.Tag != "team" || r.RootNamespaceID == "" || r.RootNamespaceID == r.HomeNamespaceID {
		return nil
	}
	if !namespacePattern.MatchString(r.RootNamespaceID) {
		return fmt.Errorf("Dropbox returned the root namespace %q, which is not one", r.RootNamespaceID)
	}
	c.pathRoot = `{".tag": "root", "root": "` + r.RootNamespaceID + `"}`
	return nil
}
