package box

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

// Box publishes no Go SDK (it has official SDKs for Java, Python, .NET, Node, Swift, iOS and Android only), so the plugin calls the handful of Box Platform API routes it needs with this small typed client.

const (
	// defaultAPIBase is Box's API host. It is fixed: the client secret and the token are only ever sent to it, and the token to Box's own content host for a text representation.
	defaultAPIBase = "https://api.box.com"
	// maxRetries bounds how often one request is retried after a 429 or a 5xx Box asks to retry.
	maxRetries = 4
	// maxRetryWait caps a Retry-After the service asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a JSON response the plugin reads.
	maxBody = 64 << 20
	// maxPages bounds how many pages one listing follows, so a listing that never ends cannot loop forever.
	maxPages = 10000
	// pageSize is the most items Box returns in one page of a folder listing or of templates.
	pageSize = 1000
)

// apiError is a non-2xx answer from Box, with the code and message the service gave and nothing from the request.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("Box answered %d", e.Status)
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

// client calls the Box Platform API.
type client struct {
	http         *http.Client
	apiBase      string
	clientID     string
	secret       string
	enterpriseID string
	userAgent    string
	// staticToken is a token Marmot or a person set; it is used as it is.
	staticToken string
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
	api := defaultAPIBase
	if s != nil && s.apiBase != "" {
		api = s.apiBase
	}
	if config.signIn() == signInConnection {
		return nil, errConnectionNotExchanged
	}
	hc := pluginsdk.HTTPClient(ctx)
	hc.Timeout = requestTimeout
	return &client{
		http:         hc,
		apiBase:      api,
		clientID:     config.ClientID,
		secret:       config.ClientSecret,
		enterpriseID: config.EnterpriseID,
		staticToken:  config.Token,
		userAgent:    userAgent,
		sleep:        sleepCtx,
	}, nil
}

// accessToken returns the token set in the config, or a cached one from the client credentials grant, signing in again when it is missing or about to expire.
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
		"grant_type":       {"client_credentials"},
		"client_id":        {c.clientID},
		"client_secret":    {c.secret},
		"box_subject_type": {"enterprise"},
		"box_subject_id":   {c.enterpriseID},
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
		return "", fmt.Errorf("signing in to Box: %w", err)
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
		return "", fmt.Errorf("signing in to Box: %w", &apiError{Status: resp.StatusCode, Code: e.Error})
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", errors.New("signing in to Box: the response carried no access token")
	}
	c.token = tok.AccessToken
	// A minute early, so a token never expires in flight.
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	return c.token, nil
}

// request is one call: a path under the API base, already escaped, or an absolute URL on Box's content host.
type request struct {
	method  string
	path    string
	body    any
	rawBody []byte
	rawType string
	headers map[string]string
	// limit bounds the answer read; zero is maxBody.
	limit int64
}

// target resolves a request's path. An absolute URL must be https on Box's content host, so the token is never sent anywhere else; tests also allow the fake's own host.
func (c *client) target(path string) (string, error) {
	if strings.HasPrefix(path, "/") {
		return c.apiBase + path, nil
	}
	u, err := url.Parse(path)
	if err != nil || u.User != nil {
		return "", errors.New("Box returned a content URL that is not one")
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "https" && u.Port() == "" && strings.HasSuffix(host, ".boxcloud.com") {
		return path, nil
	}
	if base, err := url.Parse(c.apiBase); err == nil && u.Scheme == base.Scheme && u.Host == base.Host {
		return path, nil
	}
	return "", fmt.Errorf("Box returned a content URL at %s, which is not Box's content host", host)
}

// do sends one request and decodes a JSON answer into out when out is not nil.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	raw, err := c.send(ctx, request{method: method, path: path, body: body})
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s %s: decoding the response: %w", method, redactPath(path), err)
		}
	}
	return nil
}

// send sends one request, retrying 429, 502, 503 and 504 as long as the service asks.
func (c *client) send(ctx context.Context, r request) ([]byte, error) {
	payload, contentType := r.rawBody, r.rawType
	if r.body != nil {
		var err error
		if payload, err = json.Marshal(r.body); err != nil {
			return nil, fmt.Errorf("encoding the request: %w", err)
		}
		if contentType == "" {
			contentType = "application/json"
		}
	}
	endpoint, err := c.target(r.path)
	if err != nil {
		return nil, err
	}
	limit := r.limit
	if limit == 0 {
		limit = maxBody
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
		req, err := http.NewRequestWithContext(ctx, r.method, endpoint, reader)
		if err != nil {
			return nil, fmt.Errorf("building the request: %w", err)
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
			return nil, fmt.Errorf("%s %s: %w", r.method, redactPath(r.path), err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s %s: reading the response: %w", r.method, redactPath(r.path), err)
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusBadGateway ||
			resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout
		if retryable && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), attempt)); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			e := &apiError{Status: resp.StatusCode}
			var body struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if json.Unmarshal(raw, &body) == nil {
				e.Code, e.Message = body.Code, oneLine(body.Message)
			}
			return nil, fmt.Errorf("%s %s: %w", r.method, redactPath(r.path), e)
		}
		return raw, nil
	}
}

// listMarker follows a marker-paged collection, such as a folder's items or the enterprise's templates, to the end. path must already carry a query.
func listMarker[T any](ctx context.Context, c *client, path string) ([]T, error) {
	var all []T
	marker := ""
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("GET %s: more than %d pages", redactPath(path), maxPages)
		}
		p := path
		if marker != "" {
			p += "&marker=" + url.QueryEscape(marker)
		}
		var out struct {
			Entries    []T    `json:"entries"`
			NextMarker string `json:"next_marker"`
		}
		if err := c.do(ctx, http.MethodGet, p, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Entries...)
		if out.NextMarker == "" || out.NextMarker == marker {
			return all, nil
		}
		marker = out.NextMarker
	}
}

// redactPath drops the query from a path, and the host from a URL, for errors.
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
