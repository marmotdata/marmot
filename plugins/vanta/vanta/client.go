package vanta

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
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// readScope is the read-only scope of a Manage Vanta application.
	readScope = "vanta-api.all:read"
	// pageSize is how many records one page asks for, the most Vanta allows.
	pageSize = 100
	// maxPages bounds one list, so a cursor that never ends cannot keep a run going for ever.
	maxPages         = 5000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	// maxRetries bounds the retries of one read after a rate limit or a brief outage.
	maxRetries = 3
	// firstBackoff is the first wait after a 429; Vanta sends no Retry-After, and its guide suggests 5 seconds, doubling.
	firstBackoff = 5 * time.Second
	// perMinute is Vanta's limit on Manage Vanta calls; the client keeps under it rather than waiting for a 429.
	perMinute = 50
	// tokenMargin is how long before its expiry a token is replaced.
	tokenMargin = time.Minute
)

// apiError is a failed REST call. Its message is Vanta's own, never the request, so the client secret and token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Vanta: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

type client struct {
	base         *url.URL
	clientID     string
	clientSecret string
	userAgent    string
	http         *http.Client
	sleep        func(context.Context, time.Duration) error
	now          func() time.Time

	token   string
	expires time.Time
	// sent holds when the calls of the last minute went, oldest first, to keep under perMinute.
	sent []time.Time
}

func newClient(ctx context.Context, base *url.URL, clientID, clientSecret, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	// A redirect could carry the token to another host, so none is followed.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:         base,
		clientID:     clientID,
		clientSecret: clientSecret,
		userAgent:    userAgent,
		http:         h,
		now:          time.Now,
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

func (c *client) endpoint(path string, q url.Values) *url.URL {
	u := *c.base
	u.Path = strings.TrimSuffix(c.base.Path, "/") + path
	u.RawQuery = ""
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	}
	return &u
}

// signIn exchanges the client credentials for an access token. Vanta keeps one active token per application, so a new one revokes the last, and the client asks only when it has none, its token is about to expire or Vanta refused it.
func (c *client) signIn(ctx context.Context) error {
	body := map[string]string{
		"client_id":     c.clientID,
		"client_secret": c.clientSecret,
		"scope":         readScope,
		"grant_type":    "client_credentials",
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, http.MethodPost, &url.URL{Scheme: c.base.Scheme, Host: c.base.Host, Path: "/oauth/token"}, body, "", &tok)
		if err == nil {
			break
		}
		if wait <= 0 || attempt == maxRetries {
			return fmt.Errorf("signing in to Vanta: %w", err)
		}
		if err := c.sleep(ctx, wait<<attempt); err != nil {
			return err
		}
	}
	if tok.AccessToken == "" {
		return fmt.Errorf("signing in to Vanta: the token response has no access_token")
	}
	c.token = tok.AccessToken
	life := time.Duration(tok.ExpiresIn) * time.Second
	if life <= 0 {
		life = time.Hour
	}
	c.expires = c.now().Add(life)
	return nil
}

// get reads one resource. Reads are retried after a rate limit or a brief outage, and once after a 401 with a fresh token, since another process signing in with the same application revokes this one's.
func (c *client) get(ctx context.Context, path string, q url.Values, out any) error {
	renewed := false
	for attempt := 0; ; attempt++ {
		if c.token == "" || !c.now().Before(c.expires.Add(-tokenMargin)) {
			if err := c.signIn(ctx); err != nil {
				return err
			}
		}
		if err := c.pace(ctx); err != nil {
			return err
		}
		wait, err := c.send(ctx, http.MethodGet, c.endpoint(path, q), nil, c.token, out)
		if err == nil {
			return nil
		}
		if statusOf(err) == http.StatusUnauthorized && !renewed {
			renewed = true
			c.token = ""
			continue
		}
		if wait <= 0 || attempt >= maxRetries {
			return err
		}
		wait <<= attempt
		log.Warn().Dur("wait", wait).Str("path", path).Msg("Vanta asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// pace waits, when the last minute already holds perMinute calls, until the oldest of them is a minute old.
func (c *client) pace(ctx context.Context) error {
	now := c.now()
	for len(c.sent) > 0 && now.Sub(c.sent[0]) >= time.Minute {
		c.sent = c.sent[1:]
	}
	if len(c.sent) >= perMinute {
		wait := time.Minute - now.Sub(c.sent[0])
		log.Debug().Dur("wait", wait).Msg("keeping under Vanta's rate limit")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
		c.sent = c.sent[1:]
		now = c.now()
	}
	c.sent = append(c.sent, now)
	return nil
}

// send makes one call and decodes its JSON answer into out. On failure it also returns how long to wait before a retry, or zero when a retry would not help.
func (c *client) send(ctx context.Context, method string, u *url.URL, body any, token string, out any) (time.Duration, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("encoding a Vanta request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return 0, fmt.Errorf("building a Vanta request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Vanta: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Vanta response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Vanta: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return retryWait(resp.StatusCode), &apiError{Status: resp.StatusCode, Message: errorMessage(resp.StatusCode, raw)}
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a Vanta response: %w", err)
	}
	return 0, nil
}

// retryWait is the first wait before retrying a call that failed with status, or zero when it should not be retried.
func retryWait(status int) time.Duration {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return firstBackoff
	}
	return 0
}

// errorMessage reads Vanta's error body: {"error": "invalid_client", "error_description": "..."} from the token endpoint, or {"name": "...", "message": "..."} from the API.
func errorMessage(status int, raw []byte) string {
	var env struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		Name             string `json:"name"`
		Message          string `json:"message"`
	}
	var msg string
	if json.Unmarshal(raw, &env) == nil {
		msg = oneLine(strings.Join([]string{env.Error, env.ErrorDescription, env.Message}, " "))
		if msg == "" {
			msg = oneLine(env.Name)
		}
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return capText(msg, maxErrorMessage)
}

// page is the envelope of a Vanta list.
type page[T any] struct {
	Results struct {
		Data     []T `json:"data"`
		PageInfo struct {
			EndCursor   *string `json:"endCursor"`
			HasNextPage bool    `json:"hasNextPage"`
		} `json:"pageInfo"`
	} `json:"results"`
}

// listAll reads every page of a list: pageSize records a page, passing each page's endCursor as the next pageCursor while hasNextPage is true.
func listAll[T any](ctx context.Context, c *client, path string, q url.Values) ([]T, error) {
	return listPages[T](ctx, c, path, q, maxPages)
}

// listPages reads at most limit pages of a list and fails when there are more.
func listPages[T any](ctx context.Context, c *client, path string, q url.Values, limit int) ([]T, error) {
	query := url.Values{}
	for k, v := range q {
		query[k] = v
	}
	query.Set("pageSize", strconv.Itoa(pageSize))
	var out []T
	seen := map[string]bool{}
	for n := 0; ; n++ {
		if n == limit {
			return nil, fmt.Errorf("listing %s: more than %d pages", path, limit)
		}
		var p page[T]
		if err := c.get(ctx, path, query, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Results.Data...)
		if !p.Results.PageInfo.HasNextPage {
			return out, nil
		}
		cursor := ""
		if p.Results.PageInfo.EndCursor != nil {
			cursor = *p.Results.PageInfo.EndCursor
		}
		if cursor == "" || seen[cursor] {
			return nil, fmt.Errorf("listing %s: Vanta's next page has no new cursor", path)
		}
		seen[cursor] = true
		query.Set("pageCursor", cursor)
	}
}
